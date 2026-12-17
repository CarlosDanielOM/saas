package usage

import (
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// The TypeScript source relies on JavaScript coercion in many places. These
// helpers reproduce that coercion on native UTF-8 strings. Text limits count
// code points, never UTF-16 units (owner rule for the Go port).

const dayMS = int64(86_400_000)

var errTypeError = errors.New("malformed value")

// jsLower is String.prototype.toLowerCase, including the one special casing
// rule that changes whether the result is ASCII (U+0130).
func jsLower(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == 0x130 {
			b.WriteString("i\u0307")
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

// safeToken matches /^[a-zA-Z0-9_.:/-]+$/.
func safeToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || isASCIIDigit(c) || c == '_' || c == '.' || c == ':' || c == '/' || c == '-') {
			return false
		}
	}
	return true
}

// idToken matches /^[a-zA-Z0-9_-]+$/.
func idToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || isASCIIDigit(c) || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// numberOf converts the numeric Go and BSON values this package reads.
func numberOf(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

// jsToNumber is Number(value) for a decoded JSON value; present=false is undefined.
func jsToNumber(v any, present bool) float64 {
	if !present {
		return math.NaN()
	}
	if array, ok := v.([]any); ok {
		return doc.StringToNumber(jsToString(array))
	}
	return doc.Number(v)
}

// jsToString is String(value) for a decoded JSON or BSON value.
func jsToString(v any) string {
	if n, ok := numberOf(v); ok {
		return doc.FormatNumber(n)
	}
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			if item != nil {
				parts[i] = jsToString(item)
			}
		}
		return strings.Join(parts, ",")
	case bson.A:
		return jsToString([]any(x))
	case time.Time:
		return x.UTC().Format(time.RFC1123)
	}
	return "[object Object]"
}

// jsTruthy is Boolean(value); present=false is undefined.
func jsTruthy(v any, present bool) bool {
	return present && doc.Truthy(v)
}

// jsRound is Math.round: halves round toward +Infinity.
func jsRound(x float64) float64 {
	if !doc.IsFinite(x) {
		return x
	}
	r := math.Floor(x)
	if x-r >= 0.5 {
		r++
	}
	return r
}

func rounded(value float64, places int) float64 {
	multiplier := math.Pow(10, float64(places))
	return jsRound(value*multiplier) / multiplier
}

// --- Dates -----------------------------------------------------------------

const maxTimeMS = 8.64e15

func msTime(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

// ISO is Date.prototype.toISOString.
func ISO(t time.Time) string { return doc.ISOTime(t) }

// dayLabel is toISOString().slice(0, 10).
func dayLabel(t time.Time) string {
	s := ISO(t)
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

// utcDayStart is new Date(iso.slice(0, 10) + 'T00:00:00.000Z').
func utcDayStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func digitsAt(s string, i, n int) (int, bool) {
	if i+n > len(s) {
		return 0, false
	}
	v := 0
	for j := i; j < i+n; j++ {
		if !isASCIIDigit(s[j]) {
			return 0, false
		}
		v = v*10 + int(s[j]-'0')
	}
	return v, true
}

// ParseDate is new Date(string) for the ECMAScript date-time string format
// (with V8's acceptance of extra fraction digits and a space separator).
// Other legacy formats are rejected (an invalid date).
func ParseDate(raw string) (time.Time, bool) {
	s := raw
	i := 0
	year, ok := 0, false
	switch {
	case len(s) > 0 && (s[0] == '+' || s[0] == '-'):
		year, ok = digitsAt(s, 1, 6)
		if !ok || (s[0] == '-' && year == 0) {
			return time.Time{}, false
		}
		if s[0] == '-' {
			year = -year
		}
		i = 7
	default:
		year, ok = digitsAt(s, 0, 4)
		if !ok {
			return time.Time{}, false
		}
		i = 4
	}
	month, day := 1, 1
	if i < len(s) && s[i] == '-' {
		if month, ok = digitsAt(s, i+1, 2); !ok || month < 1 || month > 12 {
			return time.Time{}, false
		}
		i += 3
		if i < len(s) && s[i] == '-' {
			if day, ok = digitsAt(s, i+1, 2); !ok || day < 1 || day > 31 {
				return time.Time{}, false
			}
			i += 3
		}
	}
	loc := time.UTC
	hour, minute, second, ms := 0, 0, 0, 0
	if i < len(s) && (s[i] == 'T' || s[i] == ' ') {
		if hour, ok = digitsAt(s, i+1, 2); !ok || i+3 >= len(s) || s[i+3] != ':' {
			return time.Time{}, false
		}
		if minute, ok = digitsAt(s, i+4, 2); !ok || hour > 24 || minute > 59 {
			return time.Time{}, false
		}
		i += 6
		if i < len(s) && s[i] == ':' {
			if second, ok = digitsAt(s, i+1, 2); !ok || second > 59 {
				return time.Time{}, false
			}
			i += 3
			if i < len(s) && (s[i] == '.' || s[i] == ',') {
				j := i + 1
				scale := 100
				for j < len(s) && isASCIIDigit(s[j]) {
					ms += int(s[j]-'0') * scale
					scale /= 10
					j++
				}
				if j == i+1 {
					return time.Time{}, false
				}
				i = j
			}
		}
		if hour == 24 && (minute != 0 || second != 0 || ms != 0) {
			return time.Time{}, false
		}
		loc = time.Local // a date-time without an offset is local time
		if i < len(s) {
			switch s[i] {
			case 'Z':
				loc = time.UTC
				i++
			case '+', '-':
				oh, ok1 := digitsAt(s, i+1, 2)
				if !ok1 || i+3 >= len(s) || s[i+3] != ':' {
					return time.Time{}, false
				}
				om, ok2 := digitsAt(s, i+4, 2)
				if !ok2 || oh > 23 || om > 59 {
					return time.Time{}, false
				}
				offset := oh*3600 + om*60
				if s[i] == '-' {
					offset = -offset
				}
				loc = time.FixedZone("", offset)
				i += 6
			}
		}
	}
	if i != len(s) {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, hour, minute, second, ms*1_000_000, loc)
	if math.Abs(float64(t.UnixMilli())) > maxTimeMS {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// dateFromValue is new Date(value) for a decoded JSON value.
func dateFromValue(v any, present bool) (time.Time, bool) {
	if !present {
		return time.Time{}, false
	}
	if n, ok := numberOf(v); ok {
		if !doc.IsFinite(n) || math.Abs(n) > maxTimeMS {
			return time.Time{}, false
		}
		return msTime(int64(math.Trunc(n))), true
	}
	switch x := v.(type) {
	case nil:
		return msTime(0), true
	case bool:
		if x {
			return msTime(1), true
		}
		return msTime(0), true
	case string:
		return ParseDate(x)
	case time.Time:
		return doc.JSTime(x), true
	case bson.DateTime:
		return doc.JSTime(x.Time()), true
	case []any:
		return ParseDate(jsToString(x))
	}
	return time.Time{}, false
}

// --- Collation -------------------------------------------------------------

// asciiCollation approximates ICU root collation (String.prototype.localeCompare)
// for ASCII: punctuation in DUCET order, then digits, then letters with case
// as a tertiary difference.
const collationPunctuation = "_-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$"

func collationKey(r rune) (primary int, tertiary int) {
	switch {
	case r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == ' ':
		return 1 + int(r), 0
	case r < utf8.RuneSelf && strings.ContainsRune(collationPunctuation, r):
		return 100 + strings.IndexRune(collationPunctuation, r), 0
	case r >= '0' && r <= '9':
		return 200 + int(r-'0'), 0
	case r >= 'a' && r <= 'z':
		return 300 + int(r-'a'), 0
	case r >= 'A' && r <= 'Z':
		return 300 + int(r-'A'), 1
	}
	return 1000 + int(r), 0
}

// localeCompare returns a negative, zero or positive number.
func localeCompare(a, b string) int {
	ar, br := []rune(a), []rune(b)
	tertiary := 0
	for i := 0; i < len(ar) && i < len(br); i++ {
		ap, at := collationKey(ar[i])
		bp, bt := collationKey(br[i])
		if ap != bp {
			return ap - bp
		}
		if tertiary == 0 && at != bt {
			tertiary = at - bt
		}
	}
	if len(ar) != len(br) {
		return len(ar) - len(br)
	}
	return tertiary
}
