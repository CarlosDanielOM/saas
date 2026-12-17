package clips

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// varsOrOS returns vars or the process environment when unset.
func varsOrOS(vars platform.Vars) platform.Vars {
	if vars != nil {
		return vars
	}
	return platform.OSVars{}
}

// CloneTime returns a copy of a time pointer.
func CloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copyValue := *value
	return &copyValue
}

// TimePointer returns a pointer to value.
func TimePointer(value time.Time) *time.Time { return &value }

// NormalizeValue mirrors normalizeValue(value): trimmed strings pass through;
// every other type becomes "".
func NormalizeValue(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return wire.TrimSpace(text)
}

// JSTruthy mirrors JavaScript truthiness for decoded JSON values.
func JSTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	case float32:
		return typed != 0 && !math.IsNaN(float64(typed))
	case int:
		return typed != 0
	case int8:
		return typed != 0
	case int16:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case uint:
		return typed != 0
	case uint8:
		return typed != 0
	case uint16:
		return typed != 0
	case uint32:
		return typed != 0
	case uint64:
		return typed != 0
	case json.Number:
		return typed != "" && typed != "0"
	default:
		return true
	}
}

// JSNumber mirrors JavaScript Number(value) for scalar values.
func JSNumber(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case bool:
		if typed {
			return 1
		}
		return 0
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int8:
		return float64(typed)
	case int16:
		return float64(typed)
	case int32:
		return float64(typed)
	case int64:
		return float64(typed)
	case uint:
		return float64(typed)
	case uint8:
		return float64(typed)
	case uint16:
		return float64(typed)
	case uint32:
		return float64(typed)
	case uint64:
		return float64(typed)
	case json.Number:
		parsed, err := strconv.ParseFloat(string(typed), 64)
		if err != nil {
			return math.NaN()
		}
		return parsed
	case string:
		trimmed := wire.TrimSpace(typed)
		if trimmed == "" {
			return 0
		}
		switch strings.ToLower(trimmed) {
		case "infinity", "+infinity":
			return math.Inf(1)
		case "-infinity":
			return math.Inf(-1)
		case "nan", "+nan", "-nan":
			return math.NaN()
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			// ParseFloat accepts some Go-specific forms; reject others as NaN.
			return math.NaN()
		}
		return parsed
	default:
		return math.NaN()
	}
}

// DataValue returns a map field or nil.
func DataValue(data map[string]any, key string) any {
	if data == nil {
		return nil
	}
	return data[key]
}

// JSOrNumber mirrors Number(value || fallback).
func JSOrNumber(value any, fallback float64) float64 {
	if !JSTruthy(value) {
		return fallback
	}
	return JSNumber(value)
}

// DataOrNumber mirrors Number(data?.[key] || fallback).
func DataOrNumber(data map[string]any, key string, fallback float64) float64 {
	return JSOrNumber(DataValue(data, key), fallback)
}

// DataOrNumberZero mirrors Number(data?.[key] || 0).
func DataOrNumberZero(data map[string]any, key string) float64 {
	return DataOrNumber(data, key, 0)
}

// DataString mirrors normalizeValue(data?.[key]).
func DataString(data map[string]any, key string) string {
	return NormalizeValue(DataValue(data, key))
}

// FirstTruthyData mirrors data?.[first] || data?.[second] for two keys.
func FirstTruthyData(data map[string]any, keys ...string) any {
	for _, key := range keys {
		value := DataValue(data, key)
		if JSTruthy(value) {
			return value
		}
	}
	return nil
}

// FormatJSNumber mirrors JS String(number) for the finite timestamp/duration
// values used by this worker.
func FormatJSNumber(value float64) string {
	return wire.FormatNumber(value)
}

// ParseJSDateMillis mirrors Date.parse for the ISO strings used in queue jobs.
func ParseJSDateMillis(value string) float64 {
	text := wire.TrimSpace(value)
	if text == "" {
		return math.NaN()
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if parsed, err := time.Parse(layout, text); err == nil {
			return float64(parsed.UnixMilli())
		}
	}
	return math.NaN()
}

// MarshalJSONNoEscape marshals a value without HTML escaping and without the
// trailing newline added by json.Encoder.
func MarshalJSONNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

// NewUUID returns a random RFC 4122 version 4 UUID in lowercase form.
func NewUUID() string {
	return wire.UUIDv4()
}

func newObjectIDHex() string {
	return bson.NewObjectID().Hex()
}

// ClockNow returns the injected clock's time or wall time when unset.
func ClockNow(clock platform.Clock) time.Time {
	if clock != nil {
		return clock.Now()
	}
	return time.Now()
}

// ClockAfter waits on the injected clock or time.After when unset.
func ClockAfter(clock platform.Clock, duration time.Duration) <-chan time.Time {
	if clock != nil {
		return clock.After(duration)
	}
	return time.After(duration)
}

// ClockSleep sleeps on the injected clock or wall clock when unset.
func ClockSleep(ctx context.Context, clock platform.Clock, duration time.Duration) error {
	if clock != nil {
		return clock.Sleep(ctx, duration)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if duration <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func errorMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func formatBool(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func ensureContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func finiteInt(value float64) (int64, bool) {
	if !finite(value) {
		return 0, false
	}
	if value > float64(math.MaxInt64) || value < float64(math.MinInt64) {
		return 0, false
	}
	return int64(value), true
}

func stringMap(value any) (map[string]any, bool) {
	mapped, ok := value.(map[string]any)
	return mapped, ok
}

func arrayValue(value any) ([]any, bool) {
	array, ok := value.([]any)
	return array, ok
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	value, ok := m[key].(string)
	if !ok {
		return ""
	}
	return value
}

func mapNumber(m map[string]any, key string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	value, ok := m[key].(float64)
	if !ok {
		return 0, false
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func fmtInt64(value int64) string {
	return fmt.Sprintf("%d", value)
}
