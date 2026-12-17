package activity

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

func TestJSStringifyPartsMatchesJSONStringify(t *testing.T) {
	parts := []any{"chanñ😀\"\\\n\x01", "2026-10-19T00:00:00.000Z", "emote", "<&>"}
	want := `["chanñ😀\"\\\n\u0001","2026-10-19T00:00:00.000Z","emote","<&>"]`
	if got := JSStringifyParts(parts...); got != want {
		t.Fatalf("JSStringifyParts = %q, want %q", got, want)
	}
	// The hash must be over the exact UTF-8 JSON bytes, not code units.
	sum := sha256.Sum256([]byte(want))
	if got := HashParts(parts...); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("HashParts = %s, want %s", got, hex.EncodeToString(sum[:]))
	}
	if got := HashParts("c", 2, "x"); got != HashParts("c", 2, "x") {
		t.Fatal("hash must be deterministic")
	}
	if got := JSStringifyParts("a", int64(2), float64(3)); got != `["a",2,3]` {
		t.Fatalf("numeric stringify = %q", got)
	}
}

func TestDashboardDayAndRangeStartUseUTC(t *testing.T) {
	at := time.Date(2026, 10, 19, 23, 59, 59, 999_000_000, time.FixedZone("x", -5*3600))
	day := DashboardDayStart(at)
	if day.Format(time.RFC3339) != "2026-10-20T00:00:00Z" {
		t.Fatalf("DashboardDayStart = %s", day.Format(time.RFC3339))
	}
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	if got := DashboardRangeStart(7, now).Format(time.RFC3339); got != "2026-10-13T00:00:00Z" {
		t.Fatalf("range start 7 = %s", got)
	}
	if got := DashboardRangeStart(30, now).Format(time.RFC3339); got != "2026-09-20T00:00:00Z" {
		t.Fatalf("range start 30 = %s", got)
	}
}

func TestBoundedUsesRunesNotUTF16(t *testing.T) {
	if got := Bounded("ñ😀abc", 2); got != "ñ😀" {
		t.Fatalf("Bounded multibyte = %q", got)
	}
	if got := Bounded("ñ😀abc", 100); got != "ñ😀abc" {
		t.Fatalf("Bounded short = %q", got)
	}
}

func TestSafePositiveIntegerAndScalar(t *testing.T) {
	if _, ok := SafePositiveInteger(0); ok {
		t.Fatal("zero must be rejected")
	}
	if _, ok := SafePositiveInteger(1.5); ok {
		t.Fatal("fraction must be rejected")
	}
	if got, ok := SafePositiveInteger(3); !ok || got != 3 {
		t.Fatalf("safe integer = %d %v", got, ok)
	}
	if got := Scalar(-1); got != 0 {
		t.Fatalf("Scalar(-1) = %v", got)
	}
	if got := Rounded(1.234); got != 1.23 {
		t.Fatalf("Rounded = %v", got)
	}
}
