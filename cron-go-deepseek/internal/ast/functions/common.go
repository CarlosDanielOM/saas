package functions

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// logAstError records one baseline console/logger error without logging
// payloads, query strings or secrets. It is a no-op when the environment has no
// logger (for example isolated unit tests of pure handlers).
func logAstError(ctx context.Context, env *platform.Env, level, worker, message string, fields map[string]any) {
	if env == nil || env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = env.Log.Log(ctx, level, worker, message, fields, platform.LogOptions{})
}

// ValueString converts an evaluator value the way the TypeScript baseline
// `String(value ?? ”)` does. Nil values become an empty string. Arrays join
// their elements with commas, matching JavaScript's Array#toString.
func ValueString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case []byte:
		return string(v)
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
		return formatFloat(float64(v))
	case float64:
		return formatFloat(v)
	case fmt.Stringer:
		return v.String()
	case []string:
		parts := make([]string, len(v))
		copy(parts, v)
		return strings.Join(parts, ",")
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = ValueString(item)
		}
		return strings.Join(parts, ",")
	case []int:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = strconv.Itoa(item)
		}
		return strings.Join(parts, ",")
	case map[string]any:
		return "[object Object]"
	default:
		return fmt.Sprint(v)
	}
}

// formatFloat mirrors the common JavaScript Number#toString cases (finite
// integers without a trailing .0, -0 as "0", Infinity/NaN labels).
func formatFloat(v float64) string {
	return wire.FormatNumber(v)
}

// JoinArgs mirrors args.slice(from).map(arg => String(arg ?? "")).join(" ").
func JoinArgs(args []any, from int) string {
	if from < 0 {
		from = len(args) + from
	}
	if from < 0 {
		from = 0
	}
	if from >= len(args) {
		return ""
	}
	parts := make([]string, 0, len(args)-from)
	for _, arg := range args[from:] {
		parts = append(parts, ValueString(arg))
	}
	return strings.Join(parts, " ")
}

// Arg returns args[index] or nil when the index is out of range.
func Arg(args []any, index int) any {
	if index < 0 || index >= len(args) {
		return nil
	}
	return args[index]
}

// Truthy mirrors JavaScript truthiness for values crossing the evaluator.
func Truthy(value any) bool {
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
	default:
		return true
	}
}

// FirstTruthy returns the first JavaScript-truthy value, or fallback when none
// is truthy.
func FirstTruthy(values []any, fallback any) any {
	for _, value := range values {
		if Truthy(value) {
			return value
		}
	}
	return fallback
}

// IsNumericArg matches the baseline `/^-?\d+$/` test on a trimmed argument.
func IsNumericArg(value any) bool {
	text := strings.TrimSpace(ValueString(value))
	if text == "" {
		return false
	}
	start := 0
	if text[0] == '-' {
		start = 1
	}
	if start == len(text) {
		return false
	}
	for i := start; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

// ParseIntPrefix mirrors JavaScript parseInt(text, 10), including leading
// whitespace, optional sign, stopping at the first non-digit and returning
// false for NaN (no digits). Oversized values saturate at int64 bounds.
func ParseIntPrefix(text string) (int64, bool) {
	s := strings.TrimLeftFunc(text, unicode.IsSpace)
	if s == "" {
		return 0, false
	}
	negative := false
	switch s[0] {
	case '+':
		s = s[1:]
	case '-':
		negative = true
		s = s[1:]
	}
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	digits := s[:end]
	var value uint64
	overflow := false
	for i := 0; i < len(digits); i++ {
		digit := uint64(digits[i] - '0')
		if value > (math.MaxUint64-digit)/10 {
			overflow = true
			break
		}
		value = value*10 + digit
	}
	if negative {
		if overflow || value > uint64(math.MaxInt64)+1 {
			return math.MinInt64, true
		}
		if value == uint64(math.MaxInt64)+1 {
			return math.MinInt64, true
		}
		return -int64(value), true
	}
	if overflow || value > math.MaxInt64 {
		return math.MaxInt64, true
	}
	return int64(value), true
}

// ParseIntOrZero mirrors `parseInt(value, 10) || 0`.
func ParseIntOrZero(value any) int64 {
	parsed, ok := ParseIntPrefix(ValueString(value))
	if !ok || parsed == 0 {
		return 0
	}
	return parsed
}

// ResolveSliceIndex mirrors the string.functions.ts helper: an invalid index
// falls back; negative indexes wrap from the rune length; results clamp to
// [0, length].
func ResolveSliceIndex(raw string, length int, fallback int) int {
	idx, ok := ParseIntPrefix(strings.TrimSpace(raw))
	if !ok {
		return fallback
	}
	length64 := int64(length)
	if idx < 0 {
		idx = length64 + idx
	}
	if idx < 0 {
		return 0
	}
	if idx > length64 {
		return length
	}
	return int(idx)
}

// ParseJavascriptNumber mirrors Number(value) for the string/number/bool/nil
// values that reach delay. The second result is false when Number produces NaN.
func ParseJavascriptNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case nil:
		return 0, true
	case float64:
		if math.IsNaN(v) {
			return math.NaN(), false
		}
		return v, true
	case float32:
		f := float64(v)
		if math.IsNaN(f) {
			return math.NaN(), false
		}
		return f, true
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
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		return parseNumberString(v)
	default:
		return parseNumberString(ValueString(value))
	}
}

func parseNumberString(text string) (float64, bool) {
	s := strings.TrimSpace(text)
	if s == "" {
		return 0, true
	}
	if s == "Infinity" || s == "+Infinity" {
		return math.Inf(1), true
	}
	if s == "-Infinity" {
		return math.Inf(-1), true
	}
	// Go's ParseFloat accepts underscores and hex floats that JavaScript
	// Number does not; reject those forms explicitly.
	if strings.ContainsAny(s, "_") {
		return math.NaN(), false
	}
	lower := strings.ToLower(s)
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
				return math.NaN(), false
			}
			u, err := strconv.ParseUint(digits, base, 64)
			if err != nil {
				// Values beyond uint64 still represent finite (or infinite)
				// JavaScript numbers; accumulate in float64.
				f := 0.0
				for i := 0; i < len(digits); i++ {
					f = f*float64(base) + float64(radixDigit(digits[i]))
				}
				return f, true
			}
			return float64(u), true
		}
	}
	if strings.HasPrefix(lower, "0x") || strings.HasPrefix(lower, "0b") || strings.HasPrefix(lower, "0o") {
		return math.NaN(), false
	}
	clean := s
	if strings.HasPrefix(clean, "+") {
		clean = clean[1:]
	}
	if strings.HasPrefix(clean, "0x") || strings.HasPrefix(clean, "-0x") ||
		strings.HasPrefix(clean, "0b") || strings.HasPrefix(clean, "-0b") ||
		strings.HasPrefix(clean, "0o") || strings.HasPrefix(clean, "-0o") {
		return math.NaN(), false
	}
	v, err := strconv.ParseFloat(clean, 64)
	if err != nil {
		// Overflow yields ±Inf from ParseFloat with ErrRange; JavaScript
		// Number("1e999") is Infinity, which is finite-checked by callers.
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			rangeValue, _ := strconv.ParseFloat(clean, 64)
			return rangeValue, true
		}
		return math.NaN(), false
	}
	return v, true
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

// RoundMilliseconds mirrors Math.round(seconds * 1000): nearest millisecond
// with ties toward +Infinity.
func RoundMilliseconds(seconds float64) int64 {
	ms := seconds * 1000
	return int64(math.Floor(ms + 0.5))
}

// SanitizeAstInput mirrors user.functions.ts sanitizeInput for the argument
// values produced by the evaluator: literal $, % and * are backslash-escaped
// so a later render pass does not treat them as AST syntax. Non-string values
// use JavaScript `String(input || ”)` semantics.
func SanitizeAstInput(input any) string {
	text, isString := input.(string)
	if !isString {
		if !Truthy(input) {
			return ""
		}
		text = ValueString(input)
	}
	text = strings.ReplaceAll(text, "$", `\$`)
	text = strings.ReplaceAll(text, "%", `\%`)
	text = strings.ReplaceAll(text, "*", `\*`)
	return text
}

// RuneLength returns the native UTF-8 rune count used by `length` and `slice`.
func RuneLength(text string) int {
	return doc.RuneLen(text)
}

// jsonFieldString extracts one field from a decoded JSON object using the
// shared baseline conversion: missing or nil values become "", strings stay
// literal, and other values use String(value).
func jsonFieldString(source map[string]any, key string) string {
	if source == nil {
		return ""
	}
	value, exists := source[key]
	if !exists || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ValueString(value)
}

// asciiDigits reports whether text is a non-empty run of ASCII digits.
func asciiDigits(text string) bool {
	if text == "" {
		return false
	}
	for index := 0; index < len(text); index++ {
		if text[index] < '0' || text[index] > '9' {
			return false
		}
	}
	return true
}

// sharedReads returns the per-execution shared read cache, creating it lazily.
func sharedReads(ctx *ast.Context) map[string]any {
	if ctx == nil {
		return nil
	}
	if ctx.SharedReads == nil {
		ctx.SharedReads = make(map[string]any)
	}
	return ctx.SharedReads
}
