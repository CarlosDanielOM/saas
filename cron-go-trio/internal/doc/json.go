package doc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Valuer lets a type choose the plain value Marshal encodes, like a
// JavaScript toJSON method. queue.Job returns its ordered bson.D.
type Valuer interface {
	JSValue() any
}

// Marshal is JavaScript JSON.stringify(value) on native UTF-8:
//
//   - strings are written as raw UTF-8; only ", \ and C0 controls are
//     escaped (\b \t \n \f \r, others as lowercase \u00xx). <, >, &,
//     U+2028 and U+2029 stay literal, unlike encoding/json. Invalid UTF-8
//     bytes become U+FFFD.
//   - numbers use FormatNumber/FormatInt; NaN and ±Infinity become null.
//   - time.Time and bson.DateTime become toISOString text; bson.ObjectID
//     becomes its hex string, as the Node.js driver's toJSON does.
//   - bson.D keeps its order; maps are written with JavaScript property
//     order (canonical array-index keys ascending, then the other keys
//     sorted, since Go maps have no insertion order). bson.D also moves
//     array-index keys first, as a JavaScript object would.
//   - structs use encoding/json field tags (name, omitempty, "-").
//   - functions and channels are omitted from objects and become null in
//     arrays, like undefined; at the top level they are an error.
func Marshal(value any) ([]byte, error) {
	e := encoder{}
	ok, err := e.value(reflect.ValueOf(value), 0)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("doc: %T has no JSON representation", value)
	}
	return e.buf.Bytes(), nil
}

// MarshalString is Marshal returning a string.
func MarshalString(value any) (string, error) {
	out, err := Marshal(value)
	return string(out), err
}

// MarshalIndent is JSON.stringify(value, null, indent), used for dry-run
// output. Empty objects and arrays stay {} and [].
func MarshalIndent(value any, indent string) ([]byte, error) {
	e := encoder{indent: indent}
	ok, err := e.value(reflect.ValueOf(value), 0)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("doc: %T has no JSON representation", value)
	}
	return e.buf.Bytes(), nil
}

type encoder struct {
	buf    bytes.Buffer
	indent string
}

var (
	timeType     = reflect.TypeFor[time.Time]()
	dateTimeType = reflect.TypeFor[bson.DateTime]()
	objectIDType = reflect.TypeFor[bson.ObjectID]()
	dType        = reflect.TypeFor[bson.D]()
	valuerType   = reflect.TypeFor[Valuer]()
	marshalType  = reflect.TypeFor[json.Marshaler]()
)

// value writes v and reports false when v is "undefined" (nothing written).
func (e *encoder) value(v reflect.Value, depth int) (bool, error) {
	if depth > 1000 {
		return false, errors.New("doc: value nested too deeply or cyclic")
	}
	if !v.IsValid() {
		e.buf.WriteString("null")
		return true, nil
	}
	if v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		if v.IsNil() {
			e.buf.WriteString("null")
			return true, nil
		}
		if v.Kind() == reflect.Interface {
			return e.value(v.Elem(), depth+1)
		}
	}
	if v.Type().Implements(valuerType) && v.CanInterface() {
		return e.value(reflect.ValueOf(v.Interface().(Valuer).JSValue()), depth+1)
	}
	switch v.Type() {
	case timeType:
		e.string(ISOTime(v.Interface().(time.Time)))
		return true, nil
	case dateTimeType:
		e.string(ISOTime(v.Interface().(bson.DateTime).Time()))
		return true, nil
	case objectIDType:
		e.string(v.Interface().(bson.ObjectID).Hex())
		return true, nil
	case dType:
		return true, e.document(v.Interface().(bson.D), depth)
	}
	switch typed := v.Interface().(type) {
	case bson.Null, bson.Undefined:
		e.buf.WriteString("null")
		return true, nil
	case bson.Decimal128:
		return true, e.document(bson.D{{Key: "$numberDecimal", Value: typed.String()}}, depth)
	case json.Number:
		number, err := strconv.ParseFloat(string(typed), 64)
		if err != nil && !isRangeError(err) {
			return false, fmt.Errorf("doc: invalid json.Number %q", string(typed))
		}
		e.number(number)
		return true, nil
	}
	if v.Kind() != reflect.Pointer && v.Type().Implements(marshalType) {
		return e.foreign(v.Interface().(json.Marshaler), depth)
	}
	switch v.Kind() {
	case reflect.Pointer:
		return e.value(v.Elem(), depth+1)
	case reflect.Bool:
		if v.Bool() {
			e.buf.WriteString("true")
		} else {
			e.buf.WriteString("false")
		}
	case reflect.String:
		e.string(v.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		e.buf.WriteString(FormatInt(v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		e.buf.WriteString(FormatUint(v.Uint()))
	case reflect.Float32, reflect.Float64:
		e.number(v.Float())
	case reflect.Map:
		return true, e.mapValue(v, depth)
	case reflect.Slice:
		if v.IsNil() {
			e.buf.WriteString("null")
			return true, nil
		}
		return true, e.array(v, depth)
	case reflect.Array:
		return true, e.array(v, depth)
	case reflect.Struct:
		return true, e.structValue(v, depth)
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return false, nil
	default:
		return false, fmt.Errorf("doc: unsupported JSON type %s", v.Type())
	}
	return true, nil
}

// foreign re-encodes another package's JSON so escaping and number
// formatting follow the JavaScript rules.
func (e *encoder) foreign(m json.Marshaler, depth int) (bool, error) {
	raw, err := m.MarshalJSON()
	if err != nil {
		return false, err
	}
	parsed, err := Parse(raw)
	if err != nil {
		return false, err
	}
	return e.value(reflect.ValueOf(parsed), depth+1)
}

func (e *encoder) number(f float64) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		e.buf.WriteString("null")
		return
	}
	e.buf.WriteString(FormatNumber(f))
}

func (e *encoder) newline(depth int) {
	if e.indent == "" {
		return
	}
	e.buf.WriteByte('\n')
	for range depth {
		e.buf.WriteString(e.indent)
	}
}

type member struct {
	key   string
	value reflect.Value
}

func (e *encoder) members(members []member, depth int) error {
	e.buf.WriteByte('{')
	wrote := false
	for _, m := range members {
		mark := e.buf.Len()
		if wrote {
			e.buf.WriteByte(',')
		}
		e.newline(depth + 1)
		e.string(m.key)
		e.buf.WriteByte(':')
		if e.indent != "" {
			e.buf.WriteByte(' ')
		}
		ok, err := e.value(m.value, depth+1)
		if err != nil {
			return err
		}
		if !ok {
			e.buf.Truncate(mark)
			continue
		}
		wrote = true
	}
	if wrote {
		e.newline(depth)
	}
	e.buf.WriteByte('}')
	return nil
}

func (e *encoder) document(document bson.D, depth int) error {
	seen := make(map[string]int, len(document))
	members := make([]member, 0, len(document))
	for _, element := range document {
		if position, ok := seen[element.Key]; ok {
			members[position].value = reflect.ValueOf(element.Value)
			continue
		}
		seen[element.Key] = len(members)
		members = append(members, member{key: element.Key, value: reflect.ValueOf(element.Value)})
	}
	return e.members(orderMembers(members), depth)
}

func (e *encoder) mapValue(v reflect.Value, depth int) error {
	if v.IsNil() {
		e.buf.WriteString("null")
		return nil
	}
	if v.Type().Key().Kind() != reflect.String {
		return fmt.Errorf("doc: unsupported map key type %s", v.Type().Key())
	}
	members := make([]member, 0, v.Len())
	iterator := v.MapRange()
	for iterator.Next() {
		members = append(members, member{key: iterator.Key().String(), value: iterator.Value()})
	}
	sort.SliceStable(members, func(i, j int) bool { return members[i].key < members[j].key })
	return e.members(orderMembers(members), depth)
}

func (e *encoder) array(v reflect.Value, depth int) error {
	e.buf.WriteByte('[')
	for i := 0; i < v.Len(); i++ {
		if i > 0 {
			e.buf.WriteByte(',')
		}
		e.newline(depth + 1)
		ok, err := e.value(v.Index(i), depth+1)
		if err != nil {
			return err
		}
		if !ok {
			e.buf.WriteString("null")
		}
	}
	if v.Len() > 0 {
		e.newline(depth)
	}
	e.buf.WriteByte(']')
	return nil
}

func (e *encoder) structValue(v reflect.Value, depth int) error {
	members := make([]member, 0, v.NumField())
	collectFields(v, &members)
	return e.members(members, depth)
}

func collectFields(v reflect.Value, members *[]member) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		value := v.Field(i)
		if field.Anonymous && name == "" && field.IsExported() {
			embedded := value
			if embedded.Kind() == reflect.Pointer {
				if embedded.IsNil() {
					continue
				}
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				collectFields(embedded, members)
				continue
			}
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if strings.Contains(","+options+",", ",omitempty,") && emptyValue(value) {
			continue
		}
		*members = append(*members, member{key: name, value: value})
	}
}

func emptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

// orderMembers applies JavaScript own-property order: canonical array
// index keys (0..2^32-2) ascending first, then the rest in given order.
func orderMembers(members []member) []member {
	hasIndex := false
	for _, m := range members {
		if _, ok := ArrayIndexKey(m.key); ok {
			hasIndex = true
			break
		}
	}
	if !hasIndex {
		return members
	}
	ordered := make([]member, 0, len(members))
	for _, m := range members {
		if _, ok := ArrayIndexKey(m.key); ok {
			ordered = append(ordered, m)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		a, _ := ArrayIndexKey(ordered[i].key)
		b, _ := ArrayIndexKey(ordered[j].key)
		return a < b
	})
	for _, m := range members {
		if _, ok := ArrayIndexKey(m.key); !ok {
			ordered = append(ordered, m)
		}
	}
	return ordered
}

// ArrayIndexKey reports whether key is a canonical JavaScript array index
// ("0", "1", ... up to 4294967294), which objects list first.
func ArrayIndexKey(key string) (uint32, bool) {
	if key == "" || len(key) > 10 || (len(key) > 1 && key[0] == '0') {
		return 0, false
	}
	value, err := strconv.ParseUint(key, 10, 64)
	if err != nil || value >= math.MaxUint32 {
		return 0, false
	}
	return uint32(value), true
}

func (e *encoder) string(s string) {
	e.buf.WriteByte('"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			e.buf.WriteString(s[start:i])
			switch c {
			case '"':
				e.buf.WriteString(`\"`)
			case '\\':
				e.buf.WriteString(`\\`)
			case '\b':
				e.buf.WriteString(`\b`)
			case '\f':
				e.buf.WriteString(`\f`)
			case '\n':
				e.buf.WriteString(`\n`)
			case '\r':
				e.buf.WriteString(`\r`)
			case '\t':
				e.buf.WriteString(`\t`)
			default:
				e.buf.WriteString(`\u00`)
				e.buf.WriteByte(hexDigits[c>>4])
				e.buf.WriteByte(hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			e.buf.WriteString(s[start:i])
			e.buf.WriteString("\uFFFD")
			i++
			start = i
			continue
		}
		i += size
	}
	e.buf.WriteString(s[start:])
	e.buf.WriteByte('"')
}

const hexDigits = "0123456789abcdef"

// Parse is JavaScript JSON.parse on UTF-8 input. Objects become bson.D in
// JavaScript property order (array-index keys first; a repeated key keeps
// its first position and its last value), arrays become []any, numbers
// become float64 (out-of-range literals become ±Inf like JavaScript), and
// strings stay UTF-8. Escaped lone surrogates and invalid UTF-8 become
// U+FFFD because Go strings cannot hold UTF-16 halves.
func Parse(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := parseValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return nil, errors.New("doc: unexpected data after JSON value")
		}
		return nil, err
	}
	return value, nil
}

// ParseObject parses JSON that must be an object.
func ParseObject(data []byte) (bson.D, error) {
	value, err := Parse(data)
	if err != nil {
		return nil, err
	}
	document, ok := value.(bson.D)
	if !ok {
		return nil, errors.New("doc: JSON value is not an object")
	}
	return document, nil
}

func parseValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return parseToken(decoder, token)
}

func parseToken(decoder *json.Decoder, token json.Token) (any, error) {
	switch typed := token.(type) {
	case json.Delim:
		switch typed {
		case '{':
			members := make([]member, 0, 4)
			seen := map[string]int{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, _ := keyToken.(string)
				value, err := parseValue(decoder)
				if err != nil {
					return nil, err
				}
				if position, ok := seen[key]; ok {
					members[position].value = reflect.ValueOf(value)
					continue
				}
				seen[key] = len(members)
				members = append(members, member{key: key, value: reflect.ValueOf(value)})
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			ordered := orderMembers(members)
			document := make(bson.D, len(ordered))
			for i, m := range ordered {
				var value any
				if m.value.IsValid() {
					value = m.value.Interface()
				}
				document[i] = bson.E{Key: m.key, Value: value}
			}
			return document, nil
		case '[':
			values := make([]any, 0, 4)
			for decoder.More() {
				value, err := parseValue(decoder)
				if err != nil {
					return nil, err
				}
				values = append(values, value)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return values, nil
		}
		return nil, fmt.Errorf("doc: unexpected delimiter %q", rune(typed))
	case json.Number:
		number, err := strconv.ParseFloat(string(typed), 64)
		if err != nil && !isRangeError(err) {
			return nil, err
		}
		return number, nil
	case string:
		return ValidUTF8(typed), nil
	case bool, nil:
		return typed, nil
	}
	return nil, fmt.Errorf("doc: unexpected JSON token %T", token)
}
