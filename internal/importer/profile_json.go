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
	n, err := strconv.ParseUint(key, 10, 32)
	return n, err == nil && n < 4294967295 && strconv.FormatUint(n, 10) == key
}
func (o profileObject) MarshalJSON() ([]byte, error) {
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
	var out bytes.Buffer
	out.WriteByte('{')
	for i, field := range fields {
		if i > 0 {
			out.WriteByte(',')
		}
		key, _ := encodeProfileJSON(field.key)
		out.WriteString(key)
		out.WriteByte(':')
		value, err := encodeProfileJSON(field.value)
		if err != nil {
			return nil, err
		}
		out.WriteString(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}
func encodeProfileJSON(value any) (string, error) {
	// JSON.stringify serializes negative zero as zero.
	if n, ok := value.(float64); ok && n == 0 {
		value = float64(0)
	}
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	if err := e.Encode(value); err != nil {
		return "", err
	}
	encoded := strings.TrimSuffix(out.String(), "\n")
	return literalJSONSeparators(encoded), nil
}

// Only unescape actual separators, preserving text containing a literal
// backslash followed by "u2028" or "u2029" inside source documents.
func literalJSONSeparators(encoded string) string {
	var result strings.Builder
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
