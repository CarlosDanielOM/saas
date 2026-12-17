package polarevents

import (
	"errors"
	"math"
	"reflect"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

func lookupPresent(document any, key string) (any, bool) {
	if document == nil {
		return nil, false
	}
	switch typed := document.(type) {
	case bson.M:
		value, ok := typed[key]
		return value, ok
	case map[string]any:
		value, ok := typed[key]
		return value, ok
	case bson.D:
		for i := len(typed) - 1; i >= 0; i-- {
			if typed[i].Key == key {
				return typed[i].Value, true
			}
		}
		return nil, false
	}
	rv := reflect.ValueOf(document)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String || rv.IsNil() {
		return nil, false
	}
	keyValue := reflect.ValueOf(key)
	if keyValue.Type() != rv.Type().Key() {
		keyValue = keyValue.Convert(rv.Type().Key())
	}
	found := rv.MapIndex(keyValue)
	if !found.IsValid() || !found.CanInterface() {
		return nil, false
	}
	return found.Interface(), true
}

func optionalTime(document any, key string) *time.Time {
	value, exists := lookupPresent(document, key)
	if !exists || value == nil {
		return nil
	}
	switch typed := value.(type) {
	case time.Time:
		normalized := time.UnixMilli(typed.UnixMilli()).UTC()
		return &normalized
	case *time.Time:
		if typed == nil {
			return nil
		}
		normalized := time.UnixMilli(typed.UnixMilli()).UTC()
		return &normalized
	case bson.DateTime:
		normalized := time.UnixMilli(typed.Time().UnixMilli()).UTC()
		return &normalized
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, typed)
		if err != nil {
			return nil
		}
		normalized := time.UnixMilli(parsed.UnixMilli()).UTC()
		return &normalized
	default:
		return nil
	}
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	normalized := time.UnixMilli(value.UnixMilli()).UTC()
	return normalized
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

func mongoIDString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case bson.ObjectID:
		return typed.Hex()
	case string:
		return typed
	case *bson.ObjectID:
		if typed == nil {
			return ""
		}
		return typed.Hex()
	default:
		return ""
	}
}

func mongoObjectID(value any) (bson.ObjectID, error) {
	switch typed := value.(type) {
	case bson.ObjectID:
		return typed, nil
	case *bson.ObjectID:
		if typed == nil {
			return bson.NilObjectID, errors.New("invalid ObjectId")
		}
		return *typed, nil
	case string:
		parsed, err := bson.ObjectIDFromHex(typed)
		if err != nil {
			return bson.NilObjectID, err
		}
		return parsed, nil
	default:
		return bson.NilObjectID, errors.New("invalid ObjectId")
	}
}

func matchObjectID(value any) (any, error) {
	if text, ok := value.(string); ok {
		if !isObjectIDHex(text) {
			return nil, errors.New("invalid ObjectId")
		}
		return bson.ObjectIDFromHex(text)
	}
	return mongoObjectID(value)
}

func jsTruthy(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != ""
	case int:
		return typed != 0
	case int8:
		return typed != 0
	case int16:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case uint:
		return typed != 0
	case uint8:
		return typed != 0
	case uint16:
		return typed != 0
	case uint32:
		return typed != 0
	case uint64:
		return typed != 0
	case float32:
		number := float64(typed)
		return number != 0 && !math.IsNaN(number)
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	default:
		return true
	}
}

func numericAny(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		number := float64(typed)
		return number, !math.IsNaN(number) && !math.IsInf(number, 0)
	case float64:
		return typed, !math.IsNaN(typed) && !math.IsInf(typed, 0)
	case bson.Decimal128:
		number, err := strconv.ParseFloat(typed.String(), 64)
		if err != nil {
			return 0, false
		}
		return number, !math.IsNaN(number) && !math.IsInf(number, 0)
	default:
		return 0, false
	}
}

func looseLessOrEqualZero(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true // null <= 0 is true in JavaScript
	case bool:
		if typed {
			return false
		}
		return true
	case string:
		trimmed := wire.TrimSpace(typed)
		if trimmed == "" {
			return true
		}
		number, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.IsNaN(number)
		}
		if math.IsNaN(number) {
			return false
		}
		return number <= 0
	default:
		number, ok := numericAny(value)
		if !ok {
			return false
		}
		return number <= 0
	}
}
