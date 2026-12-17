package moderation

import (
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

	"golang.org/x/text/unicode/norm"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

func isMark(r rune) bool {
	return unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) || unicode.Is(unicode.Me, r)
}

// jsSpace matches ECMAScript \s: Unicode WhiteSpace without U+0085 NEL, plus
// U+FEFF BOM (which JavaScript regexes and String.prototype.trim treat as
// whitespace). It operates on Unicode code points in native UTF-8 strings.
func jsSpace(r rune) bool {
	if r == '\uFEFF' {
		return true
	}
	if r == '\u0085' {
		return false
	}
	return unicode.IsSpace(r)
}

func nfcText(text string) string {
	return norm.NFC.String(text)
}

// FoldText matches the moderation blacklist folding rule: canonical
// decomposition, combining marks removed and lowercase applied. It operates
// on Unicode code points in native UTF-8 strings.
func FoldText(text string) string {
	decomposed := norm.NFD.String(text)
	var out strings.Builder
	out.Grow(len(decomposed))
	for _, r := range decomposed {
		if isMark(r) {
			continue
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return out.String()
}

// TrimJS mirrors String.prototype.trim over Unicode whitespace and the BOM.
func TrimJS(text string) string {
	return wire.TrimSpace(text)
}

// CollapseWhitespace rewrites runs of JavaScript whitespace to one ASCII space.
func CollapseWhitespace(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	inSpace := false
	for _, r := range text {
		if jsSpace(r) {
			if !inSpace {
				out.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		out.WriteRune(r)
	}
	return out.String()
}

func normalizeTerm(text string) string {
	composed := nfcText(text)
	trimmed := TrimJS(composed)
	collapsed := CollapseWhitespace(trimmed)
	var out strings.Builder
	out.Grow(len(collapsed))
	for _, r := range collapsed {
		out.WriteRune(unicode.ToLower(r))
	}
	return out.String()
}

// EscapeRegExp escapes the regular expression metacharacters used by the
// moderation pattern compiler.
func EscapeRegExp(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	for _, r := range text {
		switch r {
		case '.', '*', '+', '?', '^', '$', '{', '}', '(', ')', '|', '[', ']', '\\':
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}

// RuneCount returns the number of Unicode code points in native UTF-8 text.
func RuneCount(text string) int {
	return doc.RuneLen(text)
}

// LimitRunes keeps at most n Unicode code points without splitting a valid
// multi-byte rune. Malformed bytes count as one RuneError byte each.
func LimitRunes(text string, n int) string {
	return doc.LimitRunes(text, n)
}

func jsRound(value float64) float64 {
	return math.Floor(value + 0.5)
}

func formatJSNumber(value float64) string {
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
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func numberValue(value any) (float64, bool) {
	switch n := value.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	default:
		return 0, false
	}
}

func finiteNumber(value any) (float64, bool) {
	n, ok := numberValue(value)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func safeInteger(value any) (int64, bool) {
	n, ok := numberValue(value)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
		return 0, false
	}
	if n < -9007199254740991 || n > 9007199254740991 {
		return 0, false
	}
	return int64(n), true
}

// JSStringifyString writes one JSON string literal using UTF-8 bytes directly
// and the short escapes emitted by JSON.stringify.
func JSStringifyString(text string) string {
	var out strings.Builder
	out.Grow(len(text) + 2)
	out.WriteByte('"')
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == utf8.RuneError && size == 1 {
			out.WriteRune(utf8.RuneError)
			i++
			continue
		}
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&out, `\u%04x`, r)
			} else {
				out.WriteString(text[i : i+size])
			}
		}
		i += size
	}
	out.WriteByte('"')
	return out.String()
}

func stringifyStrings(values []string) string {
	var out strings.Builder
	out.WriteByte('[')
	for i, value := range values {
		if i > 0 {
			out.WriteByte(',')
		}
		out.WriteString(JSStringifyString(value))
	}
	out.WriteByte(']')
	return out.String()
}

// NewUUID returns a version 4 UUID in lowercase textual form.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i) * 3))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[0:4]) + "-" + hex.EncodeToString(b[4:6]) + "-" +
		hex.EncodeToString(b[6:8]) + "-" + hex.EncodeToString(b[8:10]) + "-" +
		hex.EncodeToString(b[10:16])
}

func mapValue(value any) map[string]any {
	if value == nil {
		return nil
	}
	if direct, ok := value.(map[string]any); ok {
		return direct
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
		return nil
	}
	if rv.IsNil() {
		return nil
	}
	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		out[iter.Key().String()] = iter.Value().Interface()
	}
	return out
}

func arrayValue(value any) []any {
	if value == nil {
		return nil
	}
	if direct, ok := value.([]any); ok {
		return direct
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

func stringSlice(value any) []string {
	items := arrayValue(value)
	if items == nil {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func anyString(value any) (string, bool) {
	if text, ok := value.(string); ok {
		return text, true
	}
	rv := reflect.ValueOf(value)
	if rv.IsValid() && rv.Kind() == reflect.String {
		return rv.String(), true
	}
	return "", false
}
