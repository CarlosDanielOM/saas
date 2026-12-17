package growth

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func growthAsMap(v any) (map[string]any, bool) {
	m := doc.Map(v)
	if m == nil {
		return nil, false
	}
	return map[string]any(m), true
}

func growthAsArray(v any) ([]any, bool) {
	a := doc.Array(v)
	if a == nil {
		return nil, false
	}
	return []any(a), true
}

func growthGet(v any, path ...string) (any, bool) {
	got := doc.Get(v, path...)
	if got == nil {
		return nil, false
	}
	return got, true
}

func growthStringValue(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	if s, ok := v.(string); ok {
		return doc.String(s), true
	}
	// doc.String also accepts string-kinded values but never formats other types.
	s := doc.String(v)
	if s == "" {
		return "", false
	}
	return s, true
}

func growthBoolValue(v any) (bool, bool) {
	if v == nil {
		return false, false
	}
	if _, ok := v.(bool); !ok {
		return false, false
	}
	return doc.Bool(v), true
}

func growthFloatValue(v any) (float64, bool) {
	switch v.(type) {
	case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, bson.Decimal128:
		return doc.Float(v), true
	default:
		return 0, false
	}
}

func growthIntValue(v any) (int64, bool) {
	switch v.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, bson.Decimal128:
		return doc.Int(v), true
	default:
		return 0, false
	}
}

func growthTruthy(v any) bool {
	switch v.(type) {
	case nil:
		return false
	case bool:
		return doc.Bool(v)
	case string:
		return doc.String(v) != ""
	case float64:
		return doc.Float(v) != 0
	case int:
		return doc.Int(v) != 0
	case int64:
		return doc.Int(v) != 0
	default:
		return true
	}
}

func growthAbsentOrNil(m map[string]any, key string) bool {
	v, ok := m[key]
	return !ok || v == nil
}

func growthTimeValue(v any) (time.Time, bool) {
	switch v.(type) {
	case time.Time, *time.Time, bson.DateTime:
		t := doc.Time(v)
		return t, !t.IsZero()
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, doc.String(v))
		if err != nil {
			return time.Time{}, false
		}
		return parsed, true
	case int64:
		return time.UnixMilli(v.(int64)).UTC(), true
	case float64:
		return time.UnixMilli(int64(v.(float64))).UTC(), true
	case int:
		return time.UnixMilli(int64(v.(int))).UTC(), true
	default:
		return time.Time{}, false
	}
}

func growthDocIDString(v any) string {
	switch id := v.(type) {
	case string:
		return id
	case bson.ObjectID:
		return id.Hex()
	case fmt.Stringer:
		return id.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(id)
	}
}

func growthNewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func growthTrimSlash(s string) string {
	return strings.TrimRight(s, "/")
}
