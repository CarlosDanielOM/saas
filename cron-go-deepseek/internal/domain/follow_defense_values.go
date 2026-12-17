package domain

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// followDefenseStringOrEmpty mirrors String(value || ”): falsy values become
// the empty string and strings are preserved as native UTF-8 bytes.
func followDefenseStringOrEmpty(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		if !typed {
			return ""
		}
		return "true"
	case int:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int8:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int16:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int32:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(typed, 10)
	case uint:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint8:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint16:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint32:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint64:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(typed, 10)
	case float32:
		number := float64(typed)
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return followDefenseFormatNumber(number)
	case float64:
		if typed == 0 || math.IsNaN(typed) {
			return ""
		}
		return followDefenseFormatNumber(typed)
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			return typed.String()
		}
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return followDefenseFormatNumber(number)
	case bson.Decimal128:
		number, err := strconv.ParseFloat(typed.String(), 64)
		if err != nil {
			return typed.String()
		}
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return followDefenseFormatNumber(number)
	default:
		return fmt.Sprint(value)
	}
}

// followDefenseViewerCount mirrors Number(raw.viewers || 0) onto the integer
// raidViewers field. Nonfinite values map to zero because the shared marker
// type is int64.
func followDefenseViewerCount(value any) int64 {
	if !followDefenseTruthy(value) {
		return 0
	}
	number := followDefenseNumber(value)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0
	}
	return int64(number)
}

func followDefenseTruthy(value any) bool {
	if number, ok := value.(json.Number); ok {
		parsed, err := number.Float64()
		return err == nil && parsed != 0 && !math.IsNaN(parsed)
	}
	return isTruthy(value)
}

// followDefenseNumber mirrors Number(value) for EventSub scalar payloads.
func followDefenseNumber(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		trimmed := trimSpaceString(typed)
		if trimmed == "" {
			return 0
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(lower, "0x"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 16, 64); err == nil {
				return float64(parsed)
			}
			return math.NaN()
		case strings.HasPrefix(lower, "0b"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 2, 64); err == nil {
				return float64(parsed)
			}
			return math.NaN()
		case strings.HasPrefix(lower, "0o"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 8, 64); err == nil {
				return float64(parsed)
			}
			return math.NaN()
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.NaN()
		}
		return parsed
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
		parsed, err := typed.Float64()
		if err != nil {
			return math.NaN()
		}
		return parsed
	case bson.Decimal128:
		parsed, err := strconv.ParseFloat(typed.String(), 64)
		if err != nil {
			return math.NaN()
		}
		return parsed
	default:
		return math.NaN()
	}
}

// followDefenseFormatNumber follows ECMAScript Number::toString's decimal
// threshold (decimal notation for 1e-6 <= |x| < 1e21, otherwise exponent).
func followDefenseFormatNumber(value float64) string {
	if math.IsNaN(value) {
		return "NaN"
	}
	if math.IsInf(value, 1) {
		return "Infinity"
	}
	if math.IsInf(value, -1) {
		return "-Infinity"
	}
	if value == 0 {
		return "0"
	}
	absolute := math.Abs(value)
	if absolute >= 1e-6 && absolute < 1e21 {
		return strconv.FormatFloat(value, 'f', -1, 64)
	}
	encoded := strconv.FormatFloat(value, 'e', -1, 64)
	index := strings.IndexByte(encoded, 'e')
	if index < 0 {
		return encoded
	}
	mantissa, exponent := encoded[:index], encoded[index+1:]
	sign := ""
	if strings.HasPrefix(exponent, "+") || strings.HasPrefix(exponent, "-") {
		sign, exponent = exponent[:1], exponent[1:]
	}
	exponent = strings.TrimLeft(exponent, "0")
	if exponent == "" {
		exponent = "0"
	}
	return mantissa + "e" + sign + exponent
}
