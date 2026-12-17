package platform

import "context"

// SpanEvent is one span handed by an adapter to an optional SpanRecorder.
// Trace and ParentID may be supplied when the adapter already owns the trace
// identity (the HTTP client does); otherwise the recorder derives the trace
// from ctx using the parent span stored there. Only bounded metadata belongs
// in the event: never payloads, query strings, headers or credentials.
type SpanEvent struct {
	Trace    Trace
	ParentID string
	At       int64   // Unix milliseconds when the span started
	Duration float64 // milliseconds
	Kind     string
	Name     string
	Outcome  string
	Channel  string
}

// SpanRecorder is an optional Metrics capability. Adapters keep calling the
// existing Observe hook and additionally record a span when the metrics sink
// implements this interface.
type SpanRecorder interface {
	RecordSpan(ctx context.Context, event SpanEvent)
}

// ContextLogRecorder is an optional telemetry logging capability. The logger
// adapter keeps RecordLog for sinks without context support and prefers this
// method so exported telemetry logs carry the active traceId when ctx has one.
type ContextLogRecorder interface {
	RecordLogContext(ctx context.Context, level string, data map[string]any, channel string)
}
