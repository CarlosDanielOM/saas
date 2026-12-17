package doc

import (
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const maxIndirections = 32

// Get safely walks a nested BSON/Go value along path segments. Each path
// argument may itself contain dots; for example Get(doc, "channel.id") and
// Get(doc, "channel", "id") are equivalent. Lookups traverse bson.M, bson.D,
// string-keyed maps, pointers/interfaces to them, and slices/arrays by
// non-negative numeric index. Missing, nil, out-of-range or non-traversable
// values yield nil. Returned values keep their concrete type and are never
// formatted or coerced.
func Get(v any, path ...string) any {
	if len(path) == 0 {
		return v
	}
	cur := v
	for _, part := range path {
		for _, segment := range strings.Split(part, ".") {
			cur = lookupStep(cur, segment)
			if cur == nil {
				return nil
			}
		}
	}
	return cur
}

func lookupStep(v any, key string) any {
	rv := indirectValue(v)
	if !rv.IsValid() || !rv.CanInterface() {
		return nil
	}
	if d, ok := rv.Interface().(bson.D); ok {
		for _, elem := range d {
			if elem.Key == key {
				return elem.Value
			}
		}
		return nil
	}
	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String || rv.IsNil() {
			return nil
		}
		mapKey := reflect.ValueOf(key)
		if mapKey.Type() != rv.Type().Key() {
			mapKey = mapKey.Convert(rv.Type().Key())
		}
		out := rv.MapIndex(mapKey)
		if !out.IsValid() {
			return nil
		}
		return out.Interface()
	case reflect.Slice, reflect.Array:
		idx, ok := parseArrayIndex(key)
		if !ok || idx >= rv.Len() {
			return nil
		}
		out := rv.Index(idx)
		if !out.CanInterface() {
			return nil
		}
		return out.Interface()
	default:
		return nil
	}
}

func indirectValue(v any) reflect.Value {
	if v == nil {
		return reflect.Value{}
	}
	rv := reflect.ValueOf(v)
	for depth := 0; rv.IsValid() && (rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface); depth++ {
		if depth >= maxIndirections || rv.IsNil() {
			return reflect.Value{}
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return reflect.Value{}
	}
	return rv
}

func parseArrayIndex(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	idx, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return idx, true
}

// String returns a string value at path, or "" when the path is missing, nil
// or not string-kinded. It never formats ObjectIDs, DateTimes, numbers,
// booleans or containers into text.
func String(v any, path ...string) string {
	target := Get(v, path...)
	if target == nil {
		return ""
	}
	if s, ok := target.(string); ok {
		return s
	}
	rv := indirectValue(target)
	if !rv.IsValid() || !rv.CanInterface() || rv.Kind() != reflect.String {
		return ""
	}
	return rv.String()
}

// Float returns a numeric value at path as float64, or 0 when the path is
// missing, nil or not a supported numeric scalar. Supported values are Go
// integer, unsigned integer and floating-point primitives plus
// bson.Decimal128. Strings, booleans, bson.DateTime and containers yield 0.
func Float(v any, path ...string) float64 {
	switch n := Get(v, path...).(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int8:
		return float64(n)
	case int16:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	case uint:
		return float64(n)
	case uint8:
		return float64(n)
	case uint16:
		return float64(n)
	case uint32:
		return float64(n)
	case uint64:
		return float64(n)
	case bson.Decimal128:
		return decimalFloat(n)
	default:
		return 0
	}
}

// Int returns an exact int64 value at path, or 0 when the path is missing,
// nil, not an integer-compatible scalar, fractional, non-finite or outside
// int64 range. Integral floats and exact integer bson.Decimal128 values are
// converted; strings, booleans, bson.DateTime and containers yield 0.
func Int(v any, path ...string) int64 {
	switch n := Get(v, path...).(type) {
	case int:
		return int64(n)
	case int8:
		return int64(n)
	case int16:
		return int64(n)
	case int32:
		return int64(n)
	case int64:
		return n
	case uint:
		return uintToInt64(uint64(n))
	case uint8:
		return int64(n)
	case uint16:
		return int64(n)
	case uint32:
		return int64(n)
	case uint64:
		return uintToInt64(n)
	case float32:
		return intFromFloat(float64(n))
	case float64:
		return intFromFloat(n)
	case bson.Decimal128:
		return decimalInt(n)
	default:
		return 0
	}
}

func uintToInt64(n uint64) int64 {
	if n > math.MaxInt64 {
		return 0
	}
	return int64(n)
}

func intFromFloat(f float64) int64 {
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
		return 0
	}
	const (
		minInt64Float          = -9223372036854775808.0
		maxInt64ExclusiveFloat = 9223372036854775808.0
	)
	if f < minInt64Float || f >= maxInt64ExclusiveFloat {
		return 0
	}
	return int64(f)
}

func decimalFloat(d bson.Decimal128) float64 {
	if d.IsNaN() {
		return math.NaN()
	}
	if sign := d.IsInf(); sign != 0 {
		if sign < 0 {
			return math.Inf(-1)
		}
		return math.Inf(1)
	}
	f, err := strconv.ParseFloat(d.String(), 64)
	if err != nil {
		return 0
	}
	return f
}

func decimalInt(d bson.Decimal128) int64 {
	if d.IsNaN() || d.IsInf() != 0 {
		return 0
	}
	mantissa, exp, err := d.BigInt()
	if err != nil || mantissa == nil || mantissa.Sign() == 0 {
		return 0
	}
	if exp >= 0 {
		if exp > 19 {
			return 0
		}
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)
		mantissa.Mul(mantissa, scale)
	} else {
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-exp)), nil)
		remainder := new(big.Int)
		mantissa.QuoRem(mantissa, scale, remainder)
		if remainder.Sign() != 0 {
			return 0
		}
	}
	if !mantissa.IsInt64() {
		return 0
	}
	return mantissa.Int64()
}

// Bool returns a bool value at path, or false when the path is missing, nil
// or not a bool.
func Bool(v any, path ...string) bool {
	b, _ := Get(v, path...).(bool)
	return b
}

// Time returns a time.Time value at path, or the zero time when the path is
// missing, nil or not a time.Time, *time.Time or bson.DateTime. It preserves
// the value's instant and location for time.Time and uses bson.DateTime.Time
// for BSON dates; it never parses strings or numeric timestamps.
func Time(v any, path ...string) time.Time {
	switch t := Get(v, path...).(type) {
	case time.Time:
		return t
	case *time.Time:
		if t != nil {
			return *t
		}
		return time.Time{}
	case bson.DateTime:
		return t.Time()
	default:
		return time.Time{}
	}
}

// Map returns a bson.M document at path, or nil when the path is missing, nil
// or not a document. bson.M and map[string]any are returned as is; bson.D and
// other string-keyed maps are converted shallowly to a new bson.M. Values
// inside the document keep their concrete types. bson.D duplicate keys use the
// last value.
func Map(v any, path ...string) bson.M {
	rv := indirectValue(Get(v, path...))
	if !rv.IsValid() || !rv.CanInterface() {
		return nil
	}
	switch document := rv.Interface().(type) {
	case bson.M:
		if document == nil {
			return nil
		}
		return document
	case map[string]any:
		if document == nil {
			return nil
		}
		return bson.M(document)
	case bson.D:
		if document == nil {
			return nil
		}
		out := make(bson.M, len(document))
		for _, elem := range document {
			out[elem.Key] = elem.Value
		}
		return out
	}
	if rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String || rv.IsNil() {
		return nil
	}
	out := make(bson.M, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		value := iter.Value()
		if !value.CanInterface() {
			return nil
		}
		out[iter.Key().String()] = value.Interface()
	}
	return out
}

// Array returns a bson.A array at path, or nil when the path is missing, nil,
// a document, a byte slice/array, or another non-array type. bson.A and []any
// are returned as is; other non-byte slices and arrays are copied into a new
// bson.A. Elements keep their concrete types.
func Array(v any, path ...string) bson.A {
	rv := indirectValue(Get(v, path...))
	if !rv.IsValid() || !rv.CanInterface() {
		return nil
	}
	switch array := rv.Interface().(type) {
	case bson.A:
		if array == nil {
			return nil
		}
		return array
	case []any:
		if array == nil {
			return nil
		}
		return bson.A(array)
	case bson.D:
		return nil
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return nil
		}
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil
		}
		out := make(bson.A, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			elem := rv.Index(i)
			if !elem.CanInterface() {
				return nil
			}
			out[i] = elem.Interface()
		}
		return out
	default:
		return nil
	}
}
