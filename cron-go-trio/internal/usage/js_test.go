package usage

import (
	"math"
	"strings"
	"testing"
	"time"

	"dimacron/internal/doc"
)

func TestNumberStringMatchesJavaScript(t *testing.T) {
	cases := map[float64]string{
		0: "0", math.Copysign(0, -1): "0", 1: "1", 1.5: "1.5", -2.5e-10: "-2.5e-10", 1e21: "1e+21",
		123456789012345680000: "123456789012345680000", 1e-7: "1e-7", 0.000001: "0.000001",
		1734412345678: "1734412345678",
		math.NaN():    "NaN", math.Inf(1): "Infinity", math.Inf(-1): "-Infinity",
	}
	for in, want := range cases {
		if got := doc.FormatNumber(in); got != want {
			t.Errorf("doc.FormatNumber(%v) = %q, want %q", in, got, want)
		}
	}
	tenth, fifth := 0.1, 0.2 // runtime sum: constant arithmetic would be exact
	if got := doc.FormatNumber(tenth + fifth); got != "0.30000000000000004" {
		t.Errorf("doc.FormatNumber(0.1+0.2) = %q", got)
	}
}

func TestStringToNumberMatchesJavaScript(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"", 0}, {"  12 ", 12}, {"\uFEFF7\u3000", 7}, {"0x10", 16}, {"0b11", 3}, {"0o17", 15}, {"1e3", 1000},
		{".5", 0.5}, {"5.", 5}, {"-0", 0}, {"Infinity", math.Inf(1)}, {"-Infinity", math.Inf(-1)}, {"1e400", math.Inf(1)},
	}
	for _, c := range cases {
		if got := doc.StringToNumber(c.in); got != c.want {
			t.Errorf("Number(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	for _, in := range []string{"1_000", "inf", "NaN", "0x", "0x1p3", "+", "1e", "12abc", "\u00851", "١٢"} {
		if got := doc.StringToNumber(in); !math.IsNaN(got) {
			t.Errorf("Number(%q) = %v, want NaN", in, got)
		}
	}
}

func TestToNumberCoercesJSONValues(t *testing.T) {
	if jsToNumber(nil, true) != 0 || !math.IsNaN(jsToNumber(nil, false)) || jsToNumber(true, true) != 1 {
		t.Fatal("null, undefined or boolean coercion differs")
	}
	if jsToNumber([]any{"5"}, true) != 5 || jsToNumber([]any{}, true) != 0 || !math.IsNaN(jsToNumber(map[string]any{}, true)) {
		t.Fatal("array or object coercion differs")
	}
}

func TestTrimAndPrefixUseCodePoints(t *testing.T) {
	if got := doc.TrimSpace("\uFEFF\u00A0 hé \u2028"); got != "hé" {
		t.Fatalf("trim = %q", got)
	}
	if got := doc.TrimSpace("\u0085x\u0085"); got != "\u0085x\u0085" {
		t.Fatalf("NEL is not JavaScript whitespace, got %q", got)
	}
	if got := doc.LimitRunes("ñ😀ab", 2); got != "ñ😀" {
		t.Fatalf("doc.LimitRunes = %q", got)
	}
	if got := jsLower("İK"); got != "i\u0307k" {
		t.Fatalf("jsLower = %q", got)
	}
}

func TestParseDateFollowsTheECMAScriptFormat(t *testing.T) {
	valid := map[string]string{
		"2026-12-17T05:25:21.123456Z":    "2026-12-17T05:25:21.123Z",
		"2026-12-17":                     "2026-12-17T00:00:00.000Z",
		"2026-12":                        "2026-12-01T00:00:00.000Z",
		"2026-12-17T05:25:21+02:00":      "2026-12-17T03:25:21.000Z",
		"2026-12-17T24:00:00Z":           "2026-12-18T00:00:00.000Z",
		"+275760-09-13T00:00:00.000Z":    "+275760-09-13T00:00:00.000Z",
		"-000001-01-01T00:00:00.000Z":    "-000001-01-01T00:00:00.000Z",
		"2026-12-17T05:25:21.1234+00:00": "2026-12-17T05:25:21.123Z",
	}
	for in, want := range valid {
		got, ok := ParseDate(in)
		if !ok || ISO(got) != want {
			t.Errorf("ParseDate(%q) = %v %v, want %s", in, ISO(got), ok, want)
		}
	}
	for _, in := range []string{"", "2026-13-01", "2026-12-32", "Dec 17 2026", "2026-12-17T25:00Z", "2026-12-17T24:00:01Z",
		"+275760-09-13T00:00:00.001Z", "-000000-01-01", "1700000000000", "２０２６-01-01", "2026-12-17Z"} {
		if _, ok := ParseDate(in); ok {
			t.Errorf("ParseDate(%q) accepted an invalid date", in)
		}
	}
}

func TestDateFromValueAcceptsNumbersLikeNewDate(t *testing.T) {
	at, ok := dateFromValue(1734412345678.9, true)
	if !ok || at.UnixMilli() != 1734412345678 {
		t.Fatalf("number date = %v %v", at, ok)
	}
	if _, ok := dateFromValue(map[string]any{}, true); ok {
		t.Fatal("object date must be invalid")
	}
	if at, ok := dateFromValue(nil, true); !ok || !at.Equal(time.UnixMilli(0)) {
		t.Fatal("new Date(null) is the epoch")
	}
}

func TestQuoteJSONMatchesStringify(t *testing.T) {
	got := StringifyJSON(Object{{"a", "<&>\u2028é\x01\"\\"}, {"n", math.NaN()}, {"i", int64(3)}, {"z", nil}})
	want := `{"a":"<&>` + "\u2028" + `é\u0001\"\\","n":null,"i":3,"z":null}`
	if got != want {
		t.Fatalf("StringifyJSON = %s, want %s", got, want)
	}
}

func TestLocaleCompareOrdersLikeICU(t *testing.T) {
	ordered := []string{"_", "-", ":", "0", "9", "a", "A", "b", "B", "z", "é"}
	for i := 0; i+1 < len(ordered); i++ {
		if localeCompare(ordered[i], ordered[i+1]) >= 0 {
			t.Errorf("%q should sort before %q", ordered[i], ordered[i+1])
		}
	}
	if localeCompare("ai_agent", "ai_chat") >= 0 || localeCompare("abc", "abc") != 0 {
		t.Fatal("category order differs")
	}
}

func TestJSRoundRoundsHalvesUp(t *testing.T) {
	for in, want := range map[float64]float64{2.5: 3, -2.5: -2, 0.49999999999999994: 0, -0.4: 0, 1234.5: 1235} {
		if got := jsRound(in); got != want {
			t.Errorf("Math.round(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestBSONNumberMatchesTheNodeSerializer(t *testing.T) {
	if _, ok := doc.NumberValue(150).(int32); !ok {
		t.Fatal("integral credits must be int32")
	}
	if _, ok := doc.NumberValue(0.5).(float64); !ok {
		t.Fatal("fractional credits must be double")
	}
	if _, ok := doc.NumberValue(3e9).(float64); !ok {
		t.Fatal("integers beyond int32 must be double")
	}
}

func TestFormAndURIEncoding(t *testing.T) {
	if got := formEncode("a b~*é"); got != "a+b%7E*%C3%A9" {
		t.Fatalf("formEncode = %q", got)
	}
	if got := encodeURIComponent("o/1 ~'é"); got != "o%2F1%20~'%C3%A9" {
		t.Fatalf("encodeURIComponent = %q", got)
	}
	if !strings.HasPrefix(NewUUID()[14:], "4") {
		t.Fatal("UUID must be version 4")
	}
}
