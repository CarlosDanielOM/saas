package ast

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// StringifyJSON encodes a Value like JSON.stringify for the shapes the
// language stores: strings, numbers, booleans, null, arrays and objects.
// Undefined becomes null (inside arrays), non-finite numbers become null.
func StringifyJSON(v Value) string {
	var b strings.Builder
	writeJSON(&b, v)
	return b.String()
}

func writeJSON(b *strings.Builder, v Value) {
	switch x := v.(type) {
	case nil, Null, *Null:
		b.WriteString("null")
	case string:
		writeJSONString(b, x)
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case []string:
		b.WriteByte('[')
		for i, s := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, s)
		}
		b.WriteByte(']')
	case []Value:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSON(b, item)
		}
		b.WriteByte(']')
	case Object:
		b.WriteString(x.JSON)
	case *Object:
		b.WriteString(x.JSON)
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, k)
			b.WriteByte(':')
			writeJSON(b, x[k])
		}
		b.WriteByte('}')
	default:
		if f, ok := asFloat(v); ok {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				b.WriteString("null")
			} else {
				b.WriteString(FormatNumber(f))
			}
			return
		}
		writeJSONString(b, JSString(v))
	}
}

const hexDigits = "0123456789abcdef"

// writeJSONString escapes like JSON.stringify: quote, backslash and control
// characters only. Invalid UTF-8 bytes become U+FFFD.
func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch c {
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
				if c < 0x20 {
					b.WriteString(`\u00`)
					b.WriteByte(hexDigits[c>>4])
					b.WriteByte(hexDigits[c&0xF])
				} else {
					b.WriteByte(c)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteString("\uFFFD")
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
}

// ParseJSON decodes one JSON text into the Value domain: string, float64,
// bool, Null, []Value or Object. ok is false when the text is not JSON.
func ParseJSON(text string) (Value, bool) {
	raw := json.RawMessage{}
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return nil, false
	}
	v, err := decodeRaw(raw)
	if err != nil {
		return nil, false
	}
	return v, true
}

func decodeRaw(raw json.RawMessage) (Value, error) {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 {
		return nil, errEmptyJSON
	}
	switch trimmed[0] {
	case '{':
		var compact bytes.Buffer
		if err := json.Compact(&compact, trimmed); err != nil {
			return nil, err
		}
		return Object{JSON: compact.String()}, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, err
		}
		out := make([]Value, len(items))
		for i, item := range items {
			v, err := decodeRaw(item)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		return s, nil
	case 't', 'f':
		var v bool
		if err := json.Unmarshal(trimmed, &v); err != nil {
			return nil, err
		}
		return v, nil
	case 'n':
		return Null{}, nil
	}
	var n json.Number
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return nil, err
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f, nil
		}
		return nil, err
	}
	return f, nil
}

// parseStoredArray mirrors getArrayFromStorage: JSON arrays keep their
// elements, other JSON becomes a one-element array, invalid JSON is empty.
func parseStoredArray(value string) []Value {
	if value == "" {
		return []Value{}
	}
	parsed, ok := ParseJSON(value)
	if !ok {
		return []Value{}
	}
	if arr, isArr := parsed.([]Value); isArr {
		return arr
	}
	return []Value{JSString(parsed)}
}

// parseIterable mirrors parseIterableValue used by foreach loops.
func parseIterable(v Value) []string {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []Value:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = Text(item)
		}
		return out
	case string:
		parsed, ok := ParseJSON(x)
		if !ok {
			if x == "" {
				return []string{}
			}
			return []string{x}
		}
		if arr, isArr := parsed.([]Value); isArr {
			out := make([]string, len(arr))
			for i, item := range arr {
				out[i] = Text(item)
			}
			return out
		}
		return []string{x}
	case nil, Null, *Null:
		return []string{}
	}
	return []string{JSString(v)}
}

// valuesToStrings converts every element with String(item).
func valuesToStrings(v Value) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...), true
	case []Value:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = JSString(item)
		}
		return out, true
	}
	return nil, false
}
