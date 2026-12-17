// Package ast is the DomDimaBot command-language engine: tokenizer, parser,
// evaluator, renderer, references, provenance, timers and delivery. See AST.md.
package ast

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"dimacron/internal/doc"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// Value is any value the language passes around. The dynamic types are:
// nil (undefined), Null, string, bool, float64 (other Go numbers are
// accepted), []string, []Value and Object. Handlers may return any of them.
type Value = any

// Undefined is the absent value (TS undefined).
var Undefined Value

// Null is a decoded JSON null.
type Null struct{}

// Object is a decoded JSON object kept as compact JSON text.
type Object struct{ JSON string }

// Text converts like TS String(value ?? ""): undefined and null become empty.
func Text(v Value) string {
	switch v.(type) {
	case nil, Null, *Null:
		return ""
	}
	return JSString(v)
}

// JSString converts like TS String(value).
func JSString(v Value) string {
	switch x := v.(type) {
	case nil:
		return "undefined"
	case Null, *Null:
		return "null"
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case []string:
		return strings.Join(x, ",")
	case []Value:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = Text(item)
		}
		return strings.Join(parts, ",")
	case Object, *Object:
		return "[object Object]"
	case error:
		return x.Error()
	case fmt.Stringer:
		return x.String()
	}
	if f, ok := asFloat(v); ok {
		return FormatNumber(f)
	}
	return fmt.Sprint(v)
}

// JoinArgs joins like Array.prototype.join: undefined and null become "".
func JoinArgs(args []Value, sep string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = Text(a)
	}
	return strings.Join(parts, sep)
}

func asFloat(v Value) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	}
	return 0, false
}

// FormatNumber formats a float64 exactly like JS Number.prototype.toString().
func FormatNumber(f float64) string { return doc.FormatNumber(f) }

// IsSpace reports JavaScript whitespace and line terminators.
func IsSpace(r rune) bool { return doc.IsJSSpace(r) }

// Trim removes leading and trailing JS whitespace.
func Trim(s string) string { return doc.TrimSpace(s) }

// Lower is full Unicode lower-casing (TS toLowerCase).
func Lower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return cases.Lower(language.Und).String(s)
		}
	}
	return strings.ToLower(s)
}

// SplitSpace splits like s.split(/\s+/).filter(Boolean).
func SplitSpace(s string) []string {
	return strings.FieldsFunc(s, IsSpace)
}

// ParseFloat is JS parseFloat: the longest decimal prefix after leading
// whitespace, NaN when there is none.
func ParseFloat(s string) float64 {
	s = strings.TrimLeftFunc(s, IsSpace)
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	if strings.HasPrefix(s[i:], "Infinity") {
		if s[0] == '-' {
			return math.Inf(-1)
		}
		return math.Inf(1)
	}
	digits := 0
	for i < len(s) && isDigit(s[i]) {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		j := i + 1
		frac := 0
		for j < len(s) && isDigit(s[j]) {
			j++
			frac++
		}
		if digits > 0 || frac > 0 {
			i = j
			digits += frac
		}
	}
	if digits == 0 {
		return math.NaN()
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		k := j
		for k < len(s) && isDigit(s[k]) {
			k++
		}
		if k > j {
			i = k
		}
	}
	return parseDecimal(s[:i])
}

func parseDecimal(text string) float64 {
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f
		}
		return math.NaN()
	}
	return f
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// StringToNumber is JS Number(string).
func StringToNumber(s string) float64 { return doc.StringToNumber(s) }

// ToNumber is JS Number(value).
func ToNumber(v Value) float64 {
	switch x := v.(type) {
	case nil:
		return math.NaN()
	case Null, *Null:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		return StringToNumber(x)
	case Object, *Object:
		return math.NaN()
	}
	if f, ok := asFloat(v); ok {
		return f
	}
	return StringToNumber(JSString(v))
}

// toNumberSafe mirrors the evaluator's toNumberSafe: finite numbers pass,
// everything else goes through parseFloat with 0 for non-finite results.
func toNumberSafe(v Value) float64 {
	if f, ok := asFloat(v); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f
	}
	s := Trim(Text(v))
	if s == "" || s == "null" || s == "undefined" {
		return 0
	}
	f := ParseFloat(s)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// IsTruthy is the language truthiness used by ternaries and loop conditions.
func IsTruthy(v Value) bool {
	switch x := v.(type) {
	case nil, Null, *Null:
		return false
	case bool:
		return x
	}
	if f, ok := asFloat(v); ok {
		if f == 1 {
			return true
		}
		if f == 0 {
			return false
		}
	}
	s := Trim(Lower(JSString(v)))
	switch s {
	case "true", "1":
		return true
	case "false", "0", "":
		return false
	}
	return true
}

// jsRound rounds ties toward positive infinity and preserves negative zero.
// Splitting the fraction avoids rounding the float just below 0.5 up to 1.
func jsRound(x float64) float64 {
	whole, fraction := math.Modf(x)
	switch {
	case fraction >= 0.5:
		return whole + 1
	case fraction < -0.5:
		return whole - 1
	default:
		return whole
	}
}

func isInteger(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f)
}

// parseIntPrefix is parseInt(s, 10) on an already trimmed string. ok is
// false for NaN. Values beyond the int range saturate.
func parseIntPrefix(s string) (int, bool) {
	s = strings.TrimLeftFunc(s, IsSpace)
	neg := false
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	n := 0
	saturated := false
	for i < len(s) && isDigit(s[i]) {
		if !saturated {
			n = n*10 + int(s[i]-'0')
			if n > math.MaxInt32 {
				saturated = true
				n = math.MaxInt32
			}
		}
		i++
	}
	if i == start {
		return 0, false
	}
	if neg {
		n = -n
	}
	return n, true
}

// resolveArrayIndex resolves an index value against a length, supporting
// negative indexes. It returns -1 when invalid or out of range.
func resolveArrayIndex(v Value, length int) int {
	var idx int
	if f, ok := asFloat(v); ok {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return -1
		}
		t := math.Trunc(f)
		if t > math.MaxInt32 || t < -math.MaxInt32 {
			return -1
		}
		idx = int(t)
	} else {
		n, ok := parseIntPrefix(Trim(JSString(v)))
		if !ok {
			return -1
		}
		idx = n
	}
	if idx < 0 {
		idx = length + idx
	}
	if idx >= 0 && idx < length {
		return idx
	}
	return -1
}

// runeLen is the native character count used wherever TS used .length.
func runeLen(s string) int { return utf8.RuneCountInString(s) }

// clipRunes keeps at most n runes.
func clipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isWordByte(b byte) bool {
	return b == '_' || isDigit(b) || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isLetterOrUnderscore(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isIdentifier matches ^[a-zA-Z_][a-zA-Z0-9_]*$.
func isIdentifier(s string) bool {
	if s == "" || !isLetterOrUnderscore(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isWordByte(s[i]) {
			return false
		}
	}
	return true
}

// isLogin matches ^[a-zA-Z0-9_]{min,max}$ in bytes.
func isLogin(s string, min, max int) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isWordByte(s[i]) {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

func containsSpace(s string) bool {
	return strings.IndexFunc(s, IsSpace) >= 0
}
