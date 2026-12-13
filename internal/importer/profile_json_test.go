package importer

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/valyala/fastjson"
)

func TestProfileNameEscaping(t *testing.T) {
	var out bytes.Buffer
	reference := json.NewEncoder(&out)
	reference.SetEscapeHTML(false)
	check := func(key string) {
		t.Helper()
		out.Reset()
		if err := reference.Encode(map[string]int{key: 1}); err != nil {
			t.Fatal(err)
		}
		want := literalJSONSeparators(strings.TrimSuffix(out.String(), "\n"))
		got, err := encodeProfileJSON(profileObject{{key, 1}})
		if err != nil || got != want {
			t.Fatalf("key %q: got %q, want %q (%v)", key, got, want, err)
		}
	}
	for _, key := range []string{"", "0", "<tag>&", "序🧪", "\u2028\u2029", "\\u2028\\u2029", "a\\\"\n"} {
		check(key)
	}
	for i := 0; i <= 255; i++ {
		check("prefix" + string([]byte{byte(i)}) + "suffix")
	}
}

func TestProfileScratchOwnership(t *testing.T) {
	const body = `{"name":"介绍","list":[true,null,{"abbr":"A\\B"}],"code":"T1"}`
	var parser fastjson.Parser
	parsed, err := parser.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	original, err := copyProfileValue(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parser.Parse(`{"code":"替换","note":[true,null,{"test":"X\\Y"}],"name":"T2"}`); err != nil {
		t.Fatal(err)
	}
	text, err := encodeProfileJSON(original)
	if err != nil || text != body {
		t.Fatalf("parser reuse changed the document: %q (%v)", text, err)
	}
	if err := withProfileJSON(profileObject{{"invalid", math.NaN()}}, func([]byte) {
		t.Fatal("consumer received a partial document")
	}); err == nil {
		t.Fatal("invalid JSON number accepted")
	}
	next, err := encodeProfileJSON([]any{-1, true})
	if err != nil || next != "[-1,true]" || text != body {
		t.Fatalf("encoder output changed across calls: %q and %q (%v)", text, next, err)
	}
}

func TestProfileNumericAndSizeBoundaries(t *testing.T) {
	value, err := parseOrderedJSON("-0e-8")
	if err != nil || value != float64(0) || math.Signbit(value.(float64)) {
		t.Fatalf("negative zero survived normalization: %v (%v)", value, err)
	}
	large := strings.Repeat("文", maxPooledProfileBytes/3+1)
	got, err := parseProfileJSON(`{"name":"` + large + `"}`)
	if err != nil || got.get("name") != large {
		t.Fatalf("large profile changed: %v", err)
	}
}

func FuzzOrderedProfileDecoder(f *testing.F) {
	for _, input := range []string{
		`{"z":-0,"10":2,"2":1,"z":4,"<":[{},[],null,true,false]}`,
		`{"x":"科大🧪","a\"b":"\n\t\r\b\f\"\\\/"}`,
		`{"a":[9007199254740993,1.7976931348623157e308,5e-324,-0e-8]}`,
		`{"a":"\ud800","b":"\ud83d\ude00","c":"\\u2028"}`,
		`{"x":1e9999}`, `{"x":NaN}`, `{"x":01}`, `{"x":"\q"}`, `{} {}`, "\"\xff\"",
		strings.Repeat("[", 350) + "3" + strings.Repeat("]", 350),
	} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		want, baselineErr := decodeOrderedJSON(input)
		got, err := parseOrderedJSON(input)
		if (err == nil) != (baselineErr == nil) {
			t.Fatalf("accepted inputs differ, got %v, reference %v", err, baselineErr)
		}
		if err == nil && !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded values differ, got %#v, reference %#v", got, want)
		}
	})
}
