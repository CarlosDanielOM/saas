package defense

import (
	"bytes"
	"strings"
	"testing"
)

func TestDefenseSharedHelperDelegation(t *testing.T) {
	if got := stringsTrim("\ufeff \u00a0ñandú😀\u2028"); got != "ñandú😀" {
		t.Fatalf("stringsTrim BOM/space = %q", got)
	}
	if got := stringsTrim("\u0085ñandú\u0085"); got != "\u0085ñandú\u0085" {
		t.Fatalf("stringsTrim NEL = %q", got)
	}
	if got := trimRunes(strings.Repeat("😀", 5), 3); got != "😀😀😀" {
		t.Fatalf("trimRunes multibyte = %q", got)
	}
	if got := trimRunes("a\xffb", 2); got != "a\xff" {
		t.Fatalf("trimRunes malformed bytes = %q", got)
	}
	numberCases := []struct {
		value float64
		want  string
	}{
		{1e-6, "0.000001"},
		{1e-7, "1e-7"},
		{1e20, "100000000000000000000"},
		{1e21, "1e+21"},
	}
	for _, tc := range numberCases {
		if got := jsStringOrEmpty(tc.value); got != tc.want {
			t.Fatalf("jsStringOrEmpty(%v) = %q, want %q", tc.value, got, tc.want)
		}
		if got := actionJSONText(tc.value); got != tc.want {
			t.Fatalf("actionJSONText(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	encoded, err := marshalNoEscape([]string{"<a>&", "x\u2028y\u2029z", "ñ😀"})
	if err != nil {
		t.Fatalf("marshalNoEscape error: %v", err)
	}
	want := "[\"<a>&\",\"x\u2028y\u2029z\",\"ñ😀\"]"
	if string(encoded) != want || bytes.HasSuffix(encoded, []byte("\n")) {
		t.Fatalf("marshalNoEscape = %q, want %q", encoded, want)
	}
}

func TestNewActionTokenUsesSharedV4Format(t *testing.T) {
	token, err := NewActionToken()
	if err != nil {
		t.Fatalf("NewActionToken error: %v", err)
	}
	if len(token) != 36 || token[8] != '-' || token[13] != '-' || token[18] != '-' || token[23] != '-' {
		t.Fatalf("NewActionToken shape = %q", token)
	}
	if token[14] != '4' {
		t.Fatalf("NewActionToken version = %q in %q", token[14], token)
	}
	switch token[19] {
	case '8', '9', 'a', 'b':
	default:
		t.Fatalf("NewActionToken variant = %q in %q", token[19], token)
	}
}
