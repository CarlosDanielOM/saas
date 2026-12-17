package platform

import (
	"context"
	"strings"
	"testing"
)

func TestTraceContextRoundTripAndChannelBinding(t *testing.T) {
	trace := Trace{
		TraceID: strings.Repeat("a", 32),
		SpanID:  strings.Repeat("b", 16),
		Sampled: true,
		Channel: "Streamer_1",
	}
	ctx := WithTrace(context.Background(), trace)
	got, ok := TraceFromContext(ctx)
	if !ok || got != trace {
		t.Fatalf("TraceFromContext = (%+v, %v), want %+v", got, ok, trace)
	}
	if channel := ChannelFromContext(ctx); channel != "Streamer_1" {
		t.Fatalf("ChannelFromContext = %q, want Streamer_1", channel)
	}

	// WithChannel without a trace keeps the label for later span creation.
	channelOnly := WithChannel(context.Background(), "canal_2")
	if channel := ChannelFromContext(channelOnly); channel != "canal_2" {
		t.Fatalf("channel-only context = %q, want canal_2", channel)
	}
	if _, ok := TraceFromContext(channelOnly); ok {
		t.Fatal("channel-only context reported a trace")
	}

	// WithChannel updates an existing trace's channel without losing identity.
	updated := WithChannel(ctx, "canal_3")
	updatedTrace, ok := TraceFromContext(updated)
	if !ok || updatedTrace.TraceID != trace.TraceID || updatedTrace.SpanID != trace.SpanID ||
		!updatedTrace.Sampled || updatedTrace.Channel != "canal_3" {
		t.Fatalf("updated trace = (%+v, %v)", updatedTrace, ok)
	}
	if original, _ := TraceFromContext(ctx); original.Channel != "Streamer_1" {
		t.Fatalf("WithChannel mutated parent context: %+v", original)
	}

	// Invalid channels are sanitized to an empty label on write and read.
	for _, channel := range []string{"canal_ñ", "with space", strings.Repeat("a", 81), "bad:channel"} {
		sanitized := WithChannel(context.Background(), channel)
		if got := ChannelFromContext(sanitized); got != "" {
			t.Fatalf("ChannelFromContext(%q) = %q, want empty", channel, got)
		}
		sanitizedTrace := WithTrace(context.Background(), Trace{Channel: channel})
		if got, _ := TraceFromContext(sanitizedTrace); got.Channel != "" {
			t.Fatalf("WithTrace channel %q = %q, want empty", channel, got.Channel)
		}
	}

	// Nil contexts are handled like empty contexts.
	if trace, ok := TraceFromContext(nil); ok || trace != (Trace{}) {
		t.Fatalf("nil TraceFromContext = %+v, %v", trace, ok)
	}
	if got := ChannelFromContext(nil); got != "" {
		t.Fatalf("nil ChannelFromContext = %q", got)
	}
	if got, ok := TraceFromContext(WithTrace(nil, trace)); !ok || got != trace {
		t.Fatalf("WithTrace(nil) = %+v, %v", got, ok)
	}
	if got := ChannelFromContext(WithChannel(nil, "canal_4")); got != "canal_4" {
		t.Fatalf("WithChannel(nil) = %q", got)
	}
}

func TestSanitizeChannelAllowsOnlyBoundedASCII(t *testing.T) {
	valid := []string{
		"a",
		"Streamer_1-a",
		strings.Repeat("a", 80),
	}
	for _, value := range valid {
		if got := SanitizeChannel(value); got != value {
			t.Fatalf("SanitizeChannel(%q) = %q", value, got)
		}
	}
	invalid := []string{
		"",
		"with space",
		"bad:channel",
		"canal_ñ",
		"😀",
		strings.Repeat("a", 81),
	}
	for _, value := range invalid {
		if got := SanitizeChannel(value); got != "" {
			t.Fatalf("SanitizeChannel(%q) = %q, want empty", value, got)
		}
	}
}

func TestTraceAndSpanIDValidationAndRandomIDs(t *testing.T) {
	if !ValidTraceID(strings.Repeat("0123456789abcdef", 2)) {
		t.Fatal("valid trace ID rejected")
	}
	for _, value := range []string{
		"",
		strings.Repeat("a", 31),
		strings.Repeat("a", 33),
		strings.Repeat("A", 32),
		strings.Repeat("g", 32),
	} {
		if ValidTraceID(value) {
			t.Fatalf("ValidTraceID accepted %q", value)
		}
	}
	if !ValidSpanID(strings.Repeat("0123456789abcdef", 1)) {
		t.Fatal("valid span ID rejected")
	}
	for _, value := range []string{
		"",
		strings.Repeat("a", 15),
		strings.Repeat("a", 17),
		strings.Repeat("A", 16),
		strings.Repeat("g", 16),
	} {
		if ValidSpanID(value) {
			t.Fatalf("ValidSpanID accepted %q", value)
		}
	}
	if ValidHexID("abc", 3) != true || ValidHexID("abc", 2) != false {
		t.Fatal("ValidHexID length check wrong")
	}
	if ValidHexID("abz", 3) || ValidHexID("ABC", 3) {
		t.Fatal("ValidHexID alphabet check wrong")
	}

	seenTraces := make(map[string]bool)
	seenSpans := make(map[string]bool)
	for i := 0; i < 64; i++ {
		traceID := NewTraceID()
		spanID := NewSpanID()
		if !ValidTraceID(traceID) {
			t.Fatalf("NewTraceID = %q, invalid", traceID)
		}
		if !ValidSpanID(spanID) {
			t.Fatalf("NewSpanID = %q, invalid", spanID)
		}
		if seenTraces[traceID] || seenSpans[spanID] {
			t.Fatalf("duplicate random ID trace=%q span=%q", traceID, spanID)
		}
		seenTraces[traceID] = true
		seenSpans[spanID] = true
	}
	_ = SampleTrace()
}

func TestTelemetryOriginIsScopedToDerivedContext(t *testing.T) {
	base := WithTrace(context.Background(), Trace{
		TraceID: strings.Repeat("a", 32),
		SpanID:  strings.Repeat("b", 16),
		Sampled: true,
	})
	origin := WithTelemetryOrigin(base)
	if !IsTelemetryOrigin(origin) {
		t.Fatal("telemetry origin not set")
	}
	if IsTelemetryOrigin(base) {
		t.Fatal("telemetry origin leaked into parent context")
	}
	if IsTelemetryOrigin(context.Background()) {
		t.Fatal("telemetry origin leaked into plain context")
	}
	child, cancel := context.WithCancel(origin)
	if !IsTelemetryOrigin(child) {
		t.Fatal("telemetry origin lost in derived child context")
	}
	cancel()
	if IsTelemetryOrigin(nil) {
		t.Fatal("nil context reported telemetry origin")
	}
	if trace, ok := TraceFromContext(origin); !ok || trace.TraceID != strings.Repeat("a", 32) {
		t.Fatalf("telemetry origin dropped trace: %+v, %v", trace, ok)
	}
	if got := WithTelemetryOrigin(nil); !IsTelemetryOrigin(got) {
		t.Fatal("WithTelemetryOrigin(nil) lost telemetry origin")
	}
}
