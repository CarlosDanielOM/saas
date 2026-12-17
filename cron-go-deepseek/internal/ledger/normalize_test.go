package ledger

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func TestTrimAndNormalizeUTF8(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"ascii", "  ch-123  ", "ch-123"},
		{"nbsp and bom", "\u00a0\uFEFFch-ñ \u2003", "ch-ñ"},
		{"nel preserved", "\u0085ch-ñ\u0085", "\u0085ch-ñ\u0085"},
		{"multibyte inner kept", "  café 世界 😀  ", "café 世界 😀"},
		{"only whitespace", " \t\n\u00a0\uFEFF ", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TrimJS(tc.in)
			if got != tc.want {
				t.Fatalf("TrimJS(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if utf8.ValidString(tc.in) && !utf8.ValidString(got) {
				t.Fatalf("TrimJS produced invalid UTF-8: %q", got)
			}
		})
	}
	if got := NormalizeValue("  valor-ñ  "); got != "valor-ñ" {
		t.Fatalf("NormalizeValue(string) = %q", got)
	}
	for _, value := range []any{nil, 12, true, map[string]any{"x": "y"}, []any{"a"}} {
		if got := NormalizeValue(value); got != "" {
			t.Fatalf("NormalizeValue(%#v) = %q, want empty", value, got)
		}
	}
}

func TestJSStringTruthyAndReason(t *testing.T) {
	if IsTruthy(nil) || IsTruthy(false) || IsTruthy("") || IsTruthy(0) || IsTruthy(0.0) {
		t.Fatal("falsy values reported truthy")
	}
	if !IsTruthy(true) || !IsTruthy("x") || !IsTruthy(-1) || !IsTruthy(map[string]any{}) || !IsTruthy([]any{}) {
		t.Fatal("truthy values reported falsy")
	}
	checks := []struct {
		value any
		want  string
	}{
		{"hola ñandú", "hola ñandú"},
		{true, "true"},
		{false, "false"},
		{123, "123"},
		{float64(1.5), "1.5"},
		{float64(1e-6), "0.000001"},
		{float64(1e-7), "1e-7"},
		{float64(1e20), "100000000000000000000"},
		{float64(1e21), "1e+21"},
		{nil, ""},
		{map[string]any{"a": 1}, "[object Object]"},
		{[]any{"a", nil, "b"}, "a,,b"},
	}
	for _, tc := range checks {
		if got := JSString(tc.value); got != tc.want {
			t.Fatalf("JSString(%#v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	if got := CoerceReason(nil); got != "queued_request" {
		t.Fatalf("CoerceReason(nil) = %q", got)
	}
	if got := CoerceReason(bson.M{"reason": ""}); got != "queued_request" {
		t.Fatalf("CoerceReason(empty) = %q", got)
	}
	if got := CoerceReason(bson.M{"reason": "  spaced ñ  "}); got != "  spaced ñ  " {
		t.Fatalf("CoerceReason(raw string) = %q", got)
	}
	if got := CoerceReason(bson.M{"reason": float64(42)}); got != "42" {
		t.Fatalf("CoerceReason(number) = %q", got)
	}
}

func TestToDate(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	explicit := time.Date(2026, 1, 2, 3, 4, 5, 6000000, time.FixedZone("x", 3600))
	if got := ToDate(explicit, now); !got.Equal(explicit) {
		t.Fatalf("ToDate(time) = %s, want %s", got, explicit)
	}
	parsed, err := time.Parse(time.RFC3339Nano, "2026-01-02T03:04:05.123456Z")
	if err != nil {
		t.Fatal(err)
	}
	if got := ToDate("2026-01-02T03:04:05.123456Z", now); !got.Equal(parsed) {
		t.Fatalf("ToDate(iso) = %s, want %s", got, parsed)
	}
	if got := ToDate("2026-01-02", now); !got.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("ToDate(date) = %s", got)
	}
	for _, invalid := range []any{nil, "", "  ", "not-a-date", float64(123), true} {
		if got := ToDate(invalid, now); !got.Equal(now) {
			t.Fatalf("ToDate(%#v) = %s, want now %s", invalid, got, now)
		}
	}
}

func TestFormatISOAndSafeMessage(t *testing.T) {
	when := time.Date(2026, 12, 17, 1, 2, 3, 456789000, time.UTC)
	if got := FormatISO(when); got != "2026-12-17T01:02:03.456Z" {
		t.Fatalf("FormatISO = %q", got)
	}
	if got := SafeMessage("", "fallback"); got != "fallback" {
		t.Fatalf("SafeMessage fallback = %q", got)
	}
	long := strings.Repeat("ñ", 700)
	got := SafeMessage(long, "x")
	if len(got) > 1024 || !utf8.ValidString(got) || !strings.HasPrefix(long, got) {
		t.Fatalf("SafeMessage length=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if doc.LimitBytes(got, 1024) != got {
		t.Fatal("SafeMessage exceeded byte limit")
	}
}

func TestChunkValues(t *testing.T) {
	ops := make([]UpdateOp, 5)
	chunks := chunkValues(ops, 2)
	if len(chunks) != 3 || len(chunks[0]) != 2 || len(chunks[1]) != 2 || len(chunks[2]) != 1 {
		t.Fatalf("chunks = %d %v", len(chunks), chunks)
	}
	if got := chunkValues(nil, 2); got != nil {
		t.Fatalf("chunkValues(nil) = %v", got)
	}
	if got := chunkValues(ops[:2], 0); len(got) != 2 || len(got[0]) != 1 {
		t.Fatalf("chunkValues(size 0) = %v", got)
	}
}

func TestErrorAndResultShapes(t *testing.T) {
	stats := SyncStats{TotalFromApi: 5, Requests: 3, Pages: 2, ActiveUpserts: 7, EndedCount: 1}
	result := resultFromStats(false, msgSyncCompleted, "ch", stats)
	fields := result.Fields()
	wantKeys := map[string]any{
		"error": false, "message": msgSyncCompleted, "channelID": "ch",
		"totalFromApi": int64(5), "requests": int64(3), "pages": int64(2),
		"activeUpserts": int64(7), "endedCount": int64(1),
	}
	if !reflect.DeepEqual(fields, wantKeys) {
		t.Fatalf("Fields() = %#v, want %#v", fields, wantKeys)
	}
	if !strings.Contains(msgStreamerNotFound, "%s") || !strings.Contains(msgStreamerNotFound, "⚠️") {
		t.Fatalf("streamer not found template = %q", msgStreamerNotFound)
	}
}
