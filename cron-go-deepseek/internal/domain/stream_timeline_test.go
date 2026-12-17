package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeStreamTimelineDeps struct {
	events []StreamEvent
	err    error
}

func (f *fakeStreamTimelineDeps) ApplyTimelineDomainEvent(_ context.Context, event StreamEvent) error {
	f.events = append(f.events, event)
	return f.err
}

func streamTestEnvelope(source, eventType, channelID string) Envelope {
	now := time.Date(2026, 12, 17, 10, 11, 12, 345000000, time.UTC)
	return Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      "twitch-eventsub:receipt-ñ😀:" + eventType,
		Source:        source,
		SourceEventID: "receipt-ñ😀",
		Type:          eventType,
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     channelID,
		StreamID:      "stream-日本語",
		OccurredAt:    now,
		JournaledAt:   now.Add(time.Second),
		ExpiresAt:     now.Add(24 * time.Hour),
		Payload: bson.M{
			"event": bson.M{
				"user_name": "Ñandú😀",
				"bits":      42,
			},
		},
		Metadata: bson.M{
			"originalEventType": "channel.cheer",
			"note":              "multibyte-日本語",
		},
	}
}

func TestStreamTimelineHandlerDelegatesMatchingEventWithUTF8Fields(t *testing.T) {
	deps := &fakeStreamTimelineDeps{}
	handler := NewStreamTimelineHandler(deps)
	envelope := streamTestEnvelope("twitch-eventsub", "channel.bits.received", "canal-ñ😀")
	if err := handler.Handle(context.Background(), envelope); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	if len(deps.events) != 1 {
		t.Fatalf("events = %d, want 1", len(deps.events))
	}
	got := deps.events[0]
	if got.ID != envelope.ID || got.EventKey != envelope.EventKey || got.ChannelID != "canal-ñ😀" ||
		got.StreamID != "stream-日本語" || got.Topic != TopicChannel || got.SchemaVersion != 1 ||
		!got.OccurredAt.Equal(envelope.OccurredAt) || !got.JournaledAt.Equal(envelope.JournaledAt) ||
		!got.ExpiresAt.Equal(envelope.ExpiresAt) {
		t.Fatalf("converted event = %#v", got)
	}
	if got.Payload["event"].(bson.M)["user_name"] != "Ñandú😀" {
		t.Fatalf("payload lost UTF-8 value: %#v", got.Payload)
	}
	if got.Metadata["note"] != "multibyte-日本語" {
		t.Fatalf("metadata lost UTF-8 value: %#v", got.Metadata)
	}
}

func TestStreamTimelineHandlerGuards(t *testing.T) {
	deps := &fakeStreamTimelineDeps{}
	handler := NewStreamTimelineHandler(deps)
	base := streamTestEnvelope("twitch-eventsub", "channel.follow.received", "channel-1")

	cases := []Envelope{}
	testSource := base
	testSource.Source = "twitch-eventsub-test"
	cases = append(cases, testSource)
	noChannel := base
	noChannel.ChannelID = ""
	cases = append(cases, noChannel)
	wrongTopic := base
	wrongTopic.Topic = TopicDomain
	cases = append(cases, wrongTopic)
	wrongSchema := base
	wrongSchema.SchemaVersion = 2
	cases = append(cases, wrongSchema)
	unhandledType := base
	unhandledType.Type = "stream.started"
	cases = append(cases, unhandledType)
	unrelatedSource := base
	unrelatedSource.Source = "polar-webhook"
	cases = append(cases, unrelatedSource)

	for i, envelope := range cases {
		if err := handler.Handle(context.Background(), envelope); err != nil {
			t.Fatalf("case %d error: %v", i, err)
		}
	}
	if len(deps.events) != 0 {
		t.Fatalf("guarded events reached deps: %d", len(deps.events))
	}
	if err := NewStreamTimelineHandler(nil).Handle(context.Background(), base); err != nil {
		t.Fatalf("nil deps error: %v", err)
	}
}

func TestStreamTimelineHandlerPropagatesDependencyAndContextErrors(t *testing.T) {
	want := errors.New("provider unavailable ñ")
	deps := &fakeStreamTimelineDeps{err: want}
	handler := NewStreamTimelineHandler(deps)
	envelope := streamTestEnvelope("twitch-eventsub", "channel.raid.received", "channel-1")
	if err := handler.Handle(context.Background(), envelope); !errors.Is(err, want) {
		t.Fatalf("err = %v, want dependency error", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	deps = &fakeStreamTimelineDeps{}
	handler = NewStreamTimelineHandler(deps)
	if err := handler.Handle(canceled, envelope); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	if len(deps.events) != 0 {
		t.Fatalf("canceled context still called deps")
	}
}
