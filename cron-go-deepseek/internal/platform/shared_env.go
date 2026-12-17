package platform

import (
	"encoding/json"
	"math"
	"strings"
)

// VarOr returns vars.Get(key) when non-empty, otherwise fallback. A nil Vars
// yields fallback.
func VarOr(vars Vars, key, fallback string) string {
	if vars == nil {
		return fallback
	}
	if value := vars.Get(key); value != "" {
		return value
	}
	return fallback
}

// EnvOr returns key from env's Vars when non-empty, otherwise fallback.
func EnvOr(env *Env, key, fallback string) string {
	return VarOr(VarsOf(env), key, fallback)
}

// JSTruthy mirrors JavaScript truthiness for decoded JSON and BSON scalars.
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
	default:
		return true
	}
}

// NumberValue extracts a numeric scalar (including json.Number) without a
// finiteness check.
func NumberValue(value any) (float64, bool) {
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
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

// FiniteNumber extracts a numeric scalar and rejects NaN and infinities.
func FiniteNumber(value any) (float64, bool) {
	number, ok := NumberValue(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

// RoundJS reproduces JavaScript Math.round (ties toward +Infinity).
func RoundJS(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value + 0.5)
}

// FirstNonNil returns the first non-nil value, or nil when all are nil.
func FirstNonNil(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// FloorDiv returns math.Floor(value / divisor) for int64 operands.
func FloorDiv(value, divisor int64) int64 {
	quotient := value / divisor
	if value%divisor != 0 && (value < 0) != (divisor < 0) {
		quotient--
	}
	return quotient
}

// Pointer returns a pointer to a copy of value.
func Pointer[T any](value T) *T {
	return &value
}

// CopyPointer returns a deep copy of value, or nil when value is nil.
func CopyPointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// EscapeHTML escapes the five HTML-sensitive ASCII characters while leaving
// native UTF-8 bytes untouched, matching the shared email template output.
func EscapeHTML(value string) string {
	if !strings.ContainsAny(value, `&<>"'`) {
		return value
	}
	var out strings.Builder
	out.Grow(len(value) + 16)
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '&':
			out.WriteString("&amp;")
		case '<':
			out.WriteString("&lt;")
		case '>':
			out.WriteString("&gt;")
		case '"':
			out.WriteString("&quot;")
		case '\'':
			out.WriteString("&#x27;")
		default:
			out.WriteByte(value[i])
		}
	}
	return out.String()
}
