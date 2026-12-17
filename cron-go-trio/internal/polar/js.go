package polar

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// This file holds the few JavaScript semantics the TypeScript source relies on:
// JSON.stringify bytes, optional chaining over provider JSON, Date parsing,
// URLSearchParams and encodeURIComponent. All text stays native UTF-8.

// Value is a decoded JSON value that keeps JavaScript's difference between an
// absent property (Present false), null (Present true, V nil) and a value.
type Value struct {
	Present bool
	V       any
}

func (v *Value) UnmarshalJSON(b []byte) error {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*v = Value{Present: true, V: raw}
	return nil
}

// Of wraps an in-memory value as present.
func Of(v any) Value { return Value{Present: true, V: v} }

// Get is optional chaining: a property of anything but an object is undefined.
func (v Value) Get(key string) Value {
	if m, ok := v.V.(map[string]any); ok {
		if x, ok := m[key]; ok {
			return Value{Present: true, V: x}
		}
	}
	return Value{}
}

func (v Value) Str() (string, bool) { s, ok := v.V.(string); return s, ok && v.Present }

// String returns the string or "" for anything else.
func (v Value) String() string { s, _ := v.Str(); return s }

func (v Value) Num() (float64, bool) { n, ok := v.V.(float64); return n, ok && v.Present }

func (v Value) Array() ([]any, bool) { a, ok := v.V.([]any); return a, ok && v.Present }

// Is is strict equality with a string.
func (v Value) Is(s string) bool { x, ok := v.Str(); return ok && x == s }

// IsNum is strict equality with a number (NaN never matches).
func (v Value) IsNum(n float64) bool { x, ok := v.Num(); return ok && x == n }

func (v Value) IsTrue() bool { b, ok := v.V.(bool); return v.Present && ok && b }

func (v Value) Null() bool { return v.Present && v.V == nil }

// Truthy follows JavaScript ToBoolean.
func (v Value) Truthy() bool {
	if !v.Present {
		return false
	}
	switch x := v.V.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}

// Number follows JavaScript ToNumber for JSON values (arrays and objects are NaN).
func (v Value) Number() float64 {
	if !v.Present {
		return math.NaN()
	}
	switch x := v.V.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case string:
		s := Trim(x)
		if s == "" {
			return 0
		}
		switch s {
		case "Infinity", "+Infinity":
			return math.Inf(1)
		case "-Infinity":
			return math.Inf(-1)
		}
		if strings.ContainsAny(s, "_xXpPiInN") {
			return math.NaN()
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return n
		}
	}
	return math.NaN()
}

// SafeInteger is Number.isSafeInteger.
func (v Value) SafeInteger() bool {
	n, ok := v.Num()
	return ok && n == math.Trunc(n) && math.Abs(n) <= 9007199254740991
}

// --- JSON.stringify ------------------------------------------------------

// Field is one ordered member of an Object. Undefined members are omitted.
type Field struct {
	Key   string
	Value any
}

// Undefined marks a member JSON.stringify drops.
type undefined struct{}

var Undefined any = undefined{}

// Object preserves JavaScript property insertion order when stringified.
type Object []Field

func (o Object) MarshalJSON() ([]byte, error) { return Stringify(o) }

// Stringify encodes like JSON.stringify: insertion order, no HTML escaping,
// U+2028/U+2029 literal, JavaScript number text, undefined members omitted.
func Stringify(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := write(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func write(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case undefined:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		Quote(b, x)
	case float64:
		b.WriteString(NumberText(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case int32:
		b.WriteString(strconv.FormatInt(int64(x), 10))
	case int64:
		b.WriteString(NumberText(float64(x)))
	case Object:
		b.WriteByte('{')
		first := true
		for _, f := range x {
			if _, skip := f.Value.(undefined); skip {
				continue
			}
			if !first {
				b.WriteByte(',')
			}
			first = false
			Quote(b, f.Key)
			b.WriteByte(':')
			if err := write(b, f.Value); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := write(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case []string:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			Quote(b, e)
		}
		b.WriteByte(']')
	default:
		raw, err := json.Marshal(x)
		if err != nil {
			return err
		}
		b.Write(raw)
	}
	return nil
}

// Quote writes a JSON string exactly as JSON.stringify does. Invalid UTF-8
// cannot occur in JavaScript strings; it is replaced with U+FFFD.
func Quote(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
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
				b.WriteByte(hex[r>>4])
				b.WriteByte(hex[r&15])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// NumberText is Number.prototype.toString for finite values; JSON.stringify
// writes non-finite numbers as null.
func NumberText(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	if f == 0 {
		return "0"
	}
	a := math.Abs(f)
	if a >= 1e21 || a < 1e-6 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		mant, exp, _ := strings.Cut(s, "e")
		sign := exp[:1]
		exp = strings.TrimLeft(exp[1:], "0")
		if exp == "" {
			exp = "0"
		}
		return mant + "e" + sign + exp
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// --- Dates ---------------------------------------------------------------

const isoLayout = "2006-01-02T15:04:05.000Z"

// ISO is Date.prototype.toISOString for years 0..9999.
func ISO(t time.Time) string { return t.UTC().Format(isoLayout) }

// Millis truncates to the millisecond precision of JavaScript and BSON dates.
func Millis(t time.Time) time.Time { return time.UnixMilli(t.UnixMilli()).UTC() }

var dateLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02"}

// ParseDate covers the ISO forms Date.parse accepts from providers. Date-only
// forms are UTC and local date-times use the process zone, as in JavaScript.
// Extra fractional digits are truncated to milliseconds like V8.
func ParseDate(s string) (time.Time, bool) {
	for i, layout := range dateLayouts {
		var t time.Time
		var err error
		if i == 1 || i == 3 {
			t, err = time.ParseInLocation(layout, s, time.Local)
		} else {
			t, err = time.Parse(layout, s)
		}
		if err == nil {
			return Millis(t), true
		}
	}
	return time.Time{}, false
}

// --- Strings -------------------------------------------------------------

func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0xfeff, 0x2028, 0x2029:
		return true
	}
	return unicode.Is(unicode.Zs, r)
}

// Trim is String.prototype.trim (no U+0085, which JavaScript keeps).
func Trim(s string) string { return strings.TrimFunc(s, jsSpace) }

func cased(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) }
func caseIgnorable(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk) || strings.ContainsRune("'.:^`\u00b7\u2018\u2019\u2024\u2027", r)
}

// Lower is String.prototype.toLowerCase: Unicode lowercase plus the
// unconditional İ expansion and the Final_Sigma context rule.
func Lower(s string) string {
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range runes {
		switch r {
		case 0x130:
			b.WriteString("i\u0307")
			continue
		case 0x3a3:
			before, after := false, false
			for j := i - 1; j >= 0; j-- {
				if !caseIgnorable(runes[j]) {
					before = cased(runes[j])
					break
				}
			}
			for j := i + 1; j < len(runes); j++ {
				if !caseIgnorable(runes[j]) {
					after = cased(runes[j])
					break
				}
			}
			if before && !after {
				b.WriteRune(0x3c2)
				continue
			}
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// EncodeURIComponent percent-encodes UTF-8 bytes outside A-Z a-z 0-9 -_.!~*'().
func EncodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for _, c := range []byte(strings.ToValidUTF8(s, "\uFFFD")) {
		if c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// SearchParams serializes like URLSearchParams.toString in insertion order.
func SearchParams(pairs ...string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	enc := func(s string) {
		for _, c := range []byte(strings.ToValidUTF8(s, "\uFFFD")) {
			switch {
			case c == ' ':
				b.WriteByte('+')
			case c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("*-._", c) >= 0):
				b.WriteByte(c)
			default:
				b.WriteByte('%')
				b.WriteByte(hex[c>>4])
				b.WriteByte(hex[c&15])
			}
		}
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		if i > 0 {
			b.WriteByte('&')
		}
		enc(pairs[i])
		b.WriteByte('=')
		enc(pairs[i+1])
	}
	return b.String()
}
