package doc

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// JSNumber mirrors ECMAScript Number(value) for the decoded JSON/BSON scalar
// shapes used by the follow-defense and raid workers. The boolean reports
// whether the value was convertible; non-convertible values yield NaN with
// false, while numeric NaN strings still report true. Date values are handled
// by the raid caller because only that payload path converts Date instances.
func JSNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case nil:
		return 0, true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := wire.TrimSpace(v)
		if trimmed == "" {
			return 0, true
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(lower, "0x"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 16, 64); err == nil {
				return float64(parsed), true
			}
			return math.NaN(), false
		case strings.HasPrefix(lower, "0b"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 2, 64); err == nil {
				return float64(parsed), true
			}
			return math.NaN(), false
		case strings.HasPrefix(lower, "0o"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 8, 64); err == nil {
				return float64(parsed), true
			}
			return math.NaN(), false
		case lower == "infinity" || lower == "+infinity":
			return math.Inf(1), true
		case lower == "-infinity":
			return math.Inf(-1), true
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	case bson.Decimal128:
		parsed, err := strconv.ParseFloat(v.String(), 64)
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	default:
		return math.NaN(), false
	}
}

// JSString mirrors ECMAScript String(value) for decoded JSON/BSON scalar
// values, formatting floats with the shared JavaScript Number::toString helper
// and leaving other values to Go's default formatting.
func JSString(value any) string {
	switch x := value.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int:
		return strconv.FormatInt(int64(x), 10)
	case int8:
		return strconv.FormatInt(int64(x), 10)
	case int16:
		return strconv.FormatInt(int64(x), 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint8:
		return strconv.FormatUint(uint64(x), 10)
	case uint16:
		return strconv.FormatUint(uint64(x), 10)
	case uint32:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float32:
		return wire.FormatNumber(float64(x))
	case float64:
		return wire.FormatNumber(x)
	default:
		return fmt.Sprintf("%v", x)
	}
}

// JSStringOrEmpty mirrors String(value || ”): JavaScript falsy values flatten
// to an empty string, while truthy values use String() formatting.
func JSStringOrEmpty(value any) string {
	switch x := value.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if !x {
			return ""
		}
		return "true"
	case int:
		if x == 0 {
			return ""
		}
		return strconv.FormatInt(int64(x), 10)
	case int8:
		if x == 0 {
			return ""
		}
		return strconv.FormatInt(int64(x), 10)
	case int16:
		if x == 0 {
			return ""
		}
		return strconv.FormatInt(int64(x), 10)
	case int32:
		if x == 0 {
			return ""
		}
		return strconv.FormatInt(int64(x), 10)
	case int64:
		if x == 0 {
			return ""
		}
		return strconv.FormatInt(x, 10)
	case uint:
		if x == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(x), 10)
	case uint8:
		if x == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(x), 10)
	case uint16:
		if x == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(x), 10)
	case uint32:
		if x == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		if x == 0 {
			return ""
		}
		return strconv.FormatUint(x, 10)
	case float32:
		number := float64(x)
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return wire.FormatNumber(number)
	case float64:
		if x == 0 || math.IsNaN(x) {
			return ""
		}
		return wire.FormatNumber(x)
	case json.Number:
		number, err := x.Float64()
		if err != nil {
			return x.String()
		}
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return wire.FormatNumber(number)
	case bson.Decimal128:
		number, err := strconv.ParseFloat(x.String(), 64)
		if err != nil {
			return x.String()
		}
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return wire.FormatNumber(number)
	default:
		return fmt.Sprint(x)
	}
}

// JSTemplateString mirrors String(value) inside a JavaScript template literal
// for an existing key: null renders as "null" and other values use JSString.
func JSTemplateString(value any) string {
	if value == nil {
		return "null"
	}
	return JSString(value)
}

// ParseJSONAny decodes a stored JSON string into decoded JSON values. Empty or
// invalid input reports false.
func ParseJSONAny(raw string) (any, bool) {
	if raw == "" {
		return nil, false
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, false
	}
	return value, true
}

// ParseStoredJSON decodes a stored JSON document when it is present and
// truthy, returning nil for missing, falsy, invalid or shape-mismatched data.
func ParseStoredJSON[T any](raw string) *T {
	if raw == "" {
		return nil
	}
	value, ok := ParseJSONAny(raw)
	if !ok || !platform.JSTruthy(value) {
		return nil
	}
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return &out
}
