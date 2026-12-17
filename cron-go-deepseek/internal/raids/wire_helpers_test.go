package raids

import (
	"bytes"
	"math"
	"testing"
)

func TestSharedWireHelpersMatchNativeUTF8(t *testing.T) {
	if got := jsToNumber("\ufeff42"); got != 42 {
		t.Fatalf("jsToNumber BOM = %v, want 42", got)
	}
	if got := jsToNumber("\u008542"); !math.IsNaN(got) {
		t.Fatalf("jsToNumber NEL = %v, want NaN", got)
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
	encoded, err := MarshalJSONNoEscape([]string{"<a>&", "x\u2028y\u2029z", "ñ😀"})
	if err != nil {
		t.Fatalf("MarshalJSONNoEscape error: %v", err)
	}
	want := "[\"<a>&\",\"x\u2028y\u2029z\",\"ñ😀\"]"
	if string(encoded) != want {
		t.Fatalf("MarshalJSONNoEscape = %q, want %q", encoded, want)
	}
	if bytes.HasSuffix(encoded, []byte("\n")) {
		t.Fatalf("MarshalJSONNoEscape wrote trailing newline: %q", encoded)
	}
}

func TestRandomUUIDUsesSharedV4Format(t *testing.T) {
	value := RandomUUID()
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		t.Fatalf("RandomUUID shape = %q", value)
	}
	if value[14] != '4' {
		t.Fatalf("RandomUUID version = %q in %q", value[14], value)
	}
	switch value[19] {
	case '8', '9', 'a', 'b':
	default:
		t.Fatalf("RandomUUID variant = %q in %q", value[19], value)
	}
}
