package doc

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMarshalWritesRawUTF8LikeJSONStringify(t *testing.T) {
	value := bson.D{
		{Key: "text", Value: "<b>&</b> \u2028\u2029 \"q\" \\ \x01\x1f\x7f\t\n 🎉 ñ 漢"},
		{Key: "bad", Value: "a\xffb"},
		{Key: "n", Value: 1e21},
		{Key: "small", Value: 1e-7},
		{Key: "int", Value: int64(42)},
		{Key: "nan", Value: math.NaN()},
		{Key: "when", Value: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)},
		{Key: "id", Value: bson.ObjectID{0x65, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}},
		{Key: "list", Value: []any{nil, true, func() {}, 2.5}},
		{Key: "skip", Value: func() {}},
		{Key: "empty", Value: bson.D{}},
	}
	got, err := MarshalString(value)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"text":"<b>&</b> ` + "\u2028\u2029" + ` \"q\" \\ \u0001\u001f` + "\x7f" + `\t\n 🎉 ñ 漢","bad":"a` + "\uFFFD" +
		`b","n":1e+21,"small":1e-7,"int":42,"nan":null,"when":"2026-11-02T00:00:00.000Z","id":"6501020304050607` +
		`08090a0b","list":[null,true,null,2.5],"empty":{}}`
	if got != want {
		t.Fatalf("Marshal\n got %s\nwant %s", got, want)
	}
	if _, err := Marshal(func() {}); err == nil {
		t.Fatal("top-level function must fail")
	}
}

func TestMarshalOrdersPropertiesLikeJavaScript(t *testing.T) {
	ordered, _ := MarshalString(bson.D{{Key: "b", Value: 1}, {Key: "10", Value: 2}, {Key: "a", Value: 3}, {Key: "2", Value: 4}, {Key: "b", Value: 5}})
	if ordered != `{"2":4,"10":2,"b":5,"a":3}` {
		t.Fatalf("bson.D order = %s", ordered)
	}
	mapped, _ := MarshalString(map[string]any{"z": 1, "a": 2, "1": 3, "01": 4})
	if mapped != `{"1":3,"01":4,"a":2,"z":1}` {
		t.Fatalf("map order = %s", mapped)
	}
	type row struct {
		Name    string `json:"name"`
		Skip    string `json:"-"`
		Empty   string `json:"empty,omitempty"`
		Count   int
		private int
	}
	structured, _ := MarshalString(row{Name: "Zoë", Count: 3, private: 1})
	if structured != `{"name":"Zoë","Count":3}` {
		t.Fatalf("struct = %s", structured)
	}
}

func TestMarshalIndentMatchesStringifyWithTwoSpaces(t *testing.T) {
	got, err := MarshalIndent(bson.D{
		{Key: "mode", Value: "once"},
		{Key: "flags", Value: bson.D{{Key: "RUN_ONCE", Value: true}}},
		{Key: "list", Value: []any{1, "é"}},
		{Key: "none", Value: bson.D{}},
		{Key: "empty", Value: []any{}},
	}, "  ")
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"mode\": \"once\",\n  \"flags\": {\n    \"RUN_ONCE\": true\n  },\n  \"list\": [\n    1,\n    \"é\"\n  ],\n  \"none\": {},\n  \"empty\": []\n}"
	if string(got) != want {
		t.Fatalf("MarshalIndent\n%s\nwant\n%s", got, want)
	}
}

type valued struct{ name string }

func (v valued) JSValue() any { return bson.D{{Key: "name", Value: v.name}} }

type foreign struct{}

func (foreign) MarshalJSON() ([]byte, error) { return []byte(`{"html":"\u003cb\u003e","n":1.0}`), nil }

func TestMarshalUsesValuerAndNormalizesForeignJSON(t *testing.T) {
	got, _ := MarshalString(bson.D{{Key: "v", Value: valued{"ü"}}, {Key: "p", Value: &valued{"x"}}, {Key: "f", Value: foreign{}}})
	if got != `{"v":{"name":"ü"},"p":{"name":"x"},"f":{"html":"<b>","n":1}}` {
		t.Fatalf("got %s", got)
	}
}

func TestParseRoundTripsJavaScriptWire(t *testing.T) {
	input := `{"b":1,"2":"dos","b":"last","s":"\u00e9\ud83d\ude00 raw 😀 <&>","lone":"\ud800","n":1e400,"arr":[1,{"x":null}],"f":-0.5}`
	parsed, err := Parse([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	document := parsed.(bson.D)
	if document[0].Key != "2" || document[1].Key != "b" || String(document, "b") != "last" {
		t.Fatalf("property order = %v", document)
	}
	if String(document, "s") != "é😀 raw 😀 <&>" || String(document, "lone") != "\uFFFD" {
		t.Fatalf("strings = %q %q", String(document, "s"), String(document, "lone"))
	}
	if !math.IsInf(Float(document, "n"), 1) || Float(document, "f") != -0.5 {
		t.Fatal("numbers")
	}
	if value, ok := Lookup(document, "arr.1.x"); !ok || value != nil {
		t.Fatal("nested null")
	}
	out, _ := MarshalString(document)
	if out != `{"2":"dos","b":"last","s":"é😀 raw 😀 <&>","lone":"`+"\uFFFD"+`","n":null,"arr":[1,{"x":null}],"f":-0.5}` {
		t.Fatalf("re-marshal = %s", out)
	}
	for _, bad := range []string{``, `{`, `{"a":1} x`, `[1,]`, `nul`, `{"a" 1}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
	if _, err := ParseObject([]byte(`[1]`)); err == nil {
		t.Fatal("ParseObject must reject arrays")
	}
}

func TestMarshalAgreesWithEncodingJSONOnPlainASCII(t *testing.T) {
	value := map[string]any{"a": []any{1.5, "x", false, nil}, "b": map[string]any{"c": "d"}}
	ours, _ := Marshal(value)
	theirs, _ := json.Marshal(value)
	if string(ours) != string(theirs) {
		t.Fatalf("ours %s theirs %s", ours, theirs)
	}
	if strings.Contains(string(ours), "\\u003c") {
		t.Fatal("unexpected escape")
	}
}
