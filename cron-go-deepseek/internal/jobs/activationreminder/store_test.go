package activationreminder

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestBuildUserQueryMatchesEligibilityContract(t *testing.T) {
	cutoff := time.Date(2026, 12, 14, 12, 34, 56, 789000000, time.UTC)
	query := buildUserQuery(cutoff)

	if actived, ok := query["accounts.actived"]; !ok || actived != false {
		t.Fatalf("accounts.actived = %#v, want false", actived)
	}
	createdAt, ok := query["created_at"].(bson.M)
	if !ok {
		t.Fatalf("created_at = %#v", query["created_at"])
	}
	if lt, ok := createdAt["$lt"].(time.Time); !ok || !lt.Equal(cutoff) {
		t.Fatalf("created_at $lt = %#v, want %s", createdAt["$lt"], cutoff)
	}
	reminder, ok := query["reminder_sent_at"].(bson.M)
	if !ok {
		t.Fatalf("reminder_sent_at = %#v", query["reminder_sent_at"])
	}
	inValues, ok := reminder["$in"].(bson.A)
	if !ok || len(inValues) != 2 || inValues[0] != nil || inValues[1] != nil {
		t.Fatalf("reminder_sent_at $in = %#v, want [nil, nil]", reminder["$in"])
	}
	email, ok := query["email"].(bson.M)
	if !ok {
		t.Fatalf("email = %#v", query["email"])
	}
	if exists, ok := email["$exists"].(bool); !ok || !exists {
		t.Fatalf("email $exists = %#v", email["$exists"])
	}
	if notEqual, ok := email["$ne"].(string); !ok || notEqual != "" {
		t.Fatalf("email $ne = %#v", email["$ne"])
	}
}
