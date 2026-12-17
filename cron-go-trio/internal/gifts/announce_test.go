package gifts

import (
	"encoding/json"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestAnnouncementReceiptBSON(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name    string
		result  ChatResult
		present bool
		want    any
	}{
		{"empty result", ChatResult{}, false, nil},
		{"missing id", ChatResult{Data: json.RawMessage(`{"is_sent":true}`)}, false, nil},
		{"null", ChatResult{Data: json.RawMessage(`{"message_id":null}`)}, true, nil},
		{"empty string", ChatResult{Data: json.RawMessage(`{"message_id":""}`)}, true, ""},
		{"message id", ChatResult{MessageID: "ack"}, true, "ack"},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := paidGift(now)
			g.Status, g.DeliveredAt = StatusDelivered, now
			w := newWorld(t, g)
			w.now = now
			w.chatReply = test.result
			var receipt bson.M
			w.store.onUpdate = func(_ *Gift, p Patch) {
				raw, err := bson.Marshal(storable(p, now))
				if err != nil {
					t.Fatal(err)
				}
				var fields bson.M
				if err := bson.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				if fields["announcedAt"] != nil {
					receipt = fields
				}
			}
			if r := w.process(); !r.Processed || r.Failed {
				t.Fatal(r)
			}
			value, present := receipt["announcementMessageId"]
			if present != test.present || value != test.want || receipt["lastError"] != "" || receipt["updatedAt"] != bson.NewDateTimeFromTime(now) ||
				receipt["announcedAt"] != bson.NewDateTimeFromTime(now) {
				t.Fatal(receipt)
			}
		})
	}
}

func TestGiftWriteIdentityAndDefaults(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	userID := bson.NewObjectID()
	filter := RecipientLinkFilter(userID, "customer")
	owners := filter["$or"].(bson.A)
	if filter["_id"] != userID || len(owners) != 3 {
		t.Fatal(filter)
	}
	for i, want := range []any{nil, "", "customer"} {
		if got, ok := owners[i].(bson.M)["polar_sh_customer_id"]; !ok || got != want {
			t.Fatal(filter)
		}
	}
	fence := Fence(giftID, "lease", now)
	if fence["_id"] != giftID || fence["leaseToken"] != "lease" || fence["leaseUntil"].(bson.M)["$gt"] != now {
		t.Fatal(fence)
	}
	delivered := ClaimFilter(now)["$and"].(bson.A)[1].(bson.M)["$or"].(bson.A)[1].(bson.M)
	if delivered["status"] != StatusDelivered || delivered["announcedAt"].(bson.M)["$exists"] != false ||
		delivered["announcementStoppedAt"].(bson.M)["$exists"] != false {
		t.Fatal(delivered)
	}

	// The zero value of a missing account must never authorize an empty destination.
	g := paidGift(now)
	g.Status, g.DeliveredAt, g.RecipientChannelID = StatusDelivered, now, ""
	w := newWorld(t, g)
	w.now = now
	w.recipient.Accounts = nil
	if r := w.process(); !r.Failed || g.AnnouncementAttempts != 0 || len(w.chat) != 0 {
		t.Fatal(r, g)
	}
}
