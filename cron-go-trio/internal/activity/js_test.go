package activity

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"testing"
	"time"
)

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestBoundedCutsCodePointsNotBytes(t *testing.T) {
	cases := []struct {
		in    string
		limit int
		want  string
	}{
		{"héllo😀wörld", 6, "héllo😀"},
		{"日本語のラベル", 3, "日本語"},
		{"😀😀", 1, "😀"},
		{"short", 64, "short"},
		{"", 5, ""},
		// Invalid bytes become U+FFFD so stored labels stay valid UTF-8.
		{"a\xffb", 3, "a\uFFFDb"},
		// The cut is per code point (not per grapheme), like a bounded rune slice.
		{"👨‍👩‍👧x", 2, "👨\u200d"},
	}
	for _, c := range cases {
		if got := Bounded(c.in, c.limit); got != c.want {
			t.Errorf("Bounded(%q, %d) = %q, want %q", c.in, c.limit, got, c.want)
		}
	}
}

func TestHashMatchesJSONStringify(t *testing.T) {
	cases := []struct {
		values []any
		json   string
	}{
		{[]any{"a", 1.0}, `["a",1]`},
		{[]any{"ñandú😀", 2.5}, `["ñandú😀",2.5]`},
		// JSON.stringify leaves U+2028 and non-ASCII raw, escapes C0 controls.
		{[]any{"x\u2028y", "\x01\"\\\n"}, "[\"x\u2028y\",\"\\u0001\\\"\\\\\\n\"]"},
		{[]any{math.NaN(), nil, 1e21}, `[null,null,1e+21]`},
		{[]any{"chan", 3}, `["chan",3]`},
	}
	for _, c := range cases {
		if got, want := Hash(c.values...), sha(c.json); got != want {
			t.Errorf("Hash(%v) = %s, want sha256(%s) = %s", c.values, got, c.json, want)
		}
	}
	// Replays hash identically: the receipt keys are deterministic.
	if Hash("ch", "emote", "😀") != Hash("ch", "emote", "😀") {
		t.Fatal("hash is not deterministic")
	}
}

func TestNumUsesJSBSONTypes(t *testing.T) {
	if v, ok := Num(5).(int32); !ok || v != 5 {
		t.Errorf("Num(5) = %#v, want int32", Num(5))
	}
	for _, f := range []float64{1.5, math.Copysign(0, -1), 2147483648, -2147483649} {
		if _, ok := Num(f).(float64); !ok {
			t.Errorf("Num(%v) = %#v, want float64", f, Num(f))
		}
	}
}

func TestJSNumber(t *testing.T) {
	cases := map[string]float64{
		"":           0,
		" 42 ":       42,
		"\u00a042\n": 42,
		"0x1f":       31,
		"0b101":      5,
		"1e3":        1000,
		".5":         0.5,
		"-Infinity":  math.Inf(-1),
	}
	for in, want := range cases {
		if got := JSNumber(in); got != want {
			t.Errorf("JSNumber(%q) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{"abc", "1_000", "0x", "12px", "１２"} {
		if got := JSNumber(in); !math.IsNaN(got) {
			t.Errorf("JSNumber(%q) = %v, want NaN", in, got)
		}
	}
}

func TestEnvNumberAndMax(t *testing.T) {
	if got := JSMax(60000, EnvNumber("", 300000)); got != 300000 {
		t.Errorf("default = %v", got)
	}
	if got := JSMax(60000, EnvNumber("10", 300000)); got != 60000 {
		t.Errorf("floor = %v", got)
	}
	if got := JSMax(60000, EnvNumber("nope", 300000)); !math.IsNaN(got) {
		t.Errorf("NaN must propagate like Math.max, got %v", got)
	}
}

func TestNumberString(t *testing.T) {
	cases := map[float64]string{0.1: "0.1", 123: "123", 1e21: "1e+21", 1e-7: "1e-7", -2.5: "-2.5", 0: "0"}
	for in, want := range cases {
		if got := NumberString(in); got != want {
			t.Errorf("NumberString(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestJSRound(t *testing.T) {
	cases := map[float64]float64{2.5: 3, -2.5: -2, 0.49999999999999994: 0, -0.4: 0}
	for in, want := range cases {
		if got := JSRound(in); got != want {
			t.Errorf("JSRound(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestISOAndParseDate(t *testing.T) {
	at := time.Date(2026, 12, 17, 8, 9, 10, 123456789, time.UTC)
	if got := ISO(at); got != "2026-12-17T08:09:10.123Z" {
		t.Errorf("ISO = %s", got)
	}
	parsed, ok := ParseDate("2026-12-17T08:09:10.123456Z")
	if !ok || !parsed.Equal(time.Date(2026, 12, 17, 8, 9, 10, 123000000, time.UTC)) {
		t.Errorf("ParseDate = %v %v, want millisecond precision", parsed, ok)
	}
	if _, ok := ParseDate("not a date"); ok {
		t.Error("ParseDate accepted garbage")
	}
}
