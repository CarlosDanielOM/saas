package domain

import (
	"context"
	"errors"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeGoalsDeps struct {
	channelCalls []fakeChannelGoalCall
	customCalls  []fakeCustomGoalCall
	channelErr   error
	customErr    error
}

type fakeChannelGoalCall struct {
	source, channelID, eventKey, eventType, originalEventType string
	occurredAt, journaledAt, expiresAt                        time.Time
	payload                                                   any
}

type fakeCustomGoalCall struct {
	source, eventType, topic, channelID, eventKey string
	occurredAt, journaledAt, expiresAt            time.Time
	payload                                       bson.M
}

func (f *fakeGoalsDeps) ApplyChannelGoalEvent(
	_ context.Context,
	source, channelID, eventKey, eventType, originalEventType string,
	occurredAt, journaledAt, expiresAt time.Time,
	eventPayload any,
) error {
	f.channelCalls = append(f.channelCalls, fakeChannelGoalCall{
		source: source, channelID: channelID, eventKey: eventKey, eventType: eventType,
		originalEventType: originalEventType, occurredAt: occurredAt, journaledAt: journaledAt,
		expiresAt: expiresAt, payload: eventPayload,
	})
	return f.channelErr
}

func (f *fakeGoalsDeps) ApplyCustomGoalEvent(
	_ context.Context,
	source, eventType, topic, channelID, eventKey string,
	occurredAt, journaledAt, expiresAt time.Time,
	payload bson.M,
) error {
	f.customCalls = append(f.customCalls, fakeCustomGoalCall{
		source: source, eventType: eventType, topic: topic, channelID: channelID, eventKey: eventKey,
		occurredAt: occurredAt, journaledAt: journaledAt, expiresAt: expiresAt, payload: payload,
	})
	return f.customErr
}

func TestChannelGoalsHandlerDispatchAndGuards(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)
	deps := &fakeGoalsDeps{}
	handler := NewChannelGoalsHandler(deps)
	rawEvent := bson.M{"bits": float64(5), "text": "ñ😀"}
	event := Envelope{
		EventKey:      "event-key",
		Source:        "twitch-eventsub",
		Type:          "channel.bits.received",
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "123",
		OccurredAt:    now,
		JournaledAt:   now,
		ExpiresAt:     expires,
		Payload:       bson.M{"event": rawEvent},
		Metadata:      bson.M{"originalEventType": "channel.cheer"},
	}
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	if len(deps.channelCalls) != 1 {
		t.Fatalf("channel calls = %d, want 1", len(deps.channelCalls))
	}
	call := deps.channelCalls[0]
	if call.source != "twitch-eventsub" || call.channelID != "123" || call.eventKey != "event-key" ||
		call.eventType != "channel.bits.received" || call.originalEventType != "channel.cheer" ||
		!call.occurredAt.Equal(now) || !call.journaledAt.Equal(now) || !call.expiresAt.Equal(expires) {
		t.Fatalf("call = %#v", call)
	}
	payload, ok := call.payload.(bson.M)
	if !ok || payload["text"] != "ñ😀" || !utf8.ValidString(payload["text"].(string)) {
		t.Fatalf("payload = %#v", call.payload)
	}

	// Numeric metadata.originalEventType uses String() coercion.
	event.Metadata = bson.M{"originalEventType": float64(42)}
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if deps.channelCalls[1].originalEventType != "42" {
		t.Fatalf("numeric originalEventType = %q", deps.channelCalls[1].originalEventType)
	}

	// Static source/topic/schema/type/channel guards return nil without calling the dependency.
	guarded := []Envelope{
		{Source: "twitch-eventsub-test", Topic: TopicChannel, SchemaVersion: 1, ChannelID: "123", Type: "channel.follow.received", Payload: bson.M{"event": bson.M{}}},
		{Source: "twitch-eventsub", Topic: TopicDomain, SchemaVersion: 1, ChannelID: "123", Type: "channel.follow.received", Payload: bson.M{"event": bson.M{}}},
		{Source: "twitch-eventsub", Topic: TopicChannel, SchemaVersion: 2, ChannelID: "123", Type: "channel.follow.received", Payload: bson.M{"event": bson.M{}}},
		{Source: "twitch-eventsub", Topic: TopicChannel, SchemaVersion: 1, ChannelID: "", Type: "channel.follow.received", Payload: bson.M{"event": bson.M{}}},
		{Source: "twitch-eventsub", Topic: TopicChannel, SchemaVersion: 1, ChannelID: "123", Type: "channel.raid.received", Payload: bson.M{"event": bson.M{}}},
	}
	for _, invalid := range guarded {
		if err := handler.Handle(context.Background(), invalid); err != nil {
			t.Fatalf("guard error: %v", err)
		}
	}
	if len(deps.channelCalls) != 2 {
		t.Fatalf("guards called dependency: %d calls", len(deps.channelCalls))
	}

	// Missing payload.event is passed through as nil so the client applies the
	// baseline object() validation.
	if err := handler.Handle(context.Background(), Envelope{
		Source: "twitch-eventsub", Topic: TopicChannel, SchemaVersion: 1, ChannelID: "123", Type: "channel.follow.received",
	}); err != nil {
		t.Fatal(err)
	}
	if deps.channelCalls[2].payload != nil {
		t.Fatalf("missing payload.event = %#v, want nil", deps.channelCalls[2].payload)
	}

	// Dependency errors propagate.
	want := errors.New("database unavailable")
	deps.channelErr = want
	if err := handler.Handle(context.Background(), event); !errors.Is(err, want) {
		t.Fatalf("dependency error = %v", err)
	}
	// Nil dependencies are inert for matching events.
	if err := NewChannelGoalsHandler(nil).Handle(context.Background(), event); err != nil {
		t.Fatalf("nil deps error: %v", err)
	}
}

func TestGoalCustomContributionsHandlerDispatchAndGuards(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)
	deps := &fakeGoalsDeps{}
	handler := NewGoalCustomContributionsHandler(deps)
	payload := bson.M{"itemKey": "sticker", "quantity": float64(3)}
	event := Envelope{
		EventKey:      "key-ñ😀",
		Source:        "goals-custom",
		Type:          "goal.item.added",
		Topic:         TopicDomain,
		SchemaVersion: 1,
		ChannelID:     "123",
		OccurredAt:    now,
		JournaledAt:   now,
		ExpiresAt:     expires,
		Payload:       payload,
	}
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	if len(deps.customCalls) != 1 {
		t.Fatalf("custom calls = %d, want 1", len(deps.customCalls))
	}
	call := deps.customCalls[0]
	if call.source != "goals-custom" || call.eventType != "goal.item.added" || call.topic != "domain" ||
		call.channelID != "123" || call.eventKey != "key-ñ😀" ||
		!call.occurredAt.Equal(now) || !call.journaledAt.Equal(now) || !call.expiresAt.Equal(expires) {
		t.Fatalf("call = %#v", call)
	}
	if call.payload["itemKey"] != "sticker" || call.payload["quantity"] != float64(3) {
		t.Fatalf("payload = %#v", call.payload)
	}
	guards := []Envelope{
		{Source: "twitch-eventsub", Type: "goal.item.added", Topic: TopicDomain, SchemaVersion: 1, ChannelID: "123", Payload: payload},
		{Source: "goals-custom", Type: "goal.item.updated", Topic: TopicDomain, SchemaVersion: 1, ChannelID: "123", Payload: payload},
		{Source: "goals-custom", Type: "goal.item.added", Topic: TopicChannel, SchemaVersion: 1, ChannelID: "123", Payload: payload},
		{Source: "goals-custom", Type: "goal.item.added", Topic: TopicDomain, SchemaVersion: 2, ChannelID: "123", Payload: payload},
		{Source: "goals-custom", Type: "goal.item.added", Topic: TopicDomain, SchemaVersion: 1, ChannelID: "", Payload: payload},
	}
	for _, invalid := range guards {
		if err := handler.Handle(context.Background(), invalid); err != nil {
			t.Fatalf("guard error: %v", err)
		}
	}
	if len(deps.customCalls) != 1 {
		t.Fatalf("guards called dependency: %d calls", len(deps.customCalls))
	}
	want := errors.New("journal unavailable")
	deps.customErr = want
	if err := handler.Handle(context.Background(), event); !errors.Is(err, want) {
		t.Fatalf("dependency error = %v", err)
	}
	if err := NewGoalCustomContributionsHandler(nil).Handle(context.Background(), event); err != nil {
		t.Fatalf("nil deps error: %v", err)
	}
}
