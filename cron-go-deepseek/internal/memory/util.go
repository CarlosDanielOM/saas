package memory

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// TrimJSWhitespace mirrors JavaScript String.prototype.trim over UTF-8 runes,
// including the BOM U+FEFF that unicode.IsSpace does not classify as space.
func TrimJSWhitespace(value string) string {
	return strings.TrimFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || r == '\uFEFF'
	})
}

// NormalizeText mirrors normalizeText in the memory helpers:
// String(value || ”).trim().
func NormalizeText(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return TrimJSWhitespace(typed)
	case bool:
		if !typed {
			return ""
		}
		return "true"
	case float64:
		if typed == 0 || math.IsNaN(typed) {
			return ""
		}
		return TrimJSWhitespace(jsNumberText(typed))
	case float32:
		return NormalizeText(float64(typed))
	case int:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int8:
		return NormalizeText(int64(typed))
	case int16:
		return NormalizeText(int64(typed))
	case int32:
		return NormalizeText(int64(typed))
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
	case uint64:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(typed, 10)
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			return TrimJSWhitespace(typed.String())
		}
		if number == 0 {
			return ""
		}
		return TrimJSWhitespace(jsNumberText(number))
	default:
		if s, ok := value.(fmt.Stringer); ok {
			return TrimJSWhitespace(s.String())
		}
		return TrimJSWhitespace(fmt.Sprint(value))
	}
}

// JSTruthy mirrors JavaScript Boolean(value) for decoded JSON/BSON values.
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
	case json.Number:
		number, err := typed.Float64()
		return err == nil && number != 0 && !math.IsNaN(number)
	default:
		return true
	}
}

// JSNumberFromAny implements Number(value) for the scalar BSON/JSON shapes
// used by these helpers. Unparseable values produce NaN, matching JS.
func JSNumberFromAny(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		return parseJSNumber(typed)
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
		number, err := typed.Float64()
		if err != nil {
			return math.NaN()
		}
		return number
	default:
		return math.NaN()
	}
}

func parseJSNumber(raw string) float64 {
	text := TrimJSWhitespace(raw)
	if text == "" {
		return 0
	}
	switch strings.ToLower(text) {
	case "infinity", "+infinity":
		return math.Inf(1)
	case "-infinity":
		return math.Inf(-1)
	case "nan", "+nan", "-nan":
		return math.NaN()
	}
	if strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
		if value, err := strconv.ParseUint(text[2:], 16, 64); err == nil {
			return float64(value)
		}
		return math.NaN()
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return math.NaN()
	}
	return number
}

func jsNumberText(value float64) string {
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
	abs := math.Abs(value)
	if abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(value, 'f', -1, 64)
	}
	return strconv.FormatFloat(value, 'e', -1, 64)
}

// FormatJSNumber renders a finite number like JavaScript's String(number) for
// log and template interpolation.
func FormatJSNumber(value float64) string {
	return jsNumberText(value)
}

// jsStringValue mirrors JavaScript String(value) for decoded scalar values.
func jsStringValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case float64:
		return jsNumberText(typed)
	case float32:
		return jsNumberText(float64(typed))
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
	case json.Number:
		return typed.String()
	default:
		return fmt.Sprint(typed)
	}
}

// jsStringOrEmpty mirrors String(value || ”) without trimming.
func jsStringOrEmpty(value any) string {
	if !JSTruthy(value) {
		return ""
	}
	return jsStringValue(value)
}

// IDString renders a BSON ObjectID or string identifier as text.
func IDString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case interface{ Hex() string }:
		return typed.Hex()
	default:
		return fmt.Sprint(typed)
	}
}

func clampFloat(value, min, max float64) float64 {
	if math.IsNaN(value) {
		return min
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func normalizeConfidence(value any) float64 {
	parsed := JSNumberFromAny(value)
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0
	}
	return clampFloat(parsed, 0, 1)
}

func clampConfidenceDefault(value any) float64 {
	parsed := JSNumberFromAny(value)
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0.5
	}
	return clampFloat(parsed, 0, 1)
}

func roundJS(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value + 0.5)
}

func trimRuneLimit(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for i := range value {
		if count == limit {
			return value[:i]
		}
		count++
	}
	return value
}

func runeLen(value string) int {
	return utf8.RuneCountInString(value)
}

// ISOString formats like JavaScript Date#toISOString (UTC, millisecond).
func ISOString(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

func parseISOTime(raw string) (time.Time, bool) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed, true
	}
	if parsed, err := time.Parse("2006-01-02", raw); err == nil {
		return parsed.UTC(), true
	}
	return time.Time{}, false
}

// NormalizeTimestampMS mirrors normalizeTimestampMs: a Date or parseable value
// in milliseconds, falling back to now for missing/invalid/non-positive input.
func NormalizeTimestampMS(value any, now time.Time) float64 {
	var millis float64
	switch typed := value.(type) {
	case time.Time:
		millis = float64(typed.UnixMilli())
	case *time.Time:
		if typed != nil {
			millis = float64(typed.UnixMilli())
		} else {
			millis = math.NaN()
		}
	case string:
		if parsed, ok := parseISOTime(typed); ok {
			millis = float64(parsed.UnixMilli())
		} else {
			millis = math.NaN()
		}
	case float64:
		millis = typed
	case float32:
		millis = float64(typed)
	case int:
		millis = float64(typed)
	case int64:
		millis = float64(typed)
	case int32:
		millis = float64(typed)
	default:
		millis = math.NaN()
	}
	if math.IsNaN(millis) || math.IsInf(millis, 0) || millis <= 0 {
		return float64(now.UnixMilli())
	}
	return millis
}

// NormalizeTimestamp mirrors normalizeTimestamp in retrieve_chat_window:
// Number(value) floored when finite, otherwise 0.
func NormalizeTimestamp(value any) int64 {
	parsed := JSNumberFromAny(value)
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0
	}
	return int64(math.Floor(parsed))
}

// EncodeURIComponent mirrors JavaScript encodeURIComponent for native UTF-8.
func EncodeURIComponent(value string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' || b == '.' || b == '!' || b == '~' || b == '*' || b == '\'' || b == '(' || b == ')' {
			out.WriteByte(b)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hex[b>>4])
		out.WriteByte(hex[b&0x0f])
	}
	return out.String()
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	var builder strings.Builder
	encoder := json.NewEncoder(&builder)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	out := builder.String()
	out = strings.TrimSuffix(out, "\n")
	return []byte(out), nil
}

// splitJSWhitespaceTrims reports whether a bare host/value has no surrounding
// whitespace, used for validation helpers.
func hasSurroundingWhitespace(value string) bool {
	return TrimJSWhitespace(value) != value
}
