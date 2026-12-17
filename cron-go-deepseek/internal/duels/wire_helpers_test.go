package duels

import (
	"bytes"
	"testing"
)

func TestDuelJSONHelperPreservesNativeUTF8(t *testing.T) {
	encoded, err := marshalJSONNoEscape([]string{"<a>&", "x\u2028y\u2029z", "ñ😀"})
	if err != nil {
		t.Fatalf("marshalJSONNoEscape error: %v", err)
	}
	want := "[\"<a>&\",\"x\u2028y\u2029z\",\"ñ😀\"]"
	if string(encoded) != want || bytes.HasSuffix(encoded, []byte("\n")) {
		t.Fatalf("marshalJSONNoEscape = %q, want %q", encoded, want)
	}
}
