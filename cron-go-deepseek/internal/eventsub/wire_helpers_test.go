package eventsub

import (
	"bytes"
	"testing"
	"time"
)

func TestSharedWireHelpersPreserveNativeUTF8(t *testing.T) {
	if got := jsTrim("\ufeff  ñandú😀 \u00a0"); got != "ñandú😀" {
		t.Fatalf("jsTrim = %q", got)
	}
	if got := jsTrim("\u0085ñandú\u0085"); got != "\u0085ñandú\u0085" {
		t.Fatalf("jsTrim NEL = %q", got)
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
		if got := jsStringValue(tc.value); got != tc.want {
			t.Fatalf("jsStringValue(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	encoded, err := encodeJSONNoEscape([]string{"<a>&", "x\u2028y\u2029z", "ñ😀"})
	if err != nil {
		t.Fatalf("encodeJSONNoEscape error: %v", err)
	}
	want := "[\"<a>&\",\"x\u2028y\u2029z\",\"ñ😀\"]"
	if string(encoded) != want || bytes.HasSuffix(encoded, []byte("\n")) {
		t.Fatalf("encodeJSONNoEscape = %q, want %q", encoded, want)
	}
	parsed, ok := parseDateValue("\ufeff2026-01-02T03:04:05Z")
	if !ok || !parsed.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("parseDateValue BOM date = %v ok=%v", parsed, ok)
	}
}
