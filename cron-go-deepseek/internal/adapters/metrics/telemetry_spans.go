package metrics

import (
	"context"
	"math"

	"dimacron/internal/platform"
)

const (
	slowSpanMillis = 1000.0
)

var (
	_ platform.SpanRecorder       = (*telemetry)(nil)
	_ platform.ContextLogRecorder = (*telemetry)(nil)
)

type telemetrySpan struct {
	TraceID  string  `json:"traceId"`
	SpanID   string  `json:"spanId"`
	ParentID *string `json:"parentId"`
	Sampled  bool    `json:"sampled"`
	Channel  string  `json:"channel"`
	At       int64   `json:"at"`
	Duration float64 `json:"duration"`
	Kind     string  `json:"kind"`
	Name     string  `json:"name"`
	Outcome  string  `json:"outcome"`
	Partial  bool    `json:"partial"`
}

// RecordSpan is the optional SpanRecorder capability of telemetry. Adapters
// keep emitting their existing Observe hook and also forward bounded span
// metadata here. The TS rules apply: only sampled spans, spans lasting at
// least one second, or error spans are kept, and the buffer is capped at 300.
func (t *telemetry) RecordSpan(ctx context.Context, event platform.SpanEvent) {
	if t == nil || !t.enabled || t.closing.Load() {
		return
	}
	if math.IsNaN(event.Duration) || math.IsInf(event.Duration, 0) || event.Duration < 0 {
		return
	}
	outcome := event.Outcome
	if outcome == "" {
		outcome = "ok"
	}
	current, parentID := resolveSpanTrace(ctx, event)
	if !(current.Sampled || event.Duration >= slowSpanMillis || outcome == "error") {
		return
	}
	at := event.At
	if at <= 0 {
		at = t.nowMillis()
	}
	channel := event.Channel
	if channel == "" {
		channel = current.Channel
	}
	if channel == "" {
		channel = platform.ChannelFromContext(ctx)
	}
	span := telemetrySpan{
		TraceID:  current.TraceID,
		SpanID:   current.SpanID,
		ParentID: optionalSpanID(parentID),
		Sampled:  current.Sampled,
		Channel:  allowedChannel(channel),
		At:       at,
		Duration: event.Duration,
		Kind:     cleanString(event.Kind, 30),
		Name:     cleanString(event.Name, 100),
		Outcome:  cleanString(outcome, 30),
		Partial:  !current.Sampled,
	}
	t.startLoop()
	t.mu.Lock()
	if len(t.spans) >= maxSpans {
		t.mu.Unlock()
		t.dropped.Add(1)
		return
	}
	t.spans = append(t.spans, span)
	t.mu.Unlock()
}

func resolveSpanTrace(ctx context.Context, event platform.SpanEvent) (platform.Trace, string) {
	current := event.Trace
	parent, hasParent := platform.TraceFromContext(ctx)
	if platform.ValidTraceID(current.TraceID) && platform.ValidSpanID(current.SpanID) {
		parentID := event.ParentID
		if !platform.ValidSpanID(parentID) {
			parentID = ""
		}
		if current.Channel == "" {
			if event.Channel != "" {
				current.Channel = event.Channel
			} else {
				current.Channel = platform.ChannelFromContext(ctx)
			}
		}
		return current, parentID
	}
	traceID := parent.TraceID
	sampled := parent.Sampled
	parentID := ""
	if hasParent && platform.ValidTraceID(parent.TraceID) {
		if platform.ValidSpanID(parent.SpanID) {
			parentID = parent.SpanID
		}
	} else {
		traceID = platform.NewTraceID()
		sampled = platform.SampleTrace()
	}
	channel := event.Channel
	if channel == "" {
		channel = platform.ChannelFromContext(ctx)
	}
	if channel == "" && hasParent {
		channel = parent.Channel
	}
	return platform.Trace{
		TraceID: traceID,
		SpanID:  platform.NewSpanID(),
		Sampled: sampled,
		Channel: platform.SanitizeChannel(channel),
	}, parentID
}

func optionalSpanID(id string) *string {
	if !platform.ValidSpanID(id) {
		return nil
	}
	value := id
	return &value
}
