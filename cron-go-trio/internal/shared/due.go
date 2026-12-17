package shared

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// DueOrUnset returns MongoDB $or branches for an optional deadline.
// A null or missing field is ready, as is a deadline exactly equal to now.
func DueOrUnset(key string, now time.Time) bson.A {
	return bson.A{bson.M{key: nil}, bson.M{key: bson.M{"$lte": now}}}
}
