package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/valyala/fastjson"
)

// Profile merges retain JavaScript object property order. Keeping only a map
// would change serialized documents and thus the existing import-group digests.
type profileObject []pair

func (o profileObject) lookup(key string) (any, bool) {
	for _, p := range o {
		if p.key == key {
			return p.value, true
		}
	}
	return nil, false
}
func (o profileObject) get(key string) any {
	value, _ := o.lookup(key)
	return value
}
func (o *profileObject) set(key string, value any) {
	for i := range *o {
		if (*o)[i].key == key {
			(*o)[i].value = value
			return
		}
	}
	*o = append(*o, pair{key, value})
}

// Parsed values escape the row callback, including when a later source
// supplements only part of a document. Keep pooled scratch bounded and copy
// strings and keys before returning a parser.
const maxPooledProfileBytes = 128 << 10

var profileParsers fastjson.ParserPool

func parseOrderedJSON(data string) (any, error) {
	// The fast parser accepts some non-JSON syntax and handles unpaired
	// surrogates differently. Preserve the standard decoder for Unicode
	// escapes, invalid UTF-8, oversized documents and deep nesting.
	if len(data) > maxPooledProfileBytes || strings.Contains(data, `\u`) ||
		!utf8.ValidString(data) || !json.Valid([]byte(data)) {
		return decodeOrderedJSON(data)
	}
	parser := profileParsers.Get()
	defer profileParsers.Put(parser)
	value, err := parser.Parse(data)
	if err != nil {
		return decodeOrderedJSON(data)
	}
	return copyProfileValue(value)
}

func copyProfileValue(value *fastjson.Value) (any, error) {
	switch value.Type() {
	case fastjson.TypeObject:
		fields := value.GetObject()
		out := make(profileObject, 0, fields.Len())
		var err error
		fields.Visit(func(key []byte, item *fastjson.Value) {
			if err != nil {
				return
			}
			var entry any
			entry, err = copyProfileValue(item)
			if err == nil {
				out.set(string(key), entry)
			}
		})
		return out, err
	case fastjson.TypeArray:
		items := value.GetArray()
		out := make([]any, len(items))
		for i, item := range items {
			entry, err := copyProfileValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = entry
		}
		return out, nil
	case fastjson.TypeString:
		return string(value.GetStringBytes()), nil
	case fastjson.TypeNumber:
		// Match encoding/json's rounding and range checks, including for
		// identifiers beyond the exact integer range of a float64.
		var buf [32]byte
		n, err := strconv.ParseFloat(string(value.MarshalTo(buf[:0])), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid profile number")
		}
		if n == 0 {
			return float64(0), nil
		}
		return n, nil
	case fastjson.TypeTrue, fastjson.TypeFalse:
		return value.GetBool(), nil
	case fastjson.TypeNull:
		return nil, nil
	}
	return nil, fmt.Errorf("unknown profile value")
}

func decodeOrderedJSON(data string) (any, error) {
	d := json.NewDecoder(strings.NewReader(data))
	value, err := readProfileValue(d)
	if err != nil {
		return nil, err
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing profile JSON")
	}
	return value, nil
}
func parseProfileJSON(data string) (profileObject, error) {
	value, err := parseOrderedJSON(data)
	if err != nil {
		return nil, err
	}
	object, ok := value.(profileObject)
	if !ok {
		return nil, fmt.Errorf("profile is not an object")
	}
	return object, nil
}
func readProfileValue(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := profileObject{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			value, err := readProfileValue(d)
			if err != nil {
				return nil, err
			}
			object.set(key.(string), value)
		}
		_, err = d.Token()
		return object, err
	case json.Delim('['):
		values := []any{}
		for d.More() {
			value, err := readProfileValue(d)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		_, err = d.Token()
		return values, err
	}
	if n, ok := token.(float64); ok && n == 0 {
		return float64(0), nil
	}
	return token, nil
}
func profileArrayIndex(key string) (uint64, bool) {
	if len(key) == 0 || key[0] < '0' || key[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseUint(key, 10, 32)
	return n, err == nil && n < 4294967295 && strconv.FormatUint(n, 10) == key
}
func (o profileObject) jsonOrder() profileObject {
	if !slices.ContainsFunc(o, func(field pair) bool { _, numeric := profileArrayIndex(field.key); return numeric }) {
		return o
	}
	fields := append(profileObject(nil), o...)
	slices.SortStableFunc(fields, func(a, b pair) int {
		ai, aIndex := profileArrayIndex(a.key)
		bi, bIndex := profileArrayIndex(b.key)
		if aIndex && bIndex {
			if ai < bi {
				return -1
			}
			if ai > bi {
				return 1
			}
			return 0
		}
		if aIndex {
			return -1
		}
		if bIndex {
			return 1
		}
		return 0
	})
	return fields
}

// Keep a single destination for the whole document. Re-encoding every
// nested object through MarshalJSON repeatedly copies and validates its text.
type profileEncoder struct {
	out     *bytes.Buffer
	encoder *json.Encoder
}

// Most profile keys need no escaping with SetEscapeHTML(false). Leave
// control characters, quotes, backslashes and all non-ASCII to encoding/json.
func (e profileEncoder) writeName(name string) error {
	for i := 0; i < len(name); i++ {
		if b := name[i]; b < 0x20 || b >= utf8.RuneSelf || b == '"' || b == '\\' {
			return e.write(name)
		}
	}
	e.out.WriteByte('"')
	e.out.WriteString(name)
	e.out.WriteByte('"')
	return nil
}

func (e profileEncoder) write(value any) error {
	switch v := value.(type) {
	case profileObject:
		e.out.WriteByte('{')
		for i, field := range v.jsonOrder() {
			if i > 0 {
				e.out.WriteByte(',')
			}
			if err := e.writeName(field.key); err != nil {
				return err
			}
			e.out.WriteByte(':')
			if err := e.write(field.value); err != nil {
				return err
			}
		}
		e.out.WriteByte('}')
		return nil
	case []any:
		e.out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				e.out.WriteByte(',')
			}
			if err := e.write(item); err != nil {
				return err
			}
		}
		e.out.WriteByte(']')
		return nil
	case float64:
		if v == 0 {
			value = float64(0)
		}
	}
	if err := e.encoder.Encode(value); err != nil {
		return err
	}
	e.out.Truncate(e.out.Len() - 1) // Encode appends one newline.
	return nil
}
func (o profileObject) MarshalJSON() ([]byte, error) {
	encoded, err := encodeProfileJSON(o)
	return []byte(encoded), err
}

var profileEncodingPool = sync.Pool{New: func() any {
	out := new(bytes.Buffer)
	e := json.NewEncoder(out)
	e.SetEscapeHTML(false)
	return &profileEncoder{out, e}
}}

func encodeProfileJSON(value any) (string, error) {
	var line string
	err := withProfileJSON(value, func(data []byte) { line = string(data) })
	return line, err
}

// The consumer borrows the encoded bytes until it returns. Digests and
// compressors can read them directly. Retained documents need their own copy.
func withProfileJSON(value any, consume func([]byte)) error {
	e := profileEncodingPool.Get().(*profileEncoder)
	if err := e.write(value); err != nil {
		return err
	}
	data := e.out.Bytes()
	if bytes.Contains(data, []byte(`\u202`)) {
		data = []byte(literalJSONSeparators(string(data)))
	}
	consume(data)
	if e.out.Cap() <= maxPooledProfileBytes {
		e.out.Reset()
		profileEncodingPool.Put(e)
	}
	return nil
}

// Only unescape actual separators, preserving text containing a literal
// backslash followed by "u2028" or "u2029" inside source documents.
func literalJSONSeparators(encoded string) string {
	var result strings.Builder
	result.Grow(len(encoded))
	for i := 0; i < len(encoded); {
		if encoded[i] != '\\' {
			result.WriteByte(encoded[i])
			i++
			continue
		}
		start := i
		for i < len(encoded) && encoded[i] == '\\' {
			i++
		}
		count := i - start
		if count%2 == 1 && (strings.HasPrefix(encoded[i:], "u2028") || strings.HasPrefix(encoded[i:], "u2029")) {
			result.WriteString(encoded[start : i-1])
			if encoded[i+4] == '8' {
				result.WriteRune('\u2028')
			} else {
				result.WriteRune('\u2029')
			}
			i += 5
		} else {
			result.WriteString(encoded[start:i])
		}
	}
	return result.String()
}
func supplementProfile(primary, fallback any) any {
	if primary == nil || primary == "" {
		if fallback != nil && fallback != "" {
			return fallback
		}
		return primary
	}
	p, primaryObject := primary.(profileObject)
	f, fallbackObject := fallback.(profileObject)
	if !primaryObject || !fallbackObject {
		return primary
	}
	result := append(profileObject{}, f...)
	for _, field := range p {
		result.set(field.key, supplementProfile(field.value, result.get(field.key)))
	}
	return result
}
