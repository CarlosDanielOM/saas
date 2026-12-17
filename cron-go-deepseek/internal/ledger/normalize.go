package ledger

import (
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

// TrimJS applies JavaScript String.prototype.trim over native UTF-8 runes.
func TrimJS(value string) string {
	return wire.TrimSpace(value)
}

// NormalizeValue mirrors normalizeValue(value): only string values trim.
func NormalizeValue(value any) string {
	return TrimJS(doc.String(value))
}

// NormalizeString trims a Go string with the same rules as normalizeValue.
func NormalizeString(value string) string {
	return TrimJS(value)
}

func jsTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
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
	case float32:
		return typed != 0 && !math.IsNaN(float64(typed))
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	default:
		return true
	}
}

// IsTruthy reports JavaScript truthiness for decoded JSON/BSON values.
func IsTruthy(value any) bool {
	return jsTruthy(value)
}

// JSString implements String(value) for JSON-like values.
func JSString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case int:
		return strconv.FormatInt(int64(typed), 10)
	case int8:
		return strconv.FormatInt(int64(typed), 10)
	case int16:
		return strconv.FormatInt(int64(typed), 10)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	case uint:
		return strconv.FormatUint(uint64(typed), 10)
	case uint8:
		return strconv.FormatUint(uint64(typed), 10)
	case uint16:
		return strconv.FormatUint(uint64(typed), 10)
	case uint32:
		return strconv.FormatUint(uint64(typed), 10)
	case uint64:
		return strconv.FormatUint(typed, 10)
	case float32:
		return wire.FormatNumber(float64(typed))
	case float64:
		return wire.FormatNumber(typed)
	case []any:
		parts := make([]string, len(typed))
		for i, item := range typed {
			if item == nil {
				continue
			}
			parts[i] = JSString(item)
		}
		return strings.Join(parts, ",")
	case []string:
		return strings.Join(typed, ",")
	case map[string]any:
		return "[object Object]"
	default:
		return "[object Object]"
	}
}

// CoerceReason mirrors String(data?.reason || 'queued_request').
func CoerceReason(data map[string]any) string {
	raw := doc.Get(data, "reason")
	if !jsTruthy(raw) {
		return "queued_request"
	}
	return JSString(raw)
}

// ToDate mirrors toDate(value): valid Date values and non-empty parseable date
// strings are kept, anything else falls back to the current clock time.
func ToDate(value any, now time.Time) time.Time {
	if typed := doc.Time(value); !typed.IsZero() {
		return typed
	}
	if text, ok := value.(string); ok && TrimJS(text) != "" {
		trimmed := TrimJS(text)
		if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
			return parsed
		}
		if parsed, err := time.Parse("2006-01-02", trimmed); err == nil {
			return parsed.UTC()
		}
	}
	return now
}

// FormatISO returns an ISO-8601 UTC millisecond timestamp like toISOString().
func FormatISO(value time.Time) string {
	return wire.FormatISO(value)
}

// SafeMessage bounds provider text so errors never put an unbounded body in
// logs or result messages.
func SafeMessage(value, fallback string) string {
	if value == "" {
		value = fallback
	}
	return doc.LimitBytes(value, 1024)
}

func chunkValues(values []UpdateOp, size int64) [][]UpdateOp {
	if len(values) == 0 {
		return nil
	}
	if size < 1 {
		size = 1
	}
	chunks := make([][]UpdateOp, 0, (int64(len(values))+size-1)/size)
	for start := int64(0); start < int64(len(values)); start += size {
		end := start + size
		if end > int64(len(values)) {
			end = int64(len(values))
		}
		chunks = append(chunks, values[start:end])
	}
	return chunks
}
