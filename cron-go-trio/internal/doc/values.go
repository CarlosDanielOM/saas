package doc

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// String returns the string at path, or "" when it is missing or not a
// string. It never converts numbers; use FormatNumber or Text for that.
func String(value any, path ...string) string {
	switch typed := unpack(Get(value, path...)).(type) {
	case string:
		return typed
	case bson.Symbol:
		return string(typed)
	case *string:
		if typed != nil {
			return *typed
		}
	}
	return ""
}

// Trimmed is TrimSpace(String(...)): the TypeScript normalizeValue helper.
func Trimmed(value any, path ...string) string {
	return TrimSpace(String(value, path...))
}

// Int returns the integer at path. Any numeric type is accepted; finite
// floats truncate toward zero and saturate at the int64 range. Strings,
// booleans and missing values return 0.
func Int(value any, path ...string) int64 {
	found := unpack(Get(value, path...))
	if integer, isInt := exactInt(found); isInt {
		return integer
	}
	number, ok := numeric(found)
	if !ok {
		return 0
	}
	return truncate(number)
}

// Float returns the number at path as float64, or 0 when it is missing or
// not numeric. NaN stays NaN.
func Float(value any, path ...string) float64 {
	number, _ := numeric(unpack(Get(value, path...)))
	return number
}

// Bool returns the boolean at path, or false.
func Bool(value any, path ...string) bool {
	switch typed := unpack(Get(value, path...)).(type) {
	case bool:
		return typed
	case *bool:
		return typed != nil && *typed
	}
	return false
}

// Time returns the time at path. It accepts time.Time, bson.DateTime,
// bson.Timestamp and ISO 8601 strings (see ParseISO). Anything else returns
// the zero time. Results are UTC.
func Time(value any, path ...string) time.Time {
	switch typed := unpack(Get(value, path...)).(type) {
	case time.Time:
		return typed.UTC()
	case *time.Time:
		if typed != nil {
			return typed.UTC()
		}
	case bson.DateTime:
		return typed.Time().UTC()
	case bson.Timestamp:
		return time.Unix(int64(typed.T), 0).UTC()
	case string:
		if parsed, ok := ParseISO(typed); ok {
			return parsed
		}
	}
	return time.Time{}
}

// Map returns the document at path as bson.M (ordered documents are
// converted), or nil. The returned map shares nested values with the input.
func Map(value any, path ...string) bson.M {
	switch typed := unpack(Get(value, path...)).(type) {
	case bson.M:
		return typed
	case map[string]any:
		return bson.M(typed)
	case bson.D:
		if typed == nil {
			return nil
		}
		out := make(bson.M, len(typed))
		for _, element := range typed {
			if _, exists := out[element.Key]; !exists {
				out[element.Key] = element.Value
			}
		}
		return out
	case map[string]string:
		out := make(bson.M, len(typed))
		for key, item := range typed {
			out[key] = item
		}
		return out
	}
	return nil
}

// Document returns the document at path as an ordered bson.D, or nil. A
// bson.M converts with sorted keys so the result is deterministic.
func Document(value any, path ...string) bson.D {
	switch typed := unpack(Get(value, path...)).(type) {
	case bson.D:
		return typed
	case bson.M:
		return sortedD(typed)
	case map[string]any:
		return sortedD(typed)
	}
	return nil
}

func sortedD(values map[string]any) bson.D {
	if values == nil {
		return nil
	}
	keys := sortedKeys(values)
	out := make(bson.D, 0, len(keys))
	for _, key := range keys {
		out = append(out, bson.E{Key: key, Value: values[key]})
	}
	return out
}

// Array returns the array at path as []any, or nil.
func Array(value any, path ...string) []any {
	found := unpack(Get(value, path...))
	switch typed := found.(type) {
	case []any:
		return typed
	case bson.A:
		return []any(typed)
	case nil, bson.D, bson.ObjectID:
		return nil
	}
	reflected := reflect.ValueOf(found)
	if reflected.Kind() != reflect.Slice && reflected.Kind() != reflect.Array {
		return nil
	}
	if reflected.Kind() == reflect.Slice && reflected.IsNil() {
		return nil
	}
	out := make([]any, reflected.Len())
	for i := range out {
		out[i] = reflected.Index(i).Interface()
	}
	return out
}

// Truthy reports JavaScript truthiness: nil, false, 0, NaN and "" are false.
// Documents, arrays and times are true.
func Truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case bson.Null, bson.Undefined:
		return false
	}
	if number, ok := numeric(value); ok {
		return number != 0 && !math.IsNaN(number)
	}
	return true
}

// Number is JavaScript Number(value) for the values cron payloads carry:
// nil (null or missing) is 0, booleans are 1 or 0, numbers pass through,
// strings use StringToNumber, times are epoch milliseconds, everything else
// is NaN. Ports of `Number(x || 0)` can call Number directly because a
// missing value is 0 and "" is 0.
func Number(value any, path ...string) float64 {
	found := unpack(Get(value, path...))
	switch typed := found.(type) {
	case nil:
		return 0
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		return StringToNumber(typed)
	case time.Time:
		return float64(typed.UnixMilli())
	case bson.DateTime:
		return float64(typed)
	case bson.Null:
		return 0
	}
	if number, ok := numeric(found); ok {
		return number
	}
	return math.NaN()
}

// StringToNumber implements the JavaScript StringToNumber conversion:
// surrounding JavaScript whitespace is ignored, "" is 0, decimal literals
// with optional sign and exponent, Infinity, and unsigned 0x/0o/0b integers
// are accepted. Anything else is NaN.
func StringToNumber(text string) float64 {
	trimmed := TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	switch trimmed {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(trimmed) > 2 && trimmed[0] == '0' {
		base := 0
		switch trimmed[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			return radixNumber(trimmed[2:], base)
		}
	}
	if !decimalLiteral(trimmed) {
		return math.NaN()
	}
	number, err := strconv.ParseFloat(trimmed, 64)
	if err != nil && !isRangeError(err) {
		return math.NaN()
	}
	return number
}

func isRangeError(err error) bool {
	numErr, ok := err.(*strconv.NumError)
	return ok && numErr.Err == strconv.ErrRange
}

func radixNumber(digits string, base int) float64 {
	if digits == "" {
		return math.NaN()
	}
	result := 0.0
	for _, digit := range digits {
		var value int
		switch {
		case digit >= '0' && digit <= '9':
			value = int(digit - '0')
		case digit >= 'a' && digit <= 'z':
			value = int(digit-'a') + 10
		case digit >= 'A' && digit <= 'Z':
			value = int(digit-'A') + 10
		default:
			return math.NaN()
		}
		if value >= base {
			return math.NaN()
		}
		result = result*float64(base) + float64(value)
	}
	return result
}

// decimalLiteral validates StrDecimalLiteral: [+-] (digits [. digits] | . digits) [e [+-] digits].
func decimalLiteral(text string) bool {
	i := 0
	if text[i] == '+' || text[i] == '-' {
		i++
	}
	digits := 0
	for i < len(text) && text[i] >= '0' && text[i] <= '9' {
		i++
		digits++
	}
	if i < len(text) && text[i] == '.' {
		i++
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
		i++
		if i < len(text) && (text[i] == '+' || text[i] == '-') {
			i++
		}
		exponent := 0
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
			exponent++
		}
		if exponent == 0 {
			return false
		}
	}
	return i == len(text)
}

// NumberValue returns f in the BSON shape the Node.js driver writes for a
// JavaScript number: int32 when f is an integer within the int32 range
// (and not -0), otherwise float64. Use it for numeric fields a port stores
// in Mongo next to TypeScript writers.
func NumberValue(f float64) any {
	if f == math.Trunc(f) && f >= math.MinInt32 && f <= math.MaxInt32 && !(f == 0 && math.Signbit(f)) {
		return int32(f)
	}
	return f
}

// IsFinite reports whether f is neither NaN nor infinite (Number.isFinite).
func IsFinite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

func numeric(value any) (float64, bool) {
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
		number, err := strconv.ParseFloat(string(typed), 64)
		if err != nil && !isRangeError(err) {
			return 0, false
		}
		return number, true
	case bson.Decimal128:
		number, err := strconv.ParseFloat(strings.TrimSpace(typed.String()), 64)
		if err != nil && !isRangeError(err) {
			return 0, false
		}
		return number, true
	}
	return 0, false
}

// exactInt keeps integer types exact instead of routing them through float64.
func exactInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int8:
		return int64(typed), true
	case int16:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case uint:
		if uint64(typed) > math.MaxInt64 {
			return math.MaxInt64, true
		}
		return int64(typed), true
	case uint8:
		return int64(typed), true
	case uint16:
		return int64(typed), true
	case uint32:
		return int64(typed), true
	case uint64:
		if typed > math.MaxInt64 {
			return math.MaxInt64, true
		}
		return int64(typed), true
	case json.Number:
		if integer, err := typed.Int64(); err == nil {
			return integer, true
		}
	}
	return 0, false
}

func truncate(number float64) int64 {
	switch {
	case math.IsNaN(number):
		return 0
	case number >= math.MaxInt64:
		return math.MaxInt64
	case number <= math.MinInt64:
		return math.MinInt64
	}
	return int64(number)
}
