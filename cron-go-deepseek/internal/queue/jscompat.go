package queue

import (
	"errors"
	"math"
	"math/big"
	"strconv"

	"dimacron/internal/wire"
)

// jsTrimSpace mirrors ECMAScript String.prototype.trim over native UTF-8.
func jsTrimSpace(value string) string {
	return wire.TrimSpace(value)
}

// jsNumber mirrors Number(string) for environment and data-string values:
// JS whitespace, Infinity, and 0x/0b/0o integer radix prefixes. Invalid input
// yields math.NaN instead of an error, matching JavaScript.
func jsNumber(value string) float64 {
	trimmed := jsTrimSpace(value)
	if trimmed == "" {
		return 0
	}
	switch trimmed {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(trimmed) >= 2 && trimmed[0] == '0' {
		switch trimmed[1] {
		case 'x', 'X':
			return parseJSRadixInteger(trimmed[2:], 16)
		case 'b', 'B':
			return parseJSRadixInteger(trimmed[2:], 2)
		case 'o', 'O':
			return parseJSRadixInteger(trimmed[2:], 8)
		}
	}
	if !isJSDecimalNumber(trimmed) {
		return math.NaN()
	}
	parsed, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return parsed
		}
		return math.NaN()
	}
	return parsed
}

func isJSDecimalNumber(value string) bool {
	i := 0
	if value[i] == '+' || value[i] == '-' {
		i++
	}
	digits := 0
	for i < len(value) && value[i] >= '0' && value[i] <= '9' {
		i++
		digits++
	}
	if i < len(value) && value[i] == '.' {
		i++
		for i < len(value) && value[i] >= '0' && value[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(value) && (value[i] == 'e' || value[i] == 'E') {
		i++
		if i < len(value) && (value[i] == '+' || value[i] == '-') {
			i++
		}
		expDigits := 0
		for i < len(value) && value[i] >= '0' && value[i] <= '9' {
			i++
			expDigits++
		}
		if expDigits == 0 {
			return false
		}
	}
	return i == len(value)
}

func parseJSRadixInteger(digits string, base int) float64 {
	if digits == "" {
		return math.NaN()
	}
	for i := 0; i < len(digits); i++ {
		if digitValue(digits[i]) >= base {
			return math.NaN()
		}
	}
	n, ok := new(big.Int).SetString(digits, base)
	if !ok {
		return math.NaN()
	}
	f := new(big.Float).SetPrec(53)
	f.SetInt(n)
	out, _ := f.Float64()
	return out
}

func digitValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	default:
		return 99
	}
}
