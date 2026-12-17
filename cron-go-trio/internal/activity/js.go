// Package activity ports the stream activity outbox, its projections, the
// dashboard activity summaries and dashboard insights from dimabot bb6f4075.
package activity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Num encodes a JavaScript number the way js-bson does: int32 for safe
// integers inside the int32 range (never -0), otherwise a double.
func Num(v float64) any {
	if v == math.Trunc(v) && v >= math.MinInt32 && v <= math.MaxInt32 && !(v == 0 && math.Signbit(v)) {
		return int32(v)
	}
	return v
}

// Float reads a BSON number as JavaScript would see it. ok is false for
// anything that is not a number.
func Float(v any) (float64, bool) {
	switch x := v.(type) {
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	}
	return 0, false
}

var jsDecimal = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$`)

// JSNumber is Number(string): whitespace trimmed, empty is 0, decimal,
// Infinity and 0x/0o/0b integers; anything else is NaN.
func JSNumber(s string) float64 {
	t := strings.TrimFunc(s, jsSpace)
	switch t {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(t) > 2 && t[0] == '0' {
		base := 0
		switch t[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			n, err := strconv.ParseUint(t[2:], base, 64)
			if err != nil || strings.ContainsRune(t[2:], '_') {
				return math.NaN()
			}
			return float64(n)
		}
	}
	if !jsDecimal.MatchString(t) {
		return math.NaN()
	}
	n, err := strconv.ParseFloat(t, 64)
	if err != nil && !strings.Contains(err.Error(), "range") {
		return math.NaN()
	}
	return n
}

func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// JSMax is Math.max for two values, propagating NaN.
func JSMax(a, b float64) float64 {
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.NaN()
	}
	return math.Max(a, b)
}

// EnvNumber is Number(process.env[key] || fallback).
func EnvNumber(raw string, fallback float64) float64 {
	if raw == "" {
		return fallback
	}
	return JSNumber(raw)
}

// Truthy mirrors JavaScript truthiness for decoded BSON/JSON values.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case bson.Null, bson.Undefined:
		return false
	}
	if n, ok := Float(v); ok {
		return n != 0 && !math.IsNaN(n)
	}
	return true
}

// JSString is String(v) for the scalar values stored in provider payloads.
func JSString(v any) string {
	switch x := v.(type) {
	case nil:
		return "undefined"
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case bson.ObjectID:
		return x.Hex()
	case bson.Null:
		return "null"
	case time.Time:
		return x.UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)")
	case bson.M, map[string]any:
		return "[object Object]"
	case bson.A:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				if _, null := e.(bson.Null); !null {
					parts[i] = JSString(e)
				}
			}
		}
		return strings.Join(parts, ",")
	}
	if n, ok := Float(v); ok {
		return NumberString(n)
	}
	return fmt.Sprint(v)
}

// Or is String(v || fallback): a falsy value yields the fallback.
func Or(v any, fallback string) string {
	if Truthy(v) {
		return JSString(v)
	}
	return fallback
}

// NumberString formats a float like JavaScript's Number#toString for the
// values these projections produce.
func NumberString(n float64) string {
	switch {
	case math.IsNaN(n):
		return "NaN"
	case math.IsInf(n, 1):
		return "Infinity"
	case math.IsInf(n, -1):
		return "-Infinity"
	case n == 0:
		return "0"
	}
	abs := math.Abs(n)
	if abs >= 1e21 || abs < 1e-6 {
		s := strconv.FormatFloat(n, 'e', -1, 64)
		mantissa, exp, _ := strings.Cut(s, "e")
		if exp[0] == '+' {
			return mantissa + "e+" + strings.TrimLeft(exp[1:], "0")
		}
		return mantissa + "e-" + strings.TrimLeft(exp[1:], "0")
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// Bounded cuts a valid UTF-8 string to at most limit code points. Invalid
// bytes are replaced first so stored labels stay valid UTF-8.
func Bounded(s string, limit int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

// ISO is Date#toISOString (millisecond precision, UTC).
func ISO(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// Millis truncates to the millisecond precision of a JavaScript Date.
func Millis(t time.Time) time.Time { return time.UnixMilli(t.UnixMilli()).UTC() }

// ParseDate is new Date(string) for ISO 8601 inputs; ok is false when invalid.
func ParseDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02", "2006-01", "2006"} {
		// Offset-free date-times are local time in JavaScript; the cron
		// containers run in UTC, which time.Parse assumes as well.
		if t, err := time.Parse(layout, s); err == nil {
			return Millis(t), true
		}
	}
	return time.Time{}, false
}

// Hash is sha256(JSON.stringify(values)) for strings and finite numbers.
func Hash(values ...any) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, v := range values {
		if i > 0 {
			b.WriteByte(',')
		}
		switch x := v.(type) {
		case string:
			writeJSONString(&b, x)
		case int:
			b.WriteString(strconv.Itoa(x))
		case float64:
			if math.IsNaN(x) || math.IsInf(x, 0) {
				b.WriteString("null")
			} else {
				b.WriteString(NumberString(x))
			}
		case nil:
			b.WriteString("null")
		default:
			writeJSONString(&b, JSString(x))
		}
	}
	b.WriteByte(']')
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// writeJSONString follows JSON.stringify: only quotes, backslashes and C0
// controls are escaped; U+2028/U+2029 and non-ASCII stay raw UTF-8.
func writeJSONString(b *strings.Builder, s string) {
	const hexDigits = "0123456789abcdef"
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hexDigits[r>>4])
				b.WriteByte(hexDigits[r&0xf])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// DuplicateKey reports a Mongo E11000 error or a bulk write made only of them.
func DuplicateKey(err error) bool { return isDuplicate(err) }
