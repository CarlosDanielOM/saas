package gifts

import (
	"strconv"
	"time"

	"dimacron/internal/wire"
)

// Shared value, metadata and error helpers used across the gift client,
// validation and processing stages. They keep JavaScript truthiness and
// exact wire-field presence checks without coercing ObjectIDs or numbers.

func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0 && v == v
	case float32:
		return v != 0 && v == v
	case int:
		return v != 0
	case int8:
		return v != 0
	case int16:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case uint:
		return v != 0
	case uint8:
		return v != 0
	case uint16:
		return v != 0
	case uint32:
		return v != 0
	case uint64:
		return v != 0
	default:
		return true
	}
}

func truthyStringPtr(value *string) bool {
	return value != nil && *value != ""
}

func pointerStringEqual(value *string, expected string) bool {
	return value != nil && *value == expected
}

func numberPtrEqual(value *float64, expected float64) bool {
	return value != nil && *value == expected
}

func numberPtrNotEqual(value *float64, expected float64) bool {
	if value == nil {
		return true
	}
	return *value != expected
}

func numberPtrLteZero(value *float64) bool {
	if value == nil {
		return false
	}
	return *value <= 0
}

func metadataString(metadata map[string]any, key string) (string, bool) {
	if metadata == nil {
		return "", false
	}
	value, ok := metadata[key]
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func ptrString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func itoa(value int) string {
	return strconv.Itoa(value)
}

func formatISO(value *time.Time) *string {
	if value == nil {
		return nil
	}
	text := wire.FormatISO(*value)
	return &text
}

func toInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case float64:
		return int64(v), true
	default:
		return 0, false
	}
}

func toTime(value any) (time.Time, bool) {
	switch v := value.(type) {
	case time.Time:
		return v, true
	case *time.Time:
		if v == nil {
			return time.Time{}, false
		}
		return *v, true
	default:
		return time.Time{}, false
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	if text := err.Error(); text != "" {
		return text
	}
	return "Gift delivery failed"
}
