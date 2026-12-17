package goals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

// GoalError carries the baseline GoalError code, HTTP status and message.
type GoalError struct {
	Code    string
	Message string
	Status  int
}

func (e *GoalError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func goalError(code, message string, status ...int) *GoalError {
	codeValue := 400
	if len(status) > 0 {
		codeValue = status[0]
	}
	return &GoalError{Code: code, Message: message, Status: codeValue}
}

func normalizeGoalContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// IsGoalError reports whether err is a *GoalError.
func IsGoalError(err error) bool {
	var target *GoalError
	return errors.As(err, &target)
}

const maxSafeInteger = int64(9007199254740991)

// trimJS matches JavaScript String#trim for native UTF-8 strings.
func trimJS(value string) string {
	return wire.TrimSpace(value)
}

// runeLength counts Unicode code points (native UTF-8), never UTF-16 units.
func runeLength(value string) int {
	return doc.RuneLen(value)
}

// limitRunes truncates a native UTF-8 string to at most max code points
// without splitting a valid multi-byte rune. Malformed bytes count as one-byte
// RuneError values, matching Go range semantics.
func limitRunes(value string, max int) string {
	return doc.LimitRunes(value, max)
}

// numberValue returns the numeric value of a JSON/BSON number primitive.
// Strings, booleans and containers are deliberately rejected.
func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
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
	case float32:
		return float64(v), true
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func finiteNumber(value any) (float64, bool) {
	number, ok := numberValue(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

// safeIntegerValue implements Number.isSafeInteger for decoded values.
func safeIntegerValue(value any) (int64, bool) {
	number, ok := numberValue(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return 0, false
	}
	if number < -float64(maxSafeInteger) || number > float64(maxSafeInteger) {
		return 0, false
	}
	return int64(number), true
}

func safeIntegerMax(value any, max int64) (int64, bool) {
	number, ok := safeIntegerValue(value)
	if !ok || number < 1 || number > max {
		return 0, false
	}
	return number, true
}

// jsTruthy mirrors JavaScript truthiness for values crossing the port.
func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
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
	case float32:
		f := float64(v)
		return f != 0 && !math.IsNaN(f)
	case float64:
		return v != 0 && !math.IsNaN(v)
	case json.Number:
		f, err := v.Float64()
		return err == nil && f != 0 && !math.IsNaN(f)
	case []any:
		return v != nil
	case bson.A:
		return v != nil
	case map[string]any:
		return v != nil
	case bson.M:
		return v != nil
	case bson.D:
		return v != nil
	default:
		return true
	}
}

// objectValue mirrors goals/model.ts object(): a non-null, non-array plain
// object. bson.M, map[string]any and bson.D documents are accepted.
func objectValue(value any) (map[string]any, error) {
	switch v := value.(type) {
	case map[string]any:
		if v == nil {
			return nil, goalError("invalid", "Expected an object")
		}
		return v, nil
	case bson.M:
		if v == nil {
			return nil, goalError("invalid", "Expected an object")
		}
		return map[string]any(v), nil
	case bson.D:
		if v == nil {
			return nil, goalError("invalid", "Expected an object")
		}
		out := make(map[string]any, len(v))
		for _, elem := range v {
			out[elem.Key] = elem.Value
		}
		return out, nil
	default:
		return nil, goalError("invalid", "Expected an object")
	}
}

// objectValueAllowNil reports whether value is a plain object map.
func objectValueAllowNil(value any) (map[string]any, bool) {
	object, err := objectValue(value)
	return object, err == nil
}

func arrayValue(value any) ([]any, bool) {
	switch v := value.(type) {
	case []any:
		if v == nil {
			return nil, false
		}
		return v, true
	case bson.A:
		if v == nil {
			return nil, false
		}
		out := make([]any, len(v))
		copy(out, v)
		return out, true
	default:
		return nil, false
	}
}

func mapHasKey(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	_, ok := m[key]
	return ok
}

func hasUnknownKeys(m map[string]any, allowed ...string) bool {
	for key := range m {
		found := false
		for _, candidate := range allowed {
			if key == candidate {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// parseJSTimeMs parses an ISO-8601 timestamp the way Date.parse does for
// the exact formats accepted by the baseline regexes. It returns false when
// the timestamp is not finite.
func parseJSTimeMs(value string) (int64, bool) {
	if value == "" || !utf8.ValidString(value) {
		return 0, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02T15:04Z07:00",
	}
	for _, layout := range layouts {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

func jsParseMs(value string) float64 {
	ms, ok := parseJSTimeMs(value)
	if !ok {
		return math.NaN()
	}
	return float64(ms)
}

func jsParseOptionalMs(value *string) float64 {
	if value == nil {
		return math.NaN()
	}
	return jsParseMs(*value)
}

// jsStringify produces compact JSON like JSON.stringify without HTML or line
// separator escaping.
func jsStringify(value any) string {
	encoded, err := wire.MarshalJSON(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func jsonArrayHash(parts ...any) string {
	return sha256Hex(jsStringify(parts))
}

func jsString(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(v)
	case int8:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint:
		return strconv.FormatUint(uint64(v), 10)
	case uint8:
		return strconv.FormatUint(uint64(v), 10)
	case uint16:
		return strconv.FormatUint(uint64(v), 10)
	case uint32:
		return strconv.FormatUint(uint64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	case float64:
		if math.IsNaN(v) {
			return "NaN"
		}
		if math.IsInf(v, 1) {
			return "Infinity"
		}
		if math.IsInf(v, -1) {
			return "-Infinity"
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = jsString(item)
		}
		return strings.Join(parts, ",")
	case bson.A:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = jsString(item)
		}
		return strings.Join(parts, ",")
	case map[string]any, bson.M, bson.D:
		return "[object Object]"
	default:
		return ""
	}
}

func cloneStringPtr(value *string) *string {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func cloneInt64Ptr(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func cloneBoolPtr(value *bool) *bool {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
