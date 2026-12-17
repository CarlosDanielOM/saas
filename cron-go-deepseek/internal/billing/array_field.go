package billing

import (
	"reflect"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// arrayField reads an array-valued field while distinguishing a present array
// (including a Go nil slice, which encodes an empty array) from a missing or
// non-array field. This mirrors Array.isArray checks in the TypeScript billing
// helpers without weakening missing-history validation.
func arrayField(document any, key string) ([]any, bool) {
	raw := doc.Get(document, key)
	if raw == nil {
		return nil, false
	}
	if _, isDocument := raw.(bson.D); isDocument {
		return nil, false
	}
	value := reflect.ValueOf(raw)
	for depth := 0; value.IsValid() && (value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface); depth++ {
		if depth >= 32 || value.IsNil() {
			return nil, false
		}
		value = value.Elem()
	}
	if !value.IsValid() || (value.Kind() != reflect.Slice && value.Kind() != reflect.Array) {
		return nil, false
	}
	if _, isDocument := value.Interface().(bson.D); isDocument {
		return nil, false
	}
	if value.Type().Elem().Kind() == reflect.Uint8 {
		return nil, false
	}
	out := make([]any, value.Len())
	for i := 0; i < value.Len(); i++ {
		element := value.Index(i)
		if !element.CanInterface() {
			return nil, false
		}
		out[i] = element.Interface()
	}
	return out, true
}
