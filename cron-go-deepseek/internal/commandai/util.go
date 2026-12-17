package commandai

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

func jsTrim(value string) string {
	return wire.TrimSpace(value)
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

// jsQuote mirrors prompts.ai quote(): JSON.stringify plus escaping angle
// brackets so reference section boundaries cannot be rewritten.
func jsQuote(value any) string {
	encoded, err := wire.MarshalJSON(value)
	if err != nil {
		return `""`
	}
	text := string(encoded)
	text = strings.ReplaceAll(text, "<", `\u003c`)
	text = strings.ReplaceAll(text, ">", `\u003e`)
	return text
}

func jsTruthy(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	case float32:
		f := float64(typed)
		return f != 0 && !math.IsNaN(f)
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
	case bson.ObjectID:
		return true
	default:
		return true
	}
}

// jsStringNullish mirrors String(value ?? ”).
func jsStringNullish(value any) string {
	if value == nil {
		return ""
	}
	return jsString(value)
}

// jsString mirrors JavaScript String(value).
func jsString(value any) string {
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
		return wire.FormatNumber(typed)
	case float32:
		return wire.FormatNumber(float64(typed))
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
	case bson.ObjectID:
		return typed.Hex()
	case time.Time:
		return wire.FormatISO(typed)
	default:
		return "[object Object]"
	}
}

// jsNumber mirrors JavaScript Number(value). NaN is returned for values that
// JavaScript would convert to NaN.
func jsNumber(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		return parseJSNumberString(typed)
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
	case bson.DateTime:
		return float64(typed.Time().UnixMilli())
	case time.Time:
		return float64(typed.UnixMilli())
	default:
		return math.NaN()
	}
}

func parseJSNumberString(raw string) float64 {
	text := wire.TrimSpace(raw)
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
		parsed, err := strconv.ParseUint(text[2:], 16, 64)
		if err != nil {
			return math.NaN()
		}
		return float64(parsed)
	}
	if strings.HasPrefix(text, "0b") || strings.HasPrefix(text, "0B") {
		parsed, err := strconv.ParseUint(text[2:], 2, 64)
		if err != nil {
			return math.NaN()
		}
		return float64(parsed)
	}
	if strings.HasPrefix(text, "0o") || strings.HasPrefix(text, "0O") {
		parsed, err := strconv.ParseUint(text[2:], 8, 64)
		if err != nil {
			return math.NaN()
		}
		return float64(parsed)
	}
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return math.NaN()
	}
	return parsed
}

func jsRound(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value + 0.5)
}

func numberField(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	value, ok := m[key]
	if !ok || value == nil {
		return 0
	}
	number := jsNumber(value)
	if math.IsNaN(number) {
		return 0
	}
	return number
}

func floatField(m map[string]any, key string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	value, ok := m[key]
	if !ok || value == nil {
		return 0, false
	}
	number := jsNumber(value)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	value, ok := m[key]
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return jsString(value)
}

func mapField(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	value, ok := m[key]
	if !ok || value == nil {
		return nil
	}
	return toMap(value)
}

func toMap(value any) map[string]any {
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case bson.M:
		return map[string]any(typed)
	case bson.D:
		return map[string]any(doc.Map(typed))
	}
	return nil
}

func toArray(value any) []any {
	switch typed := value.(type) {
	case nil:
		return nil
	case []any:
		return typed
	case bson.A:
		return []any(typed)
	case []map[string]any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = typed[i]
		}
		return out
	case []string:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = typed[i]
		}
		return out
	default:
		value := reflect.ValueOf(value)
		if value.IsValid() && (value.Kind() == reflect.Slice || value.Kind() == reflect.Array) && value.Type().Elem().Kind() != reflect.Uint8 {
			out := make([]any, value.Len())
			for i := 0; i < value.Len(); i++ {
				out[i] = value.Index(i).Interface()
			}
			return out
		}
		return nil
	}
}

func defaultString(value, fallback string) string {
	if jsTruthy(value) {
		return jsString(value)
	}
	return fallback
}

func isSafeInteger(value float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return false
	}
	return math.Abs(value) <= 9007199254740991
}

func uuidV7(now time.Time) string {
	millis := now.UnixMilli()
	timestampHex := fmt.Sprintf("%012x", millis)
	if len(timestampHex) > 12 {
		timestampHex = timestampHex[len(timestampHex)-12:]
	}
	random1 := make([]byte, 5)
	random2 := make([]byte, 6)
	if _, err := rand.Read(random1); err != nil {
		seed := time.Now().UnixNano()
		for i := range random1 {
			random1[i] = byte(seed >> (8 * (i % 8)))
		}
	}
	if _, err := rand.Read(random2); err != nil {
		seed := time.Now().UnixNano() >> 3
		for i := range random2 {
			random2[i] = byte(seed >> (8 * (i % 8)))
		}
	}
	r1 := hex.EncodeToString(random1)
	r2 := hex.EncodeToString(random2)
	return timestampHex[0:8] + "-" + timestampHex[8:12] + "-7" + r1[0:3] + "-" + r1[3:7] + "-" + r2
}

func formatJSTimestamp(value any) string {
	ms, ok := parseDateMilliseconds(value)
	if !ok {
		return "unknown"
	}
	return wire.FormatISO(time.UnixMilli(int64(math.Trunc(ms))).UTC())
}

func parseDateMilliseconds(value any) (float64, bool) {
	switch typed := value.(type) {
	case time.Time:
		if typed.IsZero() {
			return 0, true
		}
		return float64(typed.UnixMilli()), true
	case *time.Time:
		if typed == nil {
			return 0, false
		}
		return float64(typed.UnixMilli()), true
	case bson.DateTime:
		return float64(typed.Time().UnixMilli()), true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return typed, true
	case float32:
		return parseDateMilliseconds(float64(typed))
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case string:
		trimmed := wire.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		layouts := []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05.000Z0700",
			"2006-01-02T15:04:05.999999999Z0700",
			"2006-01-02T15:04:05Z0700",
			"2006-01-02T15:04:05",
			"2006-01-02",
		}
		for _, layout := range layouts {
			if parsed, err := time.Parse(layout, trimmed); err == nil {
				return float64(parsed.UnixMilli()), true
			}
		}
		if parsed, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(parsed) {
			return parsed, true
		}
		return 0, false
	case nil:
		return 0, false
	default:
		return 0, false
	}
}

func timestampMillis(value any) float64 {
	ms, ok := parseDateMilliseconds(value)
	if !ok {
		return math.NaN()
	}
	return ms
}

func collapseWhitespace(value string) string {
	trimmed := wire.TrimSpace(value)
	var builder strings.Builder
	pendingSpace := false
	for _, r := range trimmed {
		if unicode.IsSpace(r) || r == '\ufeff' {
			if builder.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		if pendingSpace {
			builder.WriteByte(' ')
			pendingSpace = false
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

func stripAngleBrackets(value string) string {
	return strings.Map(func(r rune) rune {
		if r == '<' || r == '>' {
			return -1
		}
		return r
	}, value)
}

func limitRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= max {
		return value
	}
	runes := []rune(value)
	return string(runes[:max])
}

func validUTF8(value string) bool {
	return utf8.ValidString(value)
}

func escapeMongoRegex(value string) string {
	var builder strings.Builder
	for _, r := range value {
		switch r {
		case '\\', '.', '*', '+', '?', '^', '$', '{', '}', '(', ')', '|', '[', ']':
			builder.WriteByte('\\')
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

func boundFieldText(value string, max int) string {
	if max <= 0 {
		max = 256
	}
	value = stripAngleBrackets(value)
	return limitRunes(value, max)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func bytesTrimSpace(value []byte) []byte {
	return bytes.TrimSpace(value)
}
