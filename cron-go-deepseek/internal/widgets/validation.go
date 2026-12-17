package widgets

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

const maxSafeInteger = int64(9007199254740991)

// objectValue mirrors roulette/model.ts object(value): plain objects only.
func objectValue(value any) (map[string]any, error) {
	document := doc.Map(value)
	if document == nil {
		return nil, fail("invalid", "Expected an object")
	}
	return document, nil
}

// textValue mirrors text(value, field, max): a trimmed non-empty string with
// baseline maximum length. Length is counted in Unicode runes (native UTF-8)
// rather than JavaScript UTF-16 code units.
func textValue(value any, field string, max int) (string, error) {
	text, ok := value.(string)
	if !ok {
		return "", fail("invalid", fmt.Sprintf("%s must contain 1–%d characters", field, max))
	}
	trimmed := wire.TrimSpace(text)
	if trimmed == "" || doc.RuneLen(trimmed) > max {
		return "", fail("invalid", fmt.Sprintf("%s must contain 1–%d characters", field, max))
	}
	return trimmed, nil
}

// safeIntegerValue mirrors the JavaScript typeof value === 'number' &&
// Number.isSafeInteger(value) check. Go numeric primitives and exact integral
// floats are accepted; strings, booleans, nil, non-finite values, fractions
// and integers outside the JavaScript safe range are rejected.
func safeIntegerValue(value any) (int64, bool) {
	switch number := value.(type) {
	case int:
		n := int64(number)
		return n, n >= -maxSafeInteger && n <= maxSafeInteger
	case int8:
		return int64(number), true
	case int16:
		return int64(number), true
	case int32:
		return int64(number), true
	case int64:
		return number, number >= -maxSafeInteger && number <= maxSafeInteger
	case uint:
		n := uint64(number)
		if n > uint64(maxSafeInteger) {
			return 0, false
		}
		return int64(n), true
	case uint8:
		return int64(number), true
	case uint16:
		return int64(number), true
	case uint32:
		return int64(number), true
	case uint64:
		if number > uint64(maxSafeInteger) {
			return 0, false
		}
		return int64(number), true
	case float32:
		return safeIntegerFloat(float64(number))
	case float64:
		return safeIntegerFloat(number)
	case json.Number:
		text := string(number)
		if integer, err := strconv.ParseInt(text, 10, 64); err == nil {
			return integer, integer >= -maxSafeInteger && integer <= maxSafeInteger
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, false
		}
		return safeIntegerFloat(parsed)
	case bson.Decimal128:
		return decimalSafeInteger(number)
	default:
		return 0, false
	}
}

func safeIntegerFloat(number float64) (int64, bool) {
	if math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return 0, false
	}
	if number < float64(-maxSafeInteger) || number > float64(maxSafeInteger) {
		return 0, false
	}
	return int64(number), true
}

func decimalSafeInteger(value bson.Decimal128) (int64, bool) {
	if value.IsNaN() || value.IsInf() != 0 {
		return 0, false
	}
	// doc.Int returns 0 for fractions and overflow; the safe bounds below
	// also reject integers outside JavaScript's exact integer range.
	n := doc.Int(value)
	if n < -maxSafeInteger || n > maxSafeInteger {
		return 0, false
	}
	return n, true
}

// integerValue mirrors integer(value, field, min, max) from roulette/model.ts.
func integerValue(value any, field string, min, max int64) (int, error) {
	n, ok := safeIntegerValue(value)
	if !ok || n < min || n > max {
		return 0, fail("invalid", fmt.Sprintf("%s must be an integer between %d and %d", field, min, max))
	}
	return int(n), nil
}

// booleanValue mirrors boolean(value, name).
func booleanValue(value any, name string) (bool, error) {
	flag, ok := value.(bool)
	if !ok {
		return false, fail("invalid", fmt.Sprintf("%s must be a boolean", name))
	}
	return flag, nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func stringArrayValue(value any, field string, message string) ([]string, error) {
	if value == nil {
		return nil, fail("invalid", message)
	}
	rawArray := doc.Array(value)
	if rawArray == nil {
		return nil, fail("invalid", message)
	}
	out := make([]string, 0, len(rawArray))
	for _, item := range rawArray {
		text, ok := item.(string)
		if !ok {
			return nil, fail("invalid", message)
		}
		out = append(out, text)
	}
	return out, nil
}

// numericValueToInt64 converts decoded BSON/JSON numbers without accepting
// strings or booleans. Fractions and non-finite values fail.
func numericValueToInt64(value any) (int64, bool) {
	switch number := value.(type) {
	case int:
		return int64(number), true
	case int8:
		return int64(number), true
	case int16:
		return int64(number), true
	case int32:
		return int64(number), true
	case int64:
		return number, true
	case uint:
		if uint64(number) > math.MaxInt64 {
			return 0, false
		}
		return int64(number), true
	case uint8:
		return int64(number), true
	case uint16:
		return int64(number), true
	case uint32:
		return int64(number), true
	case uint64:
		if number > math.MaxInt64 {
			return 0, false
		}
		return int64(number), true
	case float32:
		return floatToInt64(float64(number))
	case float64:
		return floatToInt64(number)
	case json.Number:
		parsed, err := strconv.ParseInt(string(number), 10, 64)
		if err == nil {
			return parsed, true
		}
		floatParsed, err := strconv.ParseFloat(string(number), 64)
		if err != nil {
			return 0, false
		}
		return floatToInt64(floatParsed)
	case bson.Decimal128:
		if number.IsNaN() || number.IsInf() != 0 {
			return 0, false
		}
		return doc.Int(number), true
	default:
		return 0, false
	}
}

func floatToInt64(number float64) (int64, bool) {
	if math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return 0, false
	}
	if number < -9223372036854775808.0 || number >= 9223372036854775808.0 {
		return 0, false
	}
	return int64(number), true
}

func numericValueToFloat(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int8:
		return float64(number), true
	case int16:
		return float64(number), true
	case int32:
		return float64(number), true
	case int64:
		return float64(number), true
	case uint:
		return float64(number), true
	case uint8:
		return float64(number), true
	case uint16:
		return float64(number), true
	case uint32:
		return float64(number), true
	case uint64:
		return float64(number), true
	case float32:
		return float64(number), true
	case float64:
		return number, true
	case json.Number:
		parsed, err := strconv.ParseFloat(string(number), 64)
		return parsed, err == nil
	case bson.Decimal128:
		return doc.Float(number), true
	default:
		return 0, false
	}
}

func isTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case int32:
		return typed != 0
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	case float32:
		return typed != 0 && !math.IsNaN(float64(typed))
	default:
		return true
	}
}

func nowMillis(clock interface{ Now() time.Time }) int64 {
	if clock != nil {
		return clock.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}
