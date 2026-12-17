package platform

import "context"

// Trace is the observability trace context carried by a Go context. TraceID is
// 32 lowercase hex chars and SpanID is 16 lowercase hex chars.
type Trace struct {
	TraceID string
	SpanID  string
	Sampled bool
	Channel string
}

type traceContextKey struct{}
type channelContextKey struct{}
type telemetryOriginKey struct{}

// WithTrace attaches a trace context to ctx. Channel is sanitized to the TS
// channelId allowlist so telemetry never carries arbitrary user text.
func WithTrace(ctx context.Context, trace Trace) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	trace.Channel = SanitizeChannel(trace.Channel)
	return context.WithValue(ctx, traceContextKey{}, trace)
}

// TraceFromContext returns the trace context stored on ctx, if any.
func TraceFromContext(ctx context.Context) (Trace, bool) {
	if ctx == nil {
		return Trace{}, false
	}
	trace, ok := ctx.Value(traceContextKey{}).(Trace)
	return trace, ok
}

// WithChannel binds the safe channel label used by telemetry. When a trace
// context exists its channel is updated; otherwise the label is kept for the
// next span started from ctx.
func WithChannel(ctx context.Context, channel string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	channel = SanitizeChannel(channel)
	if trace, ok := TraceFromContext(ctx); ok {
		trace.Channel = channel
		return context.WithValue(ctx, traceContextKey{}, trace)
	}
	return context.WithValue(ctx, channelContextKey{}, channel)
}

// ChannelFromContext returns the sanitized channel label bound to ctx.
func ChannelFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if trace, ok := TraceFromContext(ctx); ok {
		return trace.Channel
	}
	channel, _ := ctx.Value(channelContextKey{}).(string)
	return channel
}

// SanitizeChannel mirrors telemetry channelId: 1-80 ASCII letters, digits,
// underscore or hyphen; anything else is dropped to an empty label.
func SanitizeChannel(value string) string {
	if len(value) == 0 || len(value) > 80 {
		return ""
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return ""
	}
	return value
}

// ValidHexID reports whether value has length lowercase hex characters.
func ValidHexID(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			continue
		}
		return false
	}
	return true
}

// ValidTraceID reports whether value is a 32-char lowercase hex trace ID.
func ValidTraceID(value string) bool { return ValidHexID(value, 32) }

// ValidSpanID reports whether value is a 16-char lowercase hex span ID.
func ValidSpanID(value string) bool { return ValidHexID(value, 16) }

// WithTelemetryOrigin marks a context as originating from the telemetry
// flush itself. Cache adapters use this to skip instrumentation for the
// flush's own Redis commands without suppressing unrelated work.
func WithTelemetryOrigin(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, telemetryOriginKey{}, true)
}

// IsTelemetryOrigin reports whether ctx belongs to a telemetry flush.
func IsTelemetryOrigin(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	origin, _ := ctx.Value(telemetryOriginKey{}).(bool)
	return origin
}
