package wire

import (
	"testing"
	"time"
)

func TestFormatISOConvertsUTCAndTruncatesMilliseconds(t *testing.T) {
	zoned := time.Date(2026, 11, 2, 1, 2, 3, 456_789_123, time.FixedZone("x", -5*3600))
	if got := FormatISO(zoned); got != "2026-11-02T06:02:03.456Z" {
		t.Fatalf("FormatISO zoned = %q", got)
	}
	subMillis := time.Date(2026, 11, 2, 1, 2, 3, 456_789_123, time.UTC)
	if got := FormatISO(subMillis); got != "2026-11-02T01:02:03.456Z" {
		t.Fatalf("FormatISO sub-millisecond = %q", got)
	}
	exactMillis := time.Date(2026, 11, 2, 1, 2, 3, 456_000_000, time.UTC)
	if got := FormatISO(exactMillis); got != "2026-11-02T01:02:03.456Z" {
		t.Fatalf("FormatISO millisecond = %q", got)
	}
}
