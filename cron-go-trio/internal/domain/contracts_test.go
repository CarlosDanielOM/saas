package domain

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func followEvent() Event {
	now := time.Date(2026, 9, 5, 12, 0, 0, 123000000, time.UTC)
	return Event{ID: bson.NewObjectID(), Source: "twitch-eventsub", SourceEventID: "🦉/1", Topic: "channel", SchemaVersion: 1,
		Type: "channel.follow.received", ChannelID: "42", EventKey: "twitch-eventsub:%F0%9F%A6%89%2F1:channel.follow.received",
		OccurredAt: now, JournaledAt: now, ExpiresAt: now.Add(90 * 24 * time.Hour),
		Subject:  bson.M{"provider": "twitch", "kind": "streaming-account", "id": "42"},
		Metadata: bson.M{"originalEventType": "channel.follow", "subscriptionID": "s", "subscriptionVersion": "2", "messageTimestamp": "2026-09-05T12:00:00Z"},
		Payload: bson.M{"subscription": bson.M{"type": "channel.follow", "version": "2", "id": "s"},
			"event": bson.M{"broadcaster_user_id": "42", "user_id": "9", "user_name": "東京 🌗", "followed_at": "2026-09-05T12:00:00.123456789Z"}}}
}

func expectInvalid(t *testing.T, e Event) {
	t.Helper()
	var contract *contractError
	if err := Validate(e); !errors.As(err, &contract) {
		t.Fatalf("expected permanent contract error, got %v", err)
	}
}

func TestRetainedBSONAndLegacy(t *testing.T) {
	e := followEvent()
	e.Payload["extra"] = bson.A{bson.M{"name": "Zoë"}}
	raw, err := bson.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var got Event
	if err = bson.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if err = Validate(got); err != nil {
		t.Fatal(err)
	}
	if doc(array(got.Payload["extra"])[0])["name"] != "Zoë" {
		t.Fatal("nested documents must be bson.M")
	}
	got.Subject = nil
	if err = Validate(got); err != nil {
		t.Fatal(err)
	}
	got.Metadata["durableChatHandled"] = false
	expectInvalid(t, got)
	delete(got.Metadata, "durableChatHandled")
	got.EventKey = "wrong key"
	expectInvalid(t, got)
}

func TestRejectMalformedRetainedPayload(t *testing.T) {
	for _, mutate := range []func(Event){
		func(e Event) { e.Subject["id"] = "43" },
		func(e Event) { e.Metadata["messageRetry"] = 1.5 },
		func(e Event) { doc(e.Payload["event"])["user_id"] = nil },
		func(e Event) { doc(e.Payload["event"])["followed_at"] = "2026-02-29T12:00:00Z" },
		func(e Event) { doc(e.Payload["event"])["followed_at"] = "2026-09-05T12:00:00.124Z" },
		func(e Event) { e.Payload["extra"] = math.NaN() },
		func(e Event) { e.Payload["extra"] = int64(1 << 53) },
		func(e Event) { e.Payload["extra"] = strings.Repeat("🌏", maxJSON/4) },
		func(e Event) { e.Payload["extra"] = bson.M{"constructor": true} },
		func(e Event) { e.Payload["extra"] = e.Payload },
	} {
		e := followEvent()
		mutate(e)
		expectInvalid(t, e)
	}
	e := followEvent()
	e.Payload["extra"] = strings.Repeat("🌏", maxJSON/4-500)
	if err := Validate(e); err != nil {
		t.Fatal(err)
	}
}

func TestPolarAndGoalContracts(t *testing.T) {
	e := followEvent()
	e.ChannelID = ""
	e.Source = "polar-webhook"
	e.Topic = "domain"
	e.Type = "billing.customer.state.changed"
	e.Subject = bson.M{"provider": "polar", "kind": "customer", "id": "c"}
	e.Metadata = bson.M{"originalEventType": "customer.state_changed"}
	e.Payload = bson.M{"customerId": "c", "meters": bson.A{bson.M{"meter_id": "m", "balance": -2.85}}}
	if err := Validate(e); err != nil {
		t.Fatal(err)
	}
	e.Payload["activeSubscriptions"] = bson.A{}
	expectInvalid(t, e)
	e.Payload["grantedBenefits"] = bson.A{}
	if err := Validate(e); err != nil {
		t.Fatal(err)
	}
	e.Payload["customerId"] = "different"
	expectInvalid(t, e)
	e.Source = "goals-custom"
	e.Type = "goal.item.added"
	e.ChannelID = "42"
	e.Subject = bson.M{"provider": "goals-custom", "kind": "streaming-account", "id": "42"}
	e.Payload = bson.M{"itemKey": "apples", "quantity": int32(1)}
	if err := Validate(e); err != nil {
		t.Fatal(err)
	}
	e.Payload["quantity"] = 1.1
	expectInvalid(t, e)
}

func TestRaidAndPollGuard(t *testing.T) {
	e := followEvent()
	e.ChannelID = "raider"
	e.Subject["id"] = "raider"
	e.Type = "channel.raid.sent"
	e.Metadata = bson.M{"originalEventType": "channel.raid"}
	e.Payload = bson.M{"subscription": bson.M{"type": "channel.raid", "condition": bson.M{"from_broadcaster_user_id": "raider", "to_broadcaster_user_id": ""}},
		"event": bson.M{"from_broadcaster_user_id": "raider", "to_broadcaster_user_id": "42", "viewers": 0}}
	if err := Validate(e); err != nil {
		t.Fatal(err)
	}
	e.Metadata["durableDefenseHandled"] = true
	expectInvalid(t, e)
	choices := bson.A{bson.M{"id": "a", "title": "一", "votes": 3}, bson.M{"id": "b", "title": "二", "votes": 0}}
	poll := bson.M{"choices": choices, "id": "poll", "title": "投票", "started_at": "2026-09-05T12:00:00Z", "ends_at": "2026-09-05T12:10:00Z"}
	if !interaction("channel.poll.progress", poll, "receipt") {
		t.Fatal("valid poll rejected")
	}
	doc(choices[1])["channel_points_votes"] = 1
	if interaction("channel.poll.progress", poll, "receipt") {
		t.Fatal("votes exceed total")
	}
}
