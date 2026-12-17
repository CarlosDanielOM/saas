package moderation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// nfdDecompositions holds canonically decomposable Latin letters as their
// UTF-8 base plus combining marks. Text remains native UTF-8; folding removes
// combining marks and lowercases runes deliberately.
var nfdDecompositions = map[rune]string{
	'À': "A\u0300", 'Á': "A\u0301", 'Â': "A\u0302", 'Ã': "A\u0303", 'Ä': "A\u0308", 'Å': "A\u030A",
	'Ç': "C\u0327",
	'È': "E\u0300", 'É': "E\u0301", 'Ê': "E\u0302", 'Ë': "E\u0308",
	'Ì': "I\u0300", 'Í': "I\u0301", 'Î': "I\u0302", 'Ï': "I\u0308",
	'Ñ': "N\u0303",
	'Ò': "O\u0300", 'Ó': "O\u0301", 'Ô': "O\u0302", 'Õ': "O\u0303", 'Ö': "O\u0308",
	'Ù': "U\u0300", 'Ú': "U\u0301", 'Û': "U\u0302", 'Ü': "U\u0308",
	'Ý': "Y\u0301",
	'à': "a\u0300", 'á': "a\u0301", 'â': "a\u0302", 'ã': "a\u0303", 'ä': "a\u0308", 'å': "a\u030A",
	'ç': "c\u0327",
	'è': "e\u0300", 'é': "e\u0301", 'ê': "e\u0302", 'ë': "e\u0308",
	'ì': "i\u0300", 'í': "i\u0301", 'î': "i\u0302", 'ï': "i\u0308",
	'ñ': "n\u0303",
	'ò': "o\u0300", 'ó': "o\u0301", 'ô': "o\u0302", 'õ': "o\u0303", 'ö': "o\u0308",
	'ù': "u\u0300", 'ú': "u\u0301", 'û': "u\u0302", 'ü': "u\u0308",
	'ý': "y\u0301", 'ÿ': "y\u0308",
	'Ā': "A\u0304", 'ā': "a\u0304", 'Ă': "A\u0306", 'ă': "a\u0306", 'Ą': "A\u0328", 'ą': "a\u0328",
	'Ć': "C\u0301", 'ć': "c\u0301", 'Ĉ': "C\u0302", 'ĉ': "c\u0302", 'Ċ': "C\u0307", 'ċ': "c\u0307", 'Č': "C\u030C", 'č': "c\u030C",
	'Ď': "D\u030C", 'ď': "d\u030C",
	'Ē': "E\u0304", 'ē': "e\u0304", 'Ĕ': "E\u0306", 'ĕ': "e\u0306", 'Ė': "E\u0307", 'ė': "e\u0307", 'Ę': "E\u0328", 'ę': "e\u0328", 'Ě': "E\u030C", 'ě': "e\u030C",
	'Ĝ': "G\u0302", 'ĝ': "g\u0302", 'Ğ': "G\u0306", 'ğ': "g\u0306", 'Ġ': "G\u0307", 'ġ': "g\u0307", 'Ģ': "G\u0327", 'ģ': "g\u0327",
	'Ĥ': "H\u0302", 'ĥ': "h\u0302",
	'Ĩ': "I\u0303", 'ĩ': "i\u0303", 'Ī': "I\u0304", 'ī': "i\u0304", 'Ĭ': "I\u0306", 'ĭ': "i\u0306", 'Į': "I\u0328", 'į': "i\u0328", 'İ': "I\u0307",
	'Ĵ': "J\u0302", 'ĵ': "j\u0302",
	'Ķ': "K\u0327", 'ķ': "k\u0327",
	'Ĺ': "L\u0301", 'ĺ': "l\u0301", 'Ļ': "L\u0327", 'ļ': "l\u0327", 'Ľ': "L\u030C", 'ľ': "l\u030C", 'Ŀ': "L\u00B7", 'ŀ': "l\u00B7",
	'Ń': "N\u0301", 'ń': "n\u0301", 'Ņ': "N\u0327", 'ņ': "n\u0327", 'Ň': "N\u030C", 'ň': "n\u030C",
	'Ō': "O\u0304", 'ō': "o\u0304", 'Ŏ': "O\u0306", 'ŏ': "o\u0306", 'Ő': "O\u030B", 'ő': "o\u030B",
	'Ŕ': "R\u0301", 'ŕ': "r\u0301", 'Ŗ': "R\u0327", 'ŗ': "r\u0327", 'Ř': "R\u030C", 'ř': "r\u030C",
	'Ś': "S\u0301", 'ś': "s\u0301", 'Ŝ': "S\u0302", 'ŝ': "s\u0302", 'Ş': "S\u0327", 'ş': "s\u0327", 'Š': "S\u030C", 'š': "s\u030C",
	'Ţ': "T\u0327", 'ţ': "t\u0327", 'Ť': "T\u030C", 'ť': "t\u030C",
	'Ũ': "U\u0303", 'ũ': "u\u0303", 'Ū': "U\u0304", 'ū': "u\u0304", 'Ŭ': "U\u0306", 'ŭ': "u\u0306", 'Ů': "U\u030A", 'ů': "u\u030A", 'Ű': "U\u030B", 'ű': "u\u030B", 'Ų': "U\u0328", 'ų': "u\u0328",
	'Ŵ': "W\u0302", 'ŵ': "w\u0302",
	'Ŷ': "Y\u0302", 'ŷ': "y\u0302", 'Ÿ': "Y\u0308",
	'Ź': "Z\u0301", 'ź': "z\u0301", 'Ż': "Z\u0307", 'ż': "z\u0307", 'Ž': "Z\u030C", 'ž': "z\u030C",
	'Ǎ': "A\u030C", 'ǎ': "a\u030C", 'Ǐ': "I\u030C", 'ǐ': "i\u030C", 'Ǒ': "O\u030C", 'ǒ': "o\u030C", 'Ǔ': "U\u030C", 'ǔ': "u\u030C",
	'Ǖ': "U\u0308\u0304", 'ǖ': "u\u0308\u0304", 'Ǘ': "U\u0308\u0301", 'ǘ': "u\u0308\u0301",
	'Ǚ': "U\u0308\u030C", 'ǚ': "u\u0308\u030C", 'Ǜ': "U\u0308\u0300", 'ǜ': "u\u0308\u0300",
	'Ǻ': "A\u030A\u0301", 'ǻ': "a\u030A\u0301", 'Ǽ': "Æ\u0301", 'ǽ': "æ\u0301", 'Ǿ': "Ø\u0301", 'ǿ': "ø\u0301",
	'Ḃ': "B\u0307", 'ḃ': "b\u0307", 'Ḋ': "D\u0307", 'ḋ': "d\u0307", 'Ḟ': "F\u0307", 'ḟ': "f\u0307",
	'Ṁ': "M\u0307", 'ṁ': "m\u0307", 'Ṅ': "N\u0307", 'ṅ': "n\u0307",
	'Ṗ': "P\u0307", 'ṗ': "p\u0307", 'Ṙ': "R\u0307", 'ṙ': "r\u0307", 'Ṡ': "S\u0307", 'ṡ': "s\u0307",
	'Ṫ': "T\u0307", 'ṫ': "t\u0307", 'Ṽ': "V\u0303", 'ṽ': "v\u0303", 'Ẁ': "W\u0300", 'ẁ': "w\u0300",
	'Ẃ': "W\u0301", 'ẃ': "w\u0301", 'Ẅ': "W\u0308", 'ẅ': "w\u0308", 'Ỳ': "Y\u0300", 'ỳ': "y\u0300",
	'Ạ': "A\u0323", 'ạ': "a\u0323", 'Ả': "A\u0309", 'ả': "a\u0309", 'Ấ': "A\u0302\u0301", 'ấ': "a\u0302\u0301",
	'Ầ': "A\u0302\u0300", 'ầ': "a\u0302\u0300", 'Ẩ': "A\u0302\u0309", 'ẩ': "a\u0302\u0309", 'Ẫ': "A\u0302\u0303", 'ẫ': "a\u0302\u0303",
	'Ậ': "A\u0302\u0323", 'ậ': "a\u0302\u0323", 'Ắ': "A\u0306\u0301", 'ắ': "a\u0306\u0301", 'Ằ': "A\u0306\u0300", 'ằ': "a\u0306\u0300",
	'Ẳ': "A\u0306\u0309", 'ẳ': "a\u0306\u0309", 'Ẵ': "A\u0306\u0303", 'ẵ': "a\u0306\u0303", 'Ặ': "A\u0306\u0323", 'ặ': "a\u0306\u0323",
	'Ẹ': "E\u0323", 'ẹ': "e\u0323", 'Ẻ': "E\u0309", 'ẻ': "e\u0309", 'Ẽ': "E\u0303", 'ẽ': "e\u0303",
	'Ế': "E\u0302\u0301", 'ế': "e\u0302\u0301", 'Ề': "E\u0302\u0300", 'ề': "e\u0302\u0300", 'Ể': "E\u0302\u0309", 'ể': "e\u0302\u0309",
	'Ễ': "E\u0302\u0303", 'ễ': "e\u0302\u0303", 'Ệ': "E\u0302\u0323", 'ệ': "e\u0302\u0323",
	'Ỉ': "I\u0309", 'ỉ': "i\u0309", 'Ị': "I\u0323", 'ị': "i\u0323",
	'Ọ': "O\u0323", 'ọ': "o\u0323", 'Ỏ': "O\u0309", 'ỏ': "o\u0309", 'Ố': "O\u0302\u0301", 'ố': "o\u0302\u0301",
	'Ồ': "O\u0302\u0300", 'ồ': "o\u0302\u0300", 'Ổ': "O\u0302\u0309", 'ổ': "o\u0302\u0309", 'Ỗ': "O\u0302\u0303", 'ỗ': "o\u0302\u0303",
	'Ộ': "O\u0302\u0323", 'ộ': "o\u0302\u0323", 'Ớ': "O\u0306\u0301", 'ớ': "o\u0306\u0301", 'Ờ': "O\u0306\u0300", 'ờ': "o\u0306\u0300",
	'Ở': "O\u0306\u0309", 'ở': "o\u0306\u0309", 'Ỡ': "O\u0306\u0303", 'ỡ': "o\u0306\u0303", 'Ợ': "O\u0306\u0323", 'ợ': "o\u0306\u0323",
	'Ụ': "U\u0323", 'ụ': "u\u0323", 'Ủ': "U\u0309", 'ủ': "u\u0309", 'Ứ': "U\u0302\u0301", 'ứ': "u\u0302\u0301",
	'Ừ': "U\u0302\u0300", 'ừ': "u\u0302\u0300", 'Ử': "U\u0302\u0309", 'ử': "u\u0302\u0309", 'Ữ': "U\u0302\u0303", 'ữ': "u\u0302\u0303",
	'Ự': "U\u0302\u0323", 'ự': "u\u0302\u0323", 'Ỵ': "Y\u0323", 'ỵ': "y\u0323", 'Ỷ': "Y\u0309", 'ỷ': "y\u0309", 'Ỹ': "Y\u0303", 'ỹ': "y\u0303",
}

var nfcCompositions map[string]rune

func init() {
	nfcCompositions = make(map[string]rune, len(nfdDecompositions))
	for composed, decomposed := range nfdDecompositions {
		nfcCompositions[decomposed] = composed
	}
}

func isMark(r rune) bool {
	return unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) || unicode.Is(unicode.Me, r)
}

func jsSpace(r rune) bool {
	return unicode.IsSpace(r) || r == '\uFEFF'
}

func nfdRunes(text string) []rune {
	out := make([]rune, 0, utf8.RuneCountInString(text))
	for _, r := range text {
		if decomposed, ok := nfdDecompositions[r]; ok {
			out = append(out, []rune(decomposed)...)
		} else {
			out = append(out, r)
		}
	}
	return out
}

func nfcText(text string) string {
	runes := nfdRunes(text)
	out := make([]rune, 0, len(runes))
	for i := 0; i < len(runes); {
		r := runes[i]
		out = append(out, r)
		i++
		if isMark(r) {
			continue
		}
		j := i
		for j < len(runes) && isMark(runes[j]) {
			j++
		}
		if j > i {
			for take := j - i; take >= 1; take-- {
				key := string(r) + string(runes[i:i+take])
				if composed, ok := nfcCompositions[key]; ok {
					out[len(out)-1] = composed
					i += take
					break
				}
			}
		}
	}
	return string(out)
}

// FoldText matches the moderation blacklist folding rule: canonical
// decomposition, combining marks removed and lowercase applied. It operates
// on Unicode code points in native UTF-8 strings.
func FoldText(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	for _, r := range text {
		if decomposed, ok := nfdDecompositions[r]; ok {
			for _, d := range decomposed {
				if isMark(d) {
					continue
				}
				out.WriteRune(unicode.ToLower(d))
			}
			continue
		}
		if isMark(r) {
			continue
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return out.String()
}

// TrimJS mirrors String.prototype.trim over Unicode whitespace and the BOM.
func TrimJS(text string) string {
	return strings.TrimFunc(text, jsSpace)
}

// CollapseWhitespace rewrites runs of whitespace to one ASCII space.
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
	return utf8.RuneCountInString(text)
}

// LimitRunes keeps at most n Unicode code points without splitting a valid
// multi-byte rune. Malformed bytes count as one RuneError byte each.
func LimitRunes(text string, n int) string {
	if n <= 0 || text == "" {
		return ""
	}
	count := 0
	for i := 0; i < len(text); {
		if count == n {
			return text[:i]
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
		count++
	}
	return text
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

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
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
