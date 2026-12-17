package roulette

import (
	"math"
	"strconv"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

// numberFloat extracts a numeric scalar without coercing strings or booleans.
func numberFloat(value any) (float64, bool) {
	switch v := value.(type) {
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
	case bson.Decimal128:
		return doc.Float(v), true
	default:
		return 0, false
	}
}

// jsToNumber mirrors JS Number(value) for the scalar BSON shapes stored on
// roulette documents. A missing property is handled by the caller separately;
// a present null becomes 0 and an unparseable value becomes NaN.
func jsToNumber(value any) (float64, bool) {
	if value == nil {
		return 0, true
	}
	if number, ok := numberFloat(value); ok {
		return number, true
	}
	switch v := value.(type) {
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
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.NaN(), true
		}
		return parsed, true
	default:
		return math.NaN(), true
	}
}

// jsNumberBSON encodes a JS number the way the MongoDB Node driver does:
// safe integers in the int32 range become BSON int32, everything else double.
func jsNumberBSON(value float64) any {
	if !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value &&
		value >= math.MinInt32 && value <= math.MaxInt32 {
		return int32(value)
	}
	return value
}

// jsStrictEqual mirrors === for the string/number/bool/null values used in
// roulette state and action records.
func jsStrictEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if as, ok := rawString(a); ok {
		bs, ok := rawString(b)
		return ok && as == bs
	}
	if ab, ok := a.(bool); ok {
		bb, ok := b.(bool)
		return ok && ab == bb
	}
	an, aok := numberFloat(a)
	bn, bok := numberFloat(b)
	if aok || bok {
		return aok && bok && !math.IsNaN(an) && !math.IsNaN(bn) && an == bn
	}
	return false
}

func rawString(value any) (string, bool) {
	if value == nil {
		return "", false
	}
	if text, ok := value.(string); ok {
		return text, true
	}
	return "", false
}

func rawStringAt(m bson.M, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	value, ok := m[key]
	if !ok {
		return "", false
	}
	return rawString(value)
}
