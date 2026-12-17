package functions

import (
	"math"
	"strings"
	"testing"
)

func TestCommonValueStringMatchesJSCoercions(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  string
	}{
		{"nil", nil, ""},
		{"string", "ñandú 😀", "ñandú 😀"},
		{"true", true, "true"},
		{"false", false, "false"},
		{"int", int64(-42), "-42"},
		{"float integer", 12.0, "12"},
		{"float fraction", 1.5, "1.5"},
		{"negative zero", math.Copysign(0, -1), "0"},
		{"scientific", 1e21, "1e+21"},
		{"small scientific", 1e-7, "1e-7"},
		{"nan", math.NaN(), "NaN"},
		{"inf", math.Inf(1), "Infinity"},
		{"-inf", math.Inf(-1), "-Infinity"},
		{"string slice", []string{"a", "b"}, "a,b"},
		{"any slice", []any{"a", nil, 2}, "a,,2"},
		{"map", map[string]any{"a": 1}, "[object Object]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ValueString(tc.value)
			if got != tc.want {
				t.Fatalf("ValueString(%#v) = %q, want %q", tc.value, got, tc.want)
			}
		})
	}
}

func TestCommonJoinArgsAndTruthy(t *testing.T) {
	if got := JoinArgs([]any{"hello", nil, 5, "mundo"}, 0); got != "hello  5 mundo" {
		t.Fatalf("JoinArgs = %q", got)
	}
	if got := JoinArgs([]any{"a", "b", "c"}, 1); got != "b c" {
		t.Fatalf("JoinArgs from 1 = %q", got)
	}
	if got := JoinArgs([]any{"a", "b"}, 5); got != "" {
		t.Fatalf("JoinArgs past end = %q", got)
	}
	if got := JoinArgs([]any{"a", "b", "c"}, -1); got != "c" {
		t.Fatalf("JoinArgs negative = %q", got)
	}
	for _, value := range []any{nil, false, "", 0, int64(0), 0.0, math.NaN()} {
		if Truthy(value) {
			t.Fatalf("Truthy(%#v) = true, want false", value)
		}
	}
	for _, value := range []any{true, "0", 1, -1, 0.5, []any{}} {
		if !Truthy(value) {
			t.Fatalf("Truthy(%#v) = false, want true", value)
		}
	}
	if got := FirstTruthy([]any{"", nil, "x", "y"}, "fallback"); got != "x" {
		t.Fatalf("FirstTruthy = %#v", got)
	}
	if got := FirstTruthy([]any{"", nil}, "fallback"); got != "fallback" {
		t.Fatalf("FirstTruthy fallback = %#v", got)
	}
}

func TestCommonNumericHelpers(t *testing.T) {
	for _, value := range []any{"5", " -5 ", "+5", "0", "-0", "007"} {
		if value == "+5" {
			if IsNumericArg(value) {
				t.Fatalf("IsNumericArg(%q) = true, want false", value)
			}
			continue
		}
		if !IsNumericArg(value) {
			t.Fatalf("IsNumericArg(%v) = false, want true", value)
		}
	}
	for _, value := range []any{"", "-", "5.0", "5a", " 1 2 "} {
		if IsNumericArg(value) {
			t.Fatalf("IsNumericArg(%v) = true, want false", value)
		}
	}

	parseCases := []struct {
		text string
		want int64
		ok   bool
	}{
		{"42abc", 42, true},
		{"  -7", -7, true},
		{"+5", 5, true},
		{"", 0, false},
		{"abc", 0, false},
		{"+", 0, false},
		{"999999999999999999999999999", math.MaxInt64, true},
		{"-999999999999999999999999999", math.MinInt64, true},
	}
	for _, tc := range parseCases {
		got, ok := ParseIntPrefix(tc.text)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("ParseIntPrefix(%q) = %d, %v; want %d, %v", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	if got := ParseIntOrZero("0"); got != 0 {
		t.Fatalf("ParseIntOrZero(0) = %d", got)
	}
	if got := ParseIntOrZero("+12"); got != 12 {
		t.Fatalf("ParseIntOrZero(+12) = %d", got)
	}

	indexCases := []struct {
		raw      string
		length   int
		fallback int
		want     int
	}{
		{"0", 5, 0, 0},
		{"5", 5, 0, 5},
		{"9", 5, 0, 5},
		{"-1", 5, 0, 4},
		{"-5", 5, 0, 0},
		{"-9", 5, 0, 0},
		{"bad", 5, 3, 3},
		{"999999999999999999999", 5, 0, 5},
	}
	for _, tc := range indexCases {
		if got := ResolveSliceIndex(tc.raw, tc.length, tc.fallback); got != tc.want {
			t.Fatalf("ResolveSliceIndex(%q,%d,%d) = %d, want %d", tc.raw, tc.length, tc.fallback, got, tc.want)
		}
	}

	numberCases := []struct {
		value any
		want  float64
		ok    bool
	}{
		{"3", 3, true},
		{" 3.5 ", 3.5, true},
		{"", 0, true},
		{"nope", 0, false}, // NaN is reported as !ok=false
		{"Infinity", math.Inf(1), true},
		{"-Infinity", math.Inf(-1), true},
		{"0x10", 16, true},
		{"0b101", 5, true},
		{"0o17", 15, true},
		{"-0x10", 0, false},
		{"1_0", 0, false},
		{nil, 0, true},
		{false, 0, true},
		{true, 1, true},
		{int64(4), 4, true},
	}
	for _, tc := range numberCases {
		got, ok := ParseJavascriptNumber(tc.value)
		if tc.value == "nope" {
			if ok || !math.IsNaN(got) {
				t.Fatalf("ParseJavascriptNumber(nope) = %v, %v; want NaN, false", got, ok)
			}
			continue
		}
		if ok != tc.ok {
			t.Fatalf("ParseJavascriptNumber(%#v) ok = %v, want %v (value %v)", tc.value, ok, tc.ok, got)
		}
		if ok && tc.value != "NaN" && math.Abs(got-tc.want) > 1e-9 {
			t.Fatalf("ParseJavascriptNumber(%#v) = %v, want %v", tc.value, got, tc.want)
		}
	}
	if got := RoundMilliseconds(0.0005); got != 1 {
		t.Fatalf("RoundMilliseconds(0.0005) = %d, want 1", got)
	}
	if got := RoundMilliseconds(1.2344); got != 1234 {
		t.Fatalf("RoundMilliseconds(1.2344) = %d, want 1234", got)
	}
}

func TestCommonUTF8AndSanitize(t *testing.T) {
	if got := RuneLength("ñ😀"); got != 2 {
		t.Fatalf("RuneLength = %d, want 2 (rune semantics, not UTF-16 units)", got)
	}
	if got := RuneLength("e\u0301"); got != 2 {
		t.Fatalf("RuneLength(combining) = %d, want 2", got)
	}
	if got := SanitizeAstInput("the_mighty_$kill%*"); got != `the_mighty_\$kill\%\*` {
		t.Fatalf("SanitizeAstInput = %q", got)
	}
	if got := SanitizeAstInput(""); got != "" {
		t.Fatalf("SanitizeAstInput(empty) = %q", got)
	}
	if got := SanitizeAstInput(0); got != "" {
		t.Fatalf("SanitizeAstInput(0) = %q, want empty", got)
	}
	if got := SanitizeAstInput(5); got != "5" {
		t.Fatalf("SanitizeAstInput(5) = %q", got)
	}
	if strings.Contains(SanitizeAstInput("ñ😀"), `\`) {
		t.Fatal("SanitizeAstInput changed UTF-8 bytes")
	}
}
