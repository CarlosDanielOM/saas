// Package doc reads loosely typed documents (Mongo, JSON wire payloads,
// Redis values) the way the TypeScript cron code did, with native UTF-8
// strings throughout. Accessors never panic and return zero values for
// missing or mistyped data.
package doc

import (
	"reflect"
	"sort"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Getter lets a typed value expose named fields to Get, for example
// queue.Job, so doc.String(job, "data.sessionID") works.
type Getter interface {
	GetField(key string) (any, bool)
}

// Get walks value along path. Each path element may itself be a dotted path,
// so Get(v, "data.sessionID") equals Get(v, "data", "sessionID"). Documents
// (bson.M, bson.D, map[string]any, map[string]string, Getter) are indexed by
// key; arrays ([]any, bson.A, other slices) by a decimal index. Pointers and
// interfaces are dereferenced. A missing step returns nil.
func Get(value any, path ...string) any {
	found, _ := Lookup(value, path...)
	return found
}

// Lookup is Get that also reports whether the final key was present, which
// separates an explicit null from a missing field.
func Lookup(value any, path ...string) (any, bool) {
	current := value
	for _, element := range path {
		for key := range strings.SplitSeq(element, ".") {
			next, ok := step(current, key)
			if !ok {
				return nil, false
			}
			current = next
		}
	}
	return current, true
}

func step(value any, key string) (any, bool) {
	switch typed := value.(type) {
	case nil:
		return nil, false
	case bson.M:
		found, ok := typed[key]
		return found, ok
	case map[string]any:
		found, ok := typed[key]
		return found, ok
	case map[string]string:
		found, ok := typed[key]
		return found, ok
	case bson.D:
		return lookupD(typed, key)
	case *bson.D:
		if typed == nil {
			return nil, false
		}
		return lookupD(*typed, key)
	case bson.Raw:
		raw, err := typed.LookupErr(key)
		if err != nil {
			return nil, false
		}
		return decodeRaw(raw)
	case bson.RawValue, bson.RawArray:
		return step(unpack(typed), key)
	case bson.ObjectID:
		return nil, false
	case Getter:
		if v := reflect.ValueOf(typed); v.Kind() == reflect.Pointer && v.IsNil() {
			return nil, false
		}
		return typed.GetField(key)
	case []any:
		return index(typed, key)
	case bson.A:
		return index([]any(typed), key)
	}
	return reflectStep(reflect.ValueOf(value), key)
}

func lookupD(document bson.D, key string) (any, bool) {
	for _, element := range document {
		if element.Key == key {
			return element.Value, true
		}
	}
	return nil, false
}

func index(values []any, key string) (any, bool) {
	position, ok := arrayIndex(key, len(values))
	if !ok {
		return nil, false
	}
	return values[position], true
}

func arrayIndex(key string, length int) (int, bool) {
	if key == "" || key[0] < '0' || key[0] > '9' || (len(key) > 1 && key[0] == '0') {
		return 0, false
	}
	position, err := strconv.Atoi(key)
	if err != nil || position < 0 || position >= length {
		return 0, false
	}
	return position, true
}

func reflectStep(value reflect.Value, key string) (any, bool) {
	if value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return nil, false
		}
		return step(value.Elem().Interface(), key)
	}
	switch value.Kind() {
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			return nil, false
		}
		found := value.MapIndex(reflect.ValueOf(key).Convert(value.Type().Key()))
		if !found.IsValid() {
			return nil, false
		}
		return found.Interface(), true
	case reflect.Slice, reflect.Array:
		position, ok := arrayIndex(key, value.Len())
		if !ok {
			return nil, false
		}
		return value.Index(position).Interface(), true
	}
	return nil, false
}

// With returns a copy of document with key set to value. An existing key
// keeps its position, like a JavaScript spread {...data, key: value}; a new
// key is appended. The input is never modified.
func With(document bson.D, key string, value any) bson.D {
	out := make(bson.D, 0, len(document)+1)
	replaced := false
	for _, element := range document {
		if element.Key == key {
			if !replaced {
				out = append(out, bson.E{Key: key, Value: value})
				replaced = true
			}
			continue
		}
		out = append(out, element)
	}
	if !replaced {
		out = append(out, bson.E{Key: key, Value: value})
	}
	return out
}

// Clone deep-copies nested documents and arrays so a caller can change a
// copy without touching shared payloads. Scalars are shared.
func Clone(value any) any {
	switch typed := value.(type) {
	case bson.D:
		if typed == nil {
			return bson.D(nil)
		}
		out := make(bson.D, len(typed))
		for i, element := range typed {
			out[i] = bson.E{Key: element.Key, Value: Clone(element.Value)}
		}
		return out
	case bson.M:
		if typed == nil {
			return bson.M(nil)
		}
		out := make(bson.M, len(typed))
		for key, item := range typed {
			out[key] = Clone(item)
		}
		return out
	case map[string]any:
		if typed == nil {
			return map[string]any(nil)
		}
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = Clone(item)
		}
		return out
	case bson.A:
		if typed == nil {
			return bson.A(nil)
		}
		out := make(bson.A, len(typed))
		for i, item := range typed {
			out[i] = Clone(item)
		}
		return out
	case []any:
		if typed == nil {
			return []any(nil)
		}
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = Clone(item)
		}
		return out
	}
	return value
}

// CloneD is Clone for an ordered document.
func CloneD(document bson.D) bson.D {
	cloned, _ := Clone(document).(bson.D)
	return cloned
}

func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
