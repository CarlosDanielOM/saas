package doc

import "go.mongodb.org/mongo-driver/v2/bson"

// The driver's document and array types both have slice representations.
// Decode raw containers before type checks so encoded bytes never masquerade
// as array elements. A BSON null is present even though it decodes to nil.
func decodeRaw(raw bson.RawValue) (any, bool) {
	var value any
	if err := raw.Unmarshal(&value); err != nil {
		return nil, false
	}
	return value, true
}

func unpack(value any) any {
	var raw bson.RawValue
	switch v := value.(type) {
	case bson.RawValue:
		raw = v
	case bson.Raw:
		raw = bson.RawValue{Type: bson.TypeEmbeddedDocument, Value: v}
	case bson.RawArray:
		raw = bson.RawValue{Type: bson.TypeArray, Value: v}
	default:
		return value
	}
	decoded, _ := decodeRaw(raw)
	return decoded
}
