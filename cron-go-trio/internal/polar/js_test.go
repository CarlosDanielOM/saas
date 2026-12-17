package polar

import (
	"encoding/json"
	"math"
	"testing"
)

func TestStringifyMatchesJavaScript(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{Object{{"b", 1.0}, {"a", "x"}, {"skip", Undefined}, {"c", nil}}, `{"b":1,"a":"x","c":null}`},
		{"<a&b>\u2028é😀\x01\"\\", "\"<a&b>\u2028é😀\\u0001\\\"\\\\\""},
		{[]any{1e21, 1.5e-7, 0.1, 123456789.0, math.Copysign(0, -1), math.NaN()}, `[1e+21,1.5e-7,0.1,123456789,0,null]`},
		{"bad\xffutf8", "\"bad\uFFFDutf8\""},
	}
	for _, c := range cases {
		got, err := Stringify(c.in)
		if err != nil || string(got) != c.want {
			t.Errorf("Stringify(%#v) = %s, %v; want %s", c.in, got, err, c.want)
		}
	}
}

func TestStringsAreNativeUTF8(t *testing.T) {
	if got := Lower("\u0130STANBUL \u039f\u0394\u039f\u03a3 \u03a3"); got != "i\u0307stanbul \u03bf\u03b4\u03bf\u03c2 \u03c3" {
		t.Errorf("Lower = %q", got)
	}
	if got := Lower("USD"); got != "usd" {
		t.Errorf("Lower ascii = %q", got)
	}
	if got := Trim("\ufeff\u00a0 Gift 🎁\u3000\n"); got != "Gift 🎁" {
		t.Errorf("Trim = %q", got)
	}
	if got := Trim("\u0085x\u0085"); got != "\u0085x\u0085" {
		t.Errorf("Trim must keep U+0085, got %q", got)
	}
	if got := EncodeURIComponent("é !*'()~/?#"); got != "%C3%A9%20!*'()~%2F%3F%23" {
		t.Errorf("EncodeURIComponent = %q", got)
	}
	if got := SearchParams("q", "a b~*", "ñ", "日本"); got != "q=a+b%7E*&%C3%B1=%E6%97%A5%E6%9C%AC" {
		t.Errorf("SearchParams = %q", got)
	}
}

func TestDatesTruncateLikeV8(t *testing.T) {
	d, ok := ParseDate("2026-03-01T10:00:00.123456Z")
	if !ok || ISO(d) != "2026-03-01T10:00:00.123Z" {
		t.Fatalf("ParseDate = %v %v", ISO(d), ok)
	}
	if _, ok := ParseDate("not a date"); ok {
		t.Fatal("invalid date parsed")
	}
	if d, ok := ParseDate("2026-03-01"); !ok || ISO(d) != "2026-03-01T00:00:00.000Z" {
		t.Fatal("date-only must be UTC")
	}
}

func TestValueKeepsUndefinedNullAndValue(t *testing.T) {
	var v Value
	if err := json.Unmarshal([]byte(`{"a":null,"b":0,"c":"x","d":{"e":true}}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.Get("missing").Present || !v.Get("a").Null() || v.Get("a").Truthy() || v.Get("b").Truthy() || !v.Get("b").IsNum(0) {
		t.Fatal("presence or truthiness wrong")
	}
	if !v.Get("d").Get("e").IsTrue() || v.Get("c").Get("x").Present || !v.Get("c").Is("x") {
		t.Fatal("optional chaining wrong")
	}
	if !math.IsNaN(v.Get("missing").Number()) || v.Get("a").Number() != 0 || Of(" 12 ").Number() != 12 || !math.IsNaN(Of("0x10").Number()) {
		t.Fatal("ToNumber wrong")
	}
}

func TestJSNumberUsesNodeBSONTypes(t *testing.T) {
	if _, ok := JSNumber(50).(int32); !ok {
		t.Fatal("integer must be int32")
	}
	if _, ok := JSNumber(3e9).(float64); !ok {
		t.Fatal("out of int32 range must be double")
	}
	if _, ok := JSNumber(1.5).(float64); !ok {
		t.Fatal("fraction must be double")
	}
}
