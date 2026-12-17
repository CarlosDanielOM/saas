package metrics

import (
	"context"
	"math"

	"dimacron/internal/platform"
)

type telemetryLog struct {
	At      int64          `json:"at"`
	Level   string         `json:"level"`
	Name    string         `json:"name"`
	Channel string         `json:"channel"`
	TraceID *string        `json:"traceId"`
	Fields  map[string]any `json:"fields"`
}

var logFieldAllowlist = [...]string{
	"function", "step", "status", "code", "errorCode", "operation", "provider", "attempt", "durationMs",
}

// recordLogFields mirrors telemetry.ts recordLog: only the fixed metadata
// allowlist leaves the process, never free-text messages or raw errors.
func recordLogFields(data map[string]any) map[string]any {
	fields := make(map[string]any)
	if data == nil {
		return fields
	}
	for _, key := range logFieldAllowlist {
		value, ok := data[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case string:
			fields[key] = cleanString(typed, 80)
		case bool:
			fields[key] = typed
		case float64:
			if finiteNumber(typed) {
				fields[key] = typed
			}
		case float32:
			if f := float64(typed); finiteNumber(f) {
				fields[key] = f
			}
		case int:
			fields[key] = int64(typed)
		case int8:
			fields[key] = int64(typed)
		case int16:
			fields[key] = int64(typed)
		case int32:
			fields[key] = int64(typed)
		case int64:
			fields[key] = typed
		case uint:
			fields[key] = typed
		case uint8:
			fields[key] = uint64(typed)
		case uint16:
			fields[key] = uint64(typed)
		case uint32:
			fields[key] = uint64(typed)
		case uint64:
			fields[key] = typed
		}
	}
	return fields
}

func recordLogName(data map[string]any) string {
	if data != nil {
		if name, ok := data["function"].(string); ok && name != "" {
			return cleanString(name, 100)
		}
		if name, ok := data["operation"].(string); ok && name != "" {
			return cleanString(name, 100)
		}
	}
	return "application"
}

func finiteNumber(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// logTraceID returns a copy of ctx's valid traceId, or nil when ctx carries no
// trace. Arbitrary context text is never exported as a traceId.
func logTraceID(ctx context.Context) *string {
	trace, ok := platform.TraceFromContext(ctx)
	if !ok || !platform.ValidTraceID(trace.TraceID) {
		return nil
	}
	value := trace.TraceID
	return &value
}
