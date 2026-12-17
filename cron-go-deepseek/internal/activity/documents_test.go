package activity

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestDecodeActivityRowPreservesDefaultsAndOrder(t *testing.T) {
	sessionID := bson.NewObjectID()
	at := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	raw := bson.M{
		"_id":        "receipt-1",
		"channelID":  "123",
		"session_id": sessionID,
		"occurredAt": at,
		"expiresAt":  at.Add(time.Hour),
		"offset":     10.0,
		"kind":       "message",
		"actor":      "viewer",
		"emotes": bson.A{
			bson.M{"key": "twitch:25", "label": "Kappa", "count": 2.0},
			bson.M{"key": "twitch:44", "label": "ñ😀"},
		},
	}
	row := DecodeActivityRow(raw)
	if row.ID != "receipt-1" || row.ChannelID != "123" || row.SessionID != sessionID || row.Offset != 10 || row.Kind != "message" {
		t.Fatalf("row = %+v", row)
	}
	if row.HasValue {
		t.Fatal("missing value must keep presence false")
	}
	if len(row.Emotes) != 2 || row.Emotes[0].Count != 2 || row.Emotes[1].Key != "twitch:44" || row.Emotes[1].Count != 0 {
		t.Fatalf("emotes = %+v", row.Emotes)
	}
	raw["value"] = 0.0
	row = DecodeActivityRow(raw)
	if !row.HasValue || row.Value != 0 {
		t.Fatalf("zero value presence = %v %v", row.HasValue, row.Value)
	}
}

func TestOptionalTimeDistinguishesMissingFromEpoch(t *testing.T) {
	epoch := time.UnixMilli(0).UTC()
	if got := OptionalTime(bson.M{"t": epoch}, "t"); got == nil || !got.Equal(epoch) {
		t.Fatalf("epoch pointer = %v", got)
	}
	if got := OptionalTime(bson.M{"t": bson.DateTime(epoch.UnixMilli())}, "t"); got == nil || !got.Equal(epoch) {
		t.Fatalf("bson datetime pointer = %v", got)
	}
	if got := OptionalTime(bson.M{"t": nil}, "t"); got != nil {
		t.Fatalf("null time = %v", got)
	}
	if got := OptionalTime(bson.M{}, "t"); got != nil {
		t.Fatalf("missing time = %v", got)
	}
}

func TestDuplicateKeyHelpers(t *testing.T) {
	valueBulk := mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Code: 11000}}}}
	ptrBulk := &valueBulk
	if !IsOnlyDuplicateKeyWriteErrors(valueBulk) || !IsOnlyDuplicateKeyWriteErrors(ptrBulk) {
		t.Fatal("all-11000 bulk errors must be ignored")
	}
	mixed := mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{
		{WriteError: mongo.WriteError{Code: 11000}},
		{WriteError: mongo.WriteError{Code: 121}},
	}}
	if IsOnlyDuplicateKeyWriteErrors(mixed) {
		t.Fatal("mixed bulk errors must propagate")
	}
	if IsOnlyDuplicateKeyWriteErrors(mongo.BulkWriteException{}) {
		t.Fatal("empty writeErrors must propagate")
	}
	if !HasErrorCode(mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000}}}, 11000) {
		t.Fatal("value WriteException must expose code 11000")
	}
	if HasErrorCode(mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 121}}}, 11000) {
		t.Fatal("other codes must not match")
	}
}
