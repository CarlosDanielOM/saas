package roles

import (
	"context"
	"math"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type repository interface {
	candidates(context.Context, role, time.Time, int) ([]bson.M, error)
	remove(context.Context, role, bson.M) error
}

type mongoRepo struct{ db *mongo.Database }

func (m mongoRepo) collection(r role) *mongo.Collection {
	if r == vip {
		return m.db.Collection("vips")
	}
	return m.db.Collection("temporary_moderators")
}

func (m mongoRepo) candidates(ctx context.Context, r role, now time.Time, limit int) ([]bson.M, error) {
	projection := bson.M{"_id": 1, "channelID": 1, "userID": 1, "username": 1, "expireTimestamp": 1}
	filter := bson.M{"expireTimestamp": bson.M{"$lte": now}}
	if r == vip {
		// Legacy VIP records have no timestamp. Apply the limit before
		// interpreting either representation, like VipSchema.find({vip:true}).
		filter = bson.M{"vip": true}
		projection["expireDate"] = 1
	}
	cursor, err := m.collection(r).Find(ctx, filter, options.Find().SetProjection(projection).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var rows []bson.M
	err = cursor.All(ctx, &rows)
	return rows, err
}

func (m mongoRepo) remove(ctx context.Context, r role, row bson.M) error {
	// Do not delete a grant renewed while the provider request was in flight.
	filter := bson.M{"_id": row["_id"], "expireTimestamp": row["expireTimestamp"]}
	if r == vip {
		filter["vip"] = true
		if _, ok := row["expireDate"]; ok {
			for _, key := range []string{"year", "month", "day"} {
				path := "expireDate." + key
				filter[path] = doc.Get(row, path)
			}
		}
	}
	_, err := m.collection(r).DeleteOne(ctx, filter)
	return err
}

// VIPExpiry accepts actual BSON dates first. Legacy data uses Date(year,
// zeroBasedMonth, day, 23,59,59,999), including calendar overflow.
func VIPExpiry(row bson.M) (time.Time, bool) {
	switch at := row["expireTimestamp"].(type) {
	case time.Time:
		return at, true
	case bson.DateTime:
		return at.Time(), true
	}
	var parts [3]int
	for i, key := range []string{"year", "month", "day"} {
		v, ok := doc.Lookup(row, "expireDate", key)
		if !ok {
			return time.Time{}, false
		}
		value := doc.Number(v)
		if !doc.IsFinite(value) || math.Trunc(value) != value || math.Abs(value) > 100000001 {
			return time.Time{}, false
		}
		parts[i] = int(value)
	}
	year := parts[0]
	if year >= 0 && year <= 99 {
		year += 1900
	}
	date := time.Date(year, time.Month(parts[1]+1), parts[2], 23, 59, 59, 999000000, time.Local)
	return date, date.Year() >= -271821 && date.Year() <= 275760 && date.UnixMilli() >= -8640000000000000 && date.UnixMilli() <= 8640000000000000
}
