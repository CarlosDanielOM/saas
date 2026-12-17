package roles

import (
	"bytes"
	"testing"
	"time"
)

func TestRolesSharedWireHelpers(t *testing.T) {
	if got := jsTrim("\ufeff  ñandú😀 \u00a0"); got != "ñandú😀" {
		t.Fatalf("jsTrim = %q", got)
	}
	if got := jsTrim("\u0085ñandú\u0085"); got != "\u0085ñandú\u0085" {
		t.Fatalf("jsTrim NEL = %q", got)
	}
	at := time.Date(2026, 11, 2, 1, 2, 3, 456_789_000, time.FixedZone("x", -5*3600))
	if got := isoTimestamp(at); got != "2026-11-02T06:02:03.456Z" {
		t.Fatalf("isoTimestamp = %q", got)
	}
	encoded, err := marshalJSONNoEscape([]string{"<a>&", "x\u2028y\u2029z", "ñ😀"})
	if err != nil {
		t.Fatalf("marshalJSONNoEscape error: %v", err)
	}
	want := "[\"<a>&\",\"x\u2028y\u2029z\",\"ñ😀\"]"
	if string(encoded) != want || bytes.HasSuffix(encoded, []byte("\n")) {
		t.Fatalf("marshalJSONNoEscape = %q, want %q", encoded, want)
	}
}
