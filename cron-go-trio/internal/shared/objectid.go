package shared

import (
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ObjectIDString accepts only BSON ObjectIDs and literal strings.
func ObjectIDString(v any) string {
	switch id := v.(type) {
	case bson.ObjectID:
		return id.Hex()
	case string:
		return id
	}
	return ""
}

// FormatDocumentID also accepts pointers and preserves the daily workers'
// fallback formatting for unexpected ID types.
func FormatDocumentID(v any) string {
	switch id := v.(type) {
	case bson.ObjectID, string:
		return ObjectIDString(id)
	case *bson.ObjectID:
		if id != nil {
			return id.Hex()
		}
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}
