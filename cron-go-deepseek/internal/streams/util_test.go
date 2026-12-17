package streams

import (
	"math"
	"testing"
	"time"
)

func TestSharedWireHelpersInStreams(t *testing.T) {
	if got := isoMillis(time.Time{}); got != "0001-01-01T00:00:00.000Z" {
		t.Fatalf("isoMillis zero = %q", got)
	}
	zoned := time.Date(2026, 11, 2, 1, 2, 3, 456_789_000, time.FixedZone("x", -5*3600))
	if got := isoMillis(zoned); got != "2026-11-02T06:02:03.456Z" {
		t.Fatalf("isoMillis zoned = %q", got)
	}
	numberCases := []struct {
		value float64
		want  string
	}{
		{120, "120"},
		{1e-6, "0.000001"},
		{1e-7, "1e-7"},
		{1e20, "100000000000000000000"},
		{1e21, "1e+21"},
	}
	for _, tc := range numberCases {
		if got := jsNumberString(tc.value); got != tc.want {
			t.Fatalf("jsNumberString(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	if got := normalizeSubTier("\ufeff 1000 \u00a0"); got != "tier1" {
		t.Fatalf("normalizeSubTier BOM = %q", got)
	}
	if got := normalizeSubTier("\u00851000"); got != "unknown" {
		t.Fatalf("normalizeSubTier NEL = %q", got)
	}
	if value, ok := toNumberJS("\ufeff42"); !ok || value != 42 {
		t.Fatalf("toNumberJS BOM = %v ok=%v", value, ok)
	}
	if value, ok := toNumberJS("\u008542"); ok || !math.IsNaN(value) {
		t.Fatalf("toNumberJS NEL = %v ok=%v, want NaN", value, ok)
	}
	parsed, ok := parseDateString("\ufeff2026-01-02T03:04:05Z\u00a0")
	if !ok || !parsed.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("parseDateString BOM = %v ok=%v", parsed, ok)
	}
}
