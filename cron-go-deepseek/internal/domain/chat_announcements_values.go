package domain

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/wire"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// chatTrim mirrors String.prototype.trim: Go's Unicode whitespace plus the BOM.
func chatTrim(value string) string {
	return trimSpaceString(value)
}

// chatLimitRunes returns a byte prefix containing at most max runes without
// splitting a multi-byte UTF-8 rune. Deliberate native UTF-8 divergence from
// JavaScript UTF-16 string slicing (code points rather than code units).
func chatLimitRunes(value string, max int) string {
	return doc.LimitRunes(value, max)
}

// chatJSNumberString formats a JavaScript number the way String(number) does.
func chatJSNumberString(value float64) string {
	return wire.FormatNumber(value)
}

// chatJSString mirrors String(value) for the scalar values read from decoded
// JSON/BSON documents. Nil maps to "" at call sites that use `|| ”`.
func chatJSString(value any) string {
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
		return chatJSNumberString(float64(typed))
	case float64:
		return chatJSNumberString(typed)
	case bson.ObjectID:
		return typed.Hex()
	case bson.DateTime:
		return wire.FormatISO(typed.Time())
	case bson.Decimal128:
		if typed.IsNaN() {
			return "NaN"
		}
		if sign := typed.IsInf(); sign != 0 {
			if sign < 0 {
				return "-Infinity"
			}
			return "Infinity"
		}
		return typed.String()
	case time.Time:
		return wire.FormatISO(typed)
	case []any:
		parts := make([]string, len(typed))
		for index, item := range typed {
			if item == nil {
				continue
			}
			parts[index] = chatJSString(item)
		}
		return strings.Join(parts, ",")
	case map[string]any, bson.M:
		return "[object Object]"
	default:
		if record, ok := plainRecord(value); ok {
			_ = record
			return "[object Object]"
		}
		if array, ok := arrayValues(value); ok {
			parts := make([]string, len(array))
			for index, item := range array {
				if item == nil {
					continue
				}
				parts[index] = chatJSString(item)
			}
			return strings.Join(parts, ",")
		}
		encoded, err := json.Marshal(value)
		if err == nil {
			return string(encoded)
		}
		return ""
	}
}

// chatTruthyString mirrors String(value || ”).
func chatTruthyString(value any) string {
	if !isTruthy(value) {
		return ""
	}
	return chatJSString(value)
}

// chatNumber mirrors Number(value) for decoded BSON values. A missing key is
// represented as nil and yields NaN, matching Number(undefined).
func chatNumber(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return math.NaN()
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		text := chatTrim(typed)
		if text == "" {
			return 0
		}
		if text == "Infinity" || text == "+Infinity" {
			return math.Inf(1)
		}
		if text == "-Infinity" {
			return math.Inf(-1)
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return math.NaN()
		}
		return parsed
	case bson.Decimal128:
		if typed.IsNaN() {
			return math.NaN()
		}
		if sign := typed.IsInf(); sign != 0 {
			if sign < 0 {
				return math.Inf(-1)
			}
			return math.Inf(1)
		}
		parsed, err := strconv.ParseFloat(typed.String(), 64)
		if err != nil {
			return math.NaN()
		}
		return parsed
	default:
		if number, ok := numericFloat64(value); ok {
			return number
		}
		if value == nil {
			return 0
		}
		return math.NaN()
	}
}

func chatIsFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func chatIsSafeInteger(value float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return false
	}
	return value >= -9007199254740991 && value <= 9007199254740991
}

func chatRound(value float64) float64 {
	return math.Floor(value + 0.5)
}

// chatInt64FromNumber converts a finite integral number to int64, clamping
// out-of-range values instead of overflowing.
func chatInt64FromNumber(value float64) int64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	if value >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if value <= float64(math.MinInt64) {
		return math.MinInt64
	}
	return int64(math.Trunc(value))
}

// chatFormatISO formats an instant like JavaScript Date#toISOString with
// millisecond precision.
func chatFormatISO(at time.Time) string {
	return wire.FormatISO(at)
}

// chatStringOrEmpty mirrors String(value || ”).
func chatStringOrEmpty(value any) string {
	if !isTruthy(value) {
		return ""
	}
	return chatJSString(value)
}

// chatLookupRecord reads a plain record field from a decoded document.
func chatLookupRecord(document map[string]any, key string) (any, bool) {
	if document == nil {
		return nil, false
	}
	value, ok := document[key]
	return value, ok
}
