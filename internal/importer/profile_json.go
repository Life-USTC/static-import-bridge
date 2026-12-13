package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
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
func parseOrderedJSON(data string) (any, error) {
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

func (e profileEncoder) write(value any) error {
	switch v := value.(type) {
	case profileObject:
		e.out.WriteByte('{')
		for i, field := range v.jsonOrder() {
			if i > 0 {
				e.out.WriteByte(',')
			}
			if err := e.write(field.key); err != nil {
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
func encodeProfileJSON(value any) (string, error) {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	if err := (profileEncoder{&out, e}).write(value); err != nil {
		return "", err
	}
	return literalJSONSeparators(out.String()), nil
}

// Only unescape actual separators, preserving text containing a literal
// backslash followed by "u2028" or "u2029" inside source documents.
func literalJSONSeparators(encoded string) string {
	if !strings.Contains(encoded, `\u202`) {
		return encoded
	}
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
