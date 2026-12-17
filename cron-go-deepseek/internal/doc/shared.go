package doc

import (
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// IDString formats a decoded document identifier for logs, receipts and cache
// fields. Strings stay verbatim, ObjectIDs use their lowercase hex form and
// other values use their Stringer or fmt.Sprint representation.
func IDString(value any) string {
	switch id := value.(type) {
	case string:
		return id
	case bson.ObjectID:
		return id.Hex()
	case *bson.ObjectID:
		if id != nil {
			return id.Hex()
		}
		return ""
	case fmt.Stringer:
		return id.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(id)
	}
}

// ObjectIDHex returns the lowercase hex form of an ObjectID value or a string
// ID unchanged. Other values yield "".
func ObjectIDHex(value any) string {
	switch id := value.(type) {
	case bson.ObjectID:
		return id.Hex()
	case *bson.ObjectID:
		if id != nil {
			return id.Hex()
		}
	case string:
		return id
	}
	return ""
}

// ObjectIDValue converts an ObjectID or *ObjectID value to an ObjectID.
func ObjectIDValue(value any) (bson.ObjectID, bool) {
	switch id := value.(type) {
	case bson.ObjectID:
		return id, true
	case *bson.ObjectID:
		if id != nil {
			return *id, true
		}
	}
	return bson.ObjectID{}, false
}

// ObjectIDFromValue converts an ObjectID, *ObjectID or 24-character hex string
// to an ObjectID.
func ObjectIDFromValue(value any) (bson.ObjectID, bool) {
	if id, ok := ObjectIDValue(value); ok {
		return id, true
	}
	if text, ok := value.(string); ok {
		parsed, err := bson.ObjectIDFromHex(text)
		return parsed, err == nil
	}
	return bson.ObjectID{}, false
}

// StringSlice converts a decoded array to its string elements only, preserving
// order and returning nil when the input is not an array.
func StringSlice(value any) []string {
	items := Array(value)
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
