package interactions

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

const maxSafeInteger = int64(9007199254740991)

var (
	liveDigitsPattern      = regexp.MustCompile(`^[0-9]{1,15}$`)
	timestampPrefixPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T`)
)

// validateText mirrors text(value, max) from the baseline models. Limits are
// counted in Unicode code points (native Go runes), never UTF-16 code units.
func validateText(value any, max int, message string) (string, error) {
	text, ok := value.(string)
	if !ok || !utf8.ValidString(text) || wire.TrimSpace(text) == "" || doc.RuneLen(text) > max {
		return "", errors.New(message)
	}
	return text, nil
}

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

func validateTimestamp(value any, max int, textMessage, timeMessage string) (string, error) {
	text, err := validateText(value, max, textMessage)
	if err != nil {
		return "", err
	}
	if !timestampPrefixPattern.MatchString(text) {
		return "", errors.New(timeMessage)
	}
	if _, ok := parseJSTimeMs(text); !ok {
		return "", errors.New(timeMessage)
	}
	return text, nil
}

func safeInteger(value any) (int64, bool) {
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
		if typed < -maxSafeInteger || typed > maxSafeInteger {
			return 0, false
		}
		return typed, true
	case uint:
		if uint64(typed) > uint64(maxSafeInteger) {
			return 0, false
		}
		return int64(typed), true
	case uint8:
		return int64(typed), true
	case uint16:
		return int64(typed), true
	case uint32:
		return int64(typed), true
	case uint64:
		if typed > uint64(maxSafeInteger) {
			return 0, false
		}
		return int64(typed), true
	case float32:
		return finiteInteger(float64(typed))
	case float64:
		return finiteInteger(typed)
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		return finiteInteger(parsed)
	default:
		return 0, false
	}
}

func finiteInteger(value float64) (int64, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return 0, false
	}
	if value < -float64(maxSafeInteger) || value > float64(maxSafeInteger) {
		return 0, false
	}
	return int64(value), true
}

// countValue mirrors count(value) from interaction-model.ts: Number.isSafeInteger
// and non-negative. Strings are rejected.
func countValue(value any) (int64, error) {
	number, ok := safeInteger(value)
	if !ok || number < 0 {
		return 0, errors.New("Invalid interaction count")
	}
	return number, nil
}

// liveCountValue mirrors count(value) from live-events-model.ts: safe integers
// and 1-15 digit integer strings are accepted ("60" or 60).
func liveCountValue(value any) (int64, error) {
	if text, ok := value.(string); ok && liveDigitsPattern.MatchString(text) {
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil || parsed < 0 || parsed > maxSafeInteger {
			return 0, errors.New("Invalid live event count")
		}
		return parsed, nil
	}
	number, ok := safeInteger(value)
	if !ok || number < 0 {
		return 0, errors.New("Invalid live event count")
	}
	return number, nil
}

func optionalLiveCount(value any) (*int64, error) {
	if value == nil {
		return nil, nil
	}
	if text, ok := value.(string); ok && text == "" {
		return nil, nil
	}
	number, err := liveCountValue(value)
	if err != nil {
		return nil, err
	}
	return &number, nil
}

func optionalLiveTime(value any, textMessage, timeMessage string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	if text, ok := value.(string); ok && text == "" {
		return nil, nil
	}
	parsed, err := validateTimestamp(value, 40, textMessage, timeMessage)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

func flagValue(value any) bool {
	if flag, ok := value.(bool); ok {
		return flag
	}
	if text, ok := value.(string); ok {
		return text == "true"
	}
	return false
}

func arrayValue(value any) ([]any, bool) {
	if value == nil {
		return nil, false
	}
	items := doc.Array(value)
	if items == nil {
		return nil, false
	}
	return []any(items), true
}

func recordValue(value any) (map[string]any, bool) {
	record := doc.Map(value)
	if record == nil {
		return nil, false
	}
	return map[string]any(record), true
}

func liveList(value any) []any {
	if value == nil {
		return []any{}
	}
	if items, ok := arrayValue(value); ok {
		return items
	}
	return []any{value}
}

func jsStringValue(value any, exists bool) string {
	if !exists {
		return "undefined"
	}
	if value == nil {
		return "null"
	}
	switch typed := value.(type) {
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
		return strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case float64:
		if math.IsNaN(typed) {
			return "NaN"
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return ""
	}
}

func mapField(record map[string]any, key string) (any, bool) {
	if record == nil {
		return nil, false
	}
	value, ok := record[key]
	return value, ok
}
