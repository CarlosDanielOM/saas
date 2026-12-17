package ast

import (
	"math"
	"testing"
)

func TestFormatNumberMatchesJS(t *testing.T) {
	// Runtime float64 addition: the constant expression 0.1 + 0.2 would be
	// folded exactly to 0.3 by the compiler.
	a, b := 0.1, 0.2
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0"}, {math.Copysign(0, -1), "0"}, {1, "1"}, {-1, "-1"}, {1.5, "1.5"}, {a + b, "0.30000000000000004"},
		{1e21, "1e+21"}, {1e20, "100000000000000000000"}, {1.5e-7, "1.5e-7"}, {0.000001, "0.000001"},
		{123456789.125, "123456789.125"}, {-2.5e30, "-2.5e+30"}, {math.Inf(1), "Infinity"}, {math.NaN(), "NaN"},
	}
	for _, c := range cases {
		if got := FormatNumber(c.in); got != c.want {
			t.Errorf("FormatNumber(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseFloatAndNumber(t *testing.T) {
	floats := map[string]float64{"5abc": 5, "  3.5e2x": 350, ".5": 0.5, "-.5": -0.5, "+5": 5, "0x10": 0, "1e": 1, "\u00a07": 7}
	for in, want := range floats {
		if got := ParseFloat(in); got != want {
			t.Errorf("ParseFloat(%q) = %v, want %v", in, got, want)
		}
	}
	if !math.IsNaN(ParseFloat("abc")) || !math.IsInf(ParseFloat("-Infinityx"), -1) {
		t.Error("ParseFloat NaN/Infinity handling")
	}
	numbers := map[string]float64{"": 0, "  ": 0, "0x10": 16, "1e3": 1000, " 42 ": 42, "5.": 5, "0b101": 5}
	for in, want := range numbers {
		if got := StringToNumber(in); got != want {
			t.Errorf("StringToNumber(%q) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{"abc", "1_000", "-0x10", "5abc", "1e"} {
		if !math.IsNaN(StringToNumber(in)) {
			t.Errorf("StringToNumber(%q) should be NaN", in)
		}
	}
}

func TestTruthinessAndText(t *testing.T) {
	truthy := []Value{true, 1.0, "true", " TRUE ", "1", "yes", "ñ", []string{"a"}}
	falsy := []Value{nil, Null{}, false, 0.0, "false", "0", "", "  ", []string{}}
	for _, v := range truthy {
		if !IsTruthy(v) {
			t.Errorf("IsTruthy(%#v) = false", v)
		}
	}
	for _, v := range falsy {
		if IsTruthy(v) {
			t.Errorf("IsTruthy(%#v) = true", v)
		}
	}
	if Text(nil) != "" || JSString(nil) != "undefined" || JSString(Null{}) != "null" || Text(Null{}) != "" {
		t.Error("undefined/null text")
	}
	if JSString([]Value{"a", nil, 2.0, Object{JSON: `{}`}}) != "a,,2,[object Object]" {
		t.Error("array join")
	}
}

func TestUnicodeHelpers(t *testing.T) {
	if Trim("\u2003\ufeffhola\u3000\n") != "hola" {
		t.Error("Trim must remove Unicode spaces and BOM")
	}
	if Trim("\u0085x") != "\u0085x" {
		t.Error("U+0085 is not JS whitespace")
	}
	if Lower("ÉCOLE Ñandú") != "école ñandú" {
		t.Errorf("Lower = %q", Lower("ÉCOLE Ñandú"))
	}
	if got := SplitSpace(" a\u00a0b\u2028c  "); len(got) != 3 || got[2] != "c" {
		t.Errorf("SplitSpace = %q", got)
	}
	if clipRunes("ñandú🎉x", 6) != "ñandú🎉" {
		t.Error("clipRunes counts runes")
	}
}

func TestJSONStringifyAndParse(t *testing.T) {
	got := StringifyJSON([]Value{"a\"b\\c\n\u0001<&>é🎉", 1.5, true, nil, []string{"x"}})
	want := `["a\"b\\c\n\u0001<&>é🎉",1.5,true,null,["x"]]`
	if got != want {
		t.Errorf("StringifyJSON = %s, want %s", got, want)
	}
	if StringifyJSON(string([]byte{'a', 0xff})) != "\"a\uFFFD\"" {
		t.Error("invalid UTF-8 must become U+FFFD")
	}
	v, ok := ParseJSON(` [1, "ñ", {"b": 1,  "a": [2]}, null, false] `)
	if !ok {
		t.Fatal("ParseJSON failed")
	}
	arr := v.([]Value)
	if arr[0] != 1.0 || arr[1] != "ñ" || arr[2].(Object).JSON != `{"b":1,"a":[2]}` || arr[3] != (Null{}) || arr[4] != false {
		t.Errorf("ParseJSON = %#v", arr)
	}
	if StringifyJSON(arr) != `[1,"ñ",{"b":1,"a":[2]},null,false]` {
		t.Errorf("round trip = %s", StringifyJSON(arr))
	}
	if _, ok := ParseJSON("[1,]"); ok {
		t.Error("trailing comma must fail")
	}
	if got := parseStoredArray("5"); len(got) != 1 || got[0] != "5" {
		t.Errorf("scalar stored array = %#v", got)
	}
	if got := parseStoredArray("hello"); len(got) != 0 {
		t.Errorf("invalid stored array = %#v", got)
	}
	if got := parseIterable("solo"); len(got) != 1 || got[0] != "solo" {
		t.Errorf("parseIterable = %#v", got)
	}
}

func TestResolveArrayIndex(t *testing.T) {
	cases := []struct {
		v    Value
		n    int
		want int
	}{{"1", 3, 1}, {"-1", 3, 2}, {"-4", 3, -1}, {" 2x", 3, 2}, {"x", 3, -1}, {1.9, 3, 1}, {"99999999999999", 3, -1}, {nil, 3, -1}}
	for _, c := range cases {
		if got := resolveArrayIndex(c.v, c.n); got != c.want {
			t.Errorf("resolveArrayIndex(%#v, %d) = %d, want %d", c.v, c.n, got, c.want)
		}
	}
}

func TestRoundingBoundaries(t *testing.T) {
	for _, tc := range []struct{ input, want float64 }{
		{math.Nextafter(0.5, 0), 0}, {0.5, 1}, {1.5, 2}, {-1.5, -1},
		{-0.5, math.Copysign(0, -1)}, {math.Nextafter(-0.5, -1), -1},
		{math.Inf(1), math.Inf(1)}, {math.Inf(-1), math.Inf(-1)},
	} {
		if got := jsRound(tc.input); math.Float64bits(got) != math.Float64bits(tc.want) {
			t.Errorf("round(%g) = %g, want %g", tc.input, got, tc.want)
		}
	}
	if !math.IsNaN(jsRound(math.NaN())) {
		t.Fatal("round(NaN) must be NaN")
	}
}
