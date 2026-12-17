package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// Field is one key of an ordered JavaScript object.
type Field struct {
	Key   string
	Value any
}

// Object keeps JavaScript insertion order for JSON and BSON output.
type Object []Field

// Set replaces an existing key in place, or appends it (JavaScript semantics).
func (o *Object) Set(key string, value any) {
	for i := range *o {
		if (*o)[i].Key == key {
			(*o)[i].Value = value
			return
		}
	}
	*o = append(*o, Field{key, value})
}

// Get returns a key's value.
func (o Object) Get(key string) (any, bool) {
	for _, f := range o {
		if f.Key == key {
			return f.Value, true
		}
	}
	return nil, false
}

// StringifyJSON encodes the same ordered documents and non-null arrays
// as the ledger writes to Mongo. The queue hash depends on the exact bytes.
func StringifyJSON(v any) string {
	raw, err := doc.MarshalString(toBSON(v))
	if err != nil {
		return "null"
	}
	return raw
}

// toBSON converts an Object tree to BSON with JavaScript number encoding.
func toBSON(v any) any {
	if n, ok := numberOf(v); ok {
		return doc.NumberValue(n)
	}
	switch x := v.(type) {
	case Object:
		d := make(bson.D, 0, len(x))
		for _, f := range x {
			d = append(d, bson.E{Key: f.Key, Value: toBSON(f.Value)})
		}
		return d
	case []Object:
		a := make(bson.A, len(x))
		for i, item := range x {
			a[i] = toBSON(item)
		}
		return a
	case []string:
		a := make(bson.A, len(x))
		for i, item := range x {
			a[i] = item
		}
		return a
	case []any:
		a := make(bson.A, len(x))
		for i, item := range x {
			a[i] = toBSON(item)
		}
		return a
	case *string:
		if x == nil {
			return nil
		}
		return *x
	case *float64:
		if x == nil {
			return nil
		}
		return doc.NumberValue(*x)
	}
	return v
}

var errJSON = errors.New("invalid JSON")

// ParseJSON is JSON.parse: numbers become float64 (±Inf on overflow) and
// objects map[string]any (the last duplicate key wins).
func ParseJSON(raw string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, errJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errJSON
	}
	return convertNumbers(v), nil
}

func convertNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		f, _ := strconv.ParseFloat(string(x), 64)
		return f
	case map[string]any:
		for k, item := range x {
			x[k] = convertNumbers(item)
		}
		return x
	case []any:
		for i, item := range x {
			x[i] = convertNumbers(item)
		}
		return x
	}
	return v
}

// parseObject is JSON.parse followed by property reads: anything other than
// an object reads as all-undefined (null throws, which callers also treat as
// malformed).
func parseObject(raw string) (map[string]any, bool) {
	v, err := ParseJSON(raw)
	if err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

// formEncode is URLSearchParams.toString for one value.
func formEncode(s string) string {
	var b bytes.Buffer
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || isASCIIDigit(c) || c == '*' || c == '-' || c == '.' || c == '_':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// encodeURIComponent keeps A-Z a-z 0-9 - _ . ! ~ * ' ( ).
func encodeURIComponent(s string) string {
	var b bytes.Buffer
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || isASCIIDigit(c) || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
