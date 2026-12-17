package growth

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"time"

	"dimacron/internal/wire"
)

// Shared serialization helpers used by both the runtime and commercial growth
// event contracts. Keeping the wire rules in one place prevents the two event
// families from drifting apart.

var rfc3339EventTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`)

type wireField struct {
	key   string
	value any
}

// MarshalJSONString returns JSON with HTML escaping disabled for wire bodies.
func MarshalJSONString(v any) (string, error) {
	encoded, err := wire.MarshalJSON(v)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// marshalWireFields writes whitelisted fields in fixed insertion order,
// matching JS JSON.stringify without HTML escaping.
func marshalWireFields(fields []wireField) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, field := range fields {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := wire.MarshalJSON(field.key)
		if err != nil {
			return nil, err
		}
		var value []byte
		switch typed := field.value.(type) {
		case string:
			value, err = wire.MarshalJSON(typed)
		default:
			value, err = wire.MarshalJSON(field.value)
		}
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func wireBody(fields []wireField) (string, error) {
	b, err := marshalWireFields(fields)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func growthHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func growthSafeInteger(v any) (int64, bool) {
	const maxSafe = int64(9007199254740991)
	switch n := v.(type) {
	case int:
		return int64(n), int64(n) >= -maxSafe && int64(n) <= maxSafe
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, n >= -maxSafe && n <= maxSafe
	case uint:
		u := uint64(n)
		return int64(u), u <= uint64(maxSafe)
	case uint8:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		return int64(n), n <= uint64(maxSafe)
	case float32:
		return growthSafeFloat(float64(n))
	case float64:
		return growthSafeFloat(n)
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil {
			return 0, false
		}
		return growthSafeFloat(f)
	default:
		return 0, false
	}
}

func growthSafeFloat(f float64) (int64, bool) {
	const maxSafe = float64(9007199254740991)
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f || f < -maxSafe || f > maxSafe {
		return 0, false
	}
	return int64(f), true
}

func wireIntIn(value any, min, max int64) (int64, bool) {
	n, ok := growthSafeInteger(value)
	return n, ok && n >= min && n <= max
}

func wireIntRangeMessage(min, max int64) string {
	return "must be an integer from " + strconv.FormatInt(min, 10) + " to " + strconv.FormatInt(max, 10)
}

func growthIntIn(field string, value any, min, max int64) (int64, error) {
	n, ok := wireIntIn(value, min, max)
	if !ok {
		return 0, validationFail(field, wireIntRangeMessage(min, max))
	}
	return n, nil
}

func formatWireTimestamp(t time.Time) string {
	// JS Date.toISOString() always uses millisecond precision in UTC.
	return wire.FormatISO(t)
}

func wireFieldGet(fields []wireField, key string) (any, bool) {
	for _, field := range fields {
		if field.key == key {
			return field.value, true
		}
	}
	return nil, false
}

func wireFieldString(fields []wireField, key string) (string, bool) {
	value, ok := wireFieldGet(fields, key)
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func parseWireTimestampString(value string) (string, bool) {
	if !rfc3339EventTime.MatchString(value) {
		return "", false
	}
	if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
		return "", false
	}
	return value, true
}

// growthFrame frames parts with [present:1][byteLength:u32be][utf8 bytes].
// Nil entries are absent optional parts and encode a single zero byte.
func growthFrame(parts []*string) []byte {
	size := 0
	encoded := make([][]byte, len(parts))
	for i, part := range parts {
		if part == nil {
			size++
			continue
		}
		b := []byte(*part)
		encoded[i] = b
		size += 1 + 4 + len(b)
	}
	out := make([]byte, 0, size)
	var head [5]byte
	for i, part := range parts {
		if part == nil {
			out = append(out, 0)
			continue
		}
		head[0] = 1
		binary.BigEndian.PutUint32(head[1:], uint32(len(encoded[i])))
		out = append(out, head[:]...)
		out = append(out, encoded[i]...)
	}
	return out
}
