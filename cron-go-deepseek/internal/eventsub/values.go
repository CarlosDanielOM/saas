package eventsub

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

// encodeJSONNoEscape matches JSON.stringify output for ordinary values: no
// HTML escaping, no trailing newline, native UTF-8 preserved byte for byte.
func encodeJSONNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

func decodeJSONObject(body []byte) (map[string]any, error) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if payload == nil {
		return map[string]any{}, nil
	}
	return payload, nil
}

// jsTruthy mirrors JavaScript truthiness for values decoded from JSON/BSON.
func jsTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case []byte:
		return true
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
	case bson.A:
		return true
	default:
		return true
	}
}

// jsStringValue mirrors String(value || ”) for provider error/message fields.
func jsStringValue(value any) string {
	if !jsTruthy(value) {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case float64:
		return wire.FormatNumber(typed)
	case float32:
		return wire.FormatNumber(float64(typed))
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
	case bson.ObjectID:
		return typed.Hex()
	default:
		encoded, err := encodeJSONNoEscape(value)
		if err == nil {
			return string(encoded)
		}
		return ""
	}
}

// numberValue reports whether value is a JavaScript number (finite checked
// separately where the baseline calls Number.isFinite).
func numberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	default:
		return 0, false
	}
}

func isFiniteNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// jsTrim mirrors String.prototype.trim whitespace through the shared wire
// helper.
func jsTrim(value string) string {
	return wire.TrimSpace(value)
}

func isArrayValue(value any) bool {
	if value == nil {
		return false
	}
	if _, ok := value.(bson.D); ok {
		return false
	}
	rv := reflect.ValueOf(value)
	for depth := 0; depth < 8 && rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface); depth++ {
		if rv.IsNil() {
			return false
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
		return false
	}
	if rv.Type().Elem().Kind() == reflect.Uint8 {
		return false
	}
	return true
}

func arrayLength(value any) (int, bool) {
	if !isArrayValue(value) {
		return 0, false
	}
	rv := reflect.ValueOf(value)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return 0, false
		}
		rv = rv.Elem()
	}
	return rv.Len(), true
}

// arrayValues converts a JSON/BSON array value into []any.
func arrayValues(value any) []any {
	if !isArrayValue(value) {
		return nil
	}
	if typed, ok := value.([]any); ok {
		return typed
	}
	if typed, ok := value.(bson.A); ok {
		return []any(typed)
	}
	rv := reflect.ValueOf(value)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

// parseDateValue mirrors new Date(value) for the forms stored in EventSub
// documents: BSON dates, time.Time and ISO-8601 strings. ok is false when the
// value would be an invalid Date.
func parseDateValue(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		if typed.IsZero() {
			return time.Time{}, false
		}
		return typed, true
	case *time.Time:
		if typed == nil || typed.IsZero() {
			return time.Time{}, false
		}
		return *typed, true
	case bson.DateTime:
		parsed := typed.Time()
		if parsed.IsZero() {
			return time.Time{}, false
		}
		return parsed, true
	case string:
		raw := wire.TrimSpace(typed)
		if raw == "" {
			return time.Time{}, false
		}
		layouts := []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05.000Z",
			"2006-01-02T15:04:05Z",
			"2006-01-02T15:04:05",
			"2006-01-02",
		}
		for _, layout := range layouts {
			if parsed, err := time.Parse(layout, raw); err == nil {
				return parsed, true
			}
		}
		return time.Time{}, false
	default:
		return time.Time{}, false
	}
}

// deepSortValue recursively sorts object keys like serializeCondition's
// sortValueDeep. Go maps are encoded with sorted keys by encoding/json; bson.M
// is a map already. bson.D preserves explicit order and is converted to sorted
// map entries.
func deepSortValue(value any) any {
	switch typed := value.(type) {
	case bson.M:
		return deepSortMap(typed)
	case map[string]any:
		return deepSortMap(typed)
	case bson.D:
		m := make(map[string]any, len(typed))
		for _, item := range typed {
			m[item.Key] = item.Value
		}
		return deepSortMap(m)
	case bson.A:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = deepSortValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = deepSortValue(item)
		}
		return out
	default:
		return value
	}
}

func deepSortMap(input map[string]any) map[string]any {
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = deepSortValue(value)
	}
	return out
}
