package timers

import (
	"math"
	"strconv"
	"strings"

	"dimacron/internal/wire"
)

// TrimJSWhitespace mirrors String.prototype.trim's whitespace handling.
func TrimJSWhitespace(value string) string {
	return wire.TrimSpace(value)
}

// Truthy mirrors JavaScript truthiness for decoded JSON values.
func Truthy(value any) bool {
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
	default:
		return true
	}
}

// ToJSNumber mirrors Number(value) for JSON-decoded scalar values.
func ToJSNumber(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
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
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		return ParseJSNumberString(typed)
	default:
		return math.NaN()
	}
}

// ParseJSNumberString mirrors Number(string) for configuration and timer
// fields. Invalid input returns NaN; non-finite input is returned as-is so
// callers can apply their own finite fallback.
func ParseJSNumberString(text string) float64 {
	s := TrimJSWhitespace(text)
	if s == "" {
		return 0
	}
	if s == "Infinity" || s == "+Infinity" {
		return math.Inf(1)
	}
	if s == "-Infinity" {
		return math.Inf(-1)
	}
	if strings.ContainsAny(s, "_") {
		return math.NaN()
	}
	lower := strings.ToLower(s)
	if lower == "inf" || lower == "+inf" || lower == "-inf" {
		return math.NaN()
	}
	if len(s) > 2 && s[0] == '0' {
		var base int
		switch lower[1] {
		case 'x':
			base = 16
		case 'b':
			base = 2
		case 'o':
			base = 8
		}
		if base != 0 {
			digits := s[2:]
			if !validRadixDigits(digits, base) {
				return math.NaN()
			}
			value, err := strconv.ParseUint(digits, base, 64)
			if err != nil {
				accumulated := 0.0
				for i := 0; i < len(digits); i++ {
					accumulated = accumulated*float64(base) + float64(radixDigit(digits[i]))
				}
				return accumulated
			}
			return float64(value)
		}
	}
	if strings.HasPrefix(lower, "0x") || strings.HasPrefix(lower, "0b") || strings.HasPrefix(lower, "0o") ||
		strings.HasPrefix(lower, "-0x") || strings.HasPrefix(lower, "-0b") || strings.HasPrefix(lower, "-0o") {
		return math.NaN()
	}
	clean := s
	if strings.HasPrefix(clean, "+") {
		clean = clean[1:]
	}
	value, err := strconv.ParseFloat(clean, 64)
	if err != nil {
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			rangeValue, _ := strconv.ParseFloat(clean, 64)
			return rangeValue
		}
		return math.NaN()
	}
	return value
}

func radixDigit(ch byte) int {
	switch {
	case ch >= '0' && ch <= '9':
		return int(ch - '0')
	case ch >= 'a' && ch <= 'f':
		return int(ch-'a') + 10
	case ch >= 'A' && ch <= 'F':
		return int(ch-'A') + 10
	default:
		return -1
	}
}

func validRadixDigits(text string, base int) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		digit := radixDigit(text[i])
		if digit < 0 || digit >= base {
			return false
		}
	}
	return true
}

// FormatJSNumber renders a finite number like JavaScript Number#toString for
// the integer and timing values used by timers.
func FormatJSNumber(value float64) string {
	return wire.FormatNumber(value)
}

// StringifyValue mirrors String(value) for decoded JSON values, including the
// distinction between a missing property ("undefined") and null ("null").
func StringifyValue(value any, present bool) string {
	if !present {
		return "undefined"
	}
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
		return FormatJSNumber(typed)
	case float32:
		return FormatJSNumber(float64(typed))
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
	case []any:
		parts := make([]string, len(typed))
		for i, item := range typed {
			if item == nil {
				parts[i] = ""
			} else {
				parts[i] = StringifyValue(item, true)
			}
		}
		return strings.Join(parts, ",")
	default:
		return "[object Object]"
	}
}

// ParseIntPrefix mirrors Number.parseInt(value, 10): it trims leading
// JavaScript whitespace, accepts an optional sign and decimal digits, stops at
// the first non-digit and returns NaN when there are no digits.
func ParseIntPrefix(raw string) float64 {
	s := TrimJSWhitespace(raw)
	if s == "" {
		return math.NaN()
	}
	index := 0
	sign := 1.0
	if s[0] == '+' || s[0] == '-' {
		if s[0] == '-' {
			sign = -1
		}
		index++
	}
	start := index
	for index < len(s) && s[index] >= '0' && s[index] <= '9' {
		index++
	}
	if index == start {
		return math.NaN()
	}
	digits := s[start:index]
	value, err := strconv.ParseFloat(digits, 64)
	if err != nil {
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			rangeValue, _ := strconv.ParseFloat(digits, 64)
			return sign * rangeValue
		}
		return math.NaN()
	}
	return sign * value
}
