package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeRaidHistoryDeps struct {
	calls  []RaidHistoryEvent
	ctxs   []context.Context
	err    error
	failOn int
}

func (f *fakeRaidHistoryDeps) ApplyRaidHistoryEvent(ctx context.Context, event RaidHistoryEvent) error {
	f.calls = append(f.calls, event)
	f.ctxs = append(f.ctxs, ctx)
	if f.err != nil && (f.failOn == 0 || len(f.calls) == f.failOn) {
		return f.err
	}
	return nil
}

func raidHistoryTestEnvelope() Envelope {
	occurredAt := time.Date(2026, 9, 5, 10, 0, 0, 123000000, time.UTC)
	return Envelope{
		Source:        "twitch-eventsub",
		Topic:         TopicChannel,
		SchemaVersion: 1,
		Type:          "channel.raid.received",
		ChannelID:     "channel-ñ",
		EventKey:      "twitch:receipt-ñ:channel.raid.received",
		OccurredAt:    occurredAt,
		JournaledAt:   occurredAt.Add(time.Second),
		ExpiresAt:     occurredAt.Add(72 * time.Hour),
		Metadata:      bson.M{"durableDefenseHandled": true},
		Payload: bson.M{"event": bson.M{
			"from_broadcaster_user_id":    "raider-😀",
			"from_broadcaster_user_login": "raider-ñ",
			"from_broadcaster_user_name":  "Saqueador Ñandú 😀",
			"viewers":                     20,
		}},
	}
}

func TestRaidHistoryHandlerForwardsChannelRaidEvent(t *testing.T) {
	deps := &fakeRaidHistoryDeps{}
	handler := NewRaidHistoryHandler(deps)
	event := raidHistoryTestEnvelope()
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	if len(deps.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(deps.calls))
	}
	got := deps.calls[0]
	if got.Source != "twitch-eventsub" || got.Type != "channel.raid.received" ||
		got.ChannelID != "channel-ñ" || got.EventKey != event.EventKey ||
		!got.OccurredAt.Equal(event.OccurredAt) || !got.ExpiresAt.Equal(event.ExpiresAt) {
		t.Fatalf("forwarded event = %+v", got)
	}
	raw := got.Payload["event"].(bson.M)
	if raw["from_broadcaster_user_id"] != "raider-😀" || raw["from_broadcaster_user_name"] != "Saqueador Ñandú 😀" {
		t.Fatalf("payload not preserved: %#v", got.Payload)
	}

	// Retries forward the same journal identity again; the shared effect is
	// idempotent on its deterministic history document.
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("retry Handle error: %v", err)
	}
	if len(deps.calls) != 2 || deps.calls[1].EventKey != deps.calls[0].EventKey {
		t.Fatalf("retry calls = %+v", deps.calls)
	}
}

func TestRaidHistoryHandlerAcceptsSentRaidAndNilContext(t *testing.T) {
	deps := &fakeRaidHistoryDeps{}
	handler := NewRaidHistoryHandler(deps)
	event := raidHistoryTestEnvelope()
	event.Type = "channel.raid.sent"
	if err := handler.Handle(nil, event); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	if len(deps.calls) != 1 || deps.calls[0].Type != "channel.raid.sent" {
		t.Fatalf("calls = %+v", deps.calls)
	}
	if deps.ctxs[0] == nil {
		t.Fatal("nil context was not replaced")
	}
}

func TestRaidHistoryHandlerGuardsWithoutLoadingDeps(t *testing.T) {
	deps := &fakeRaidHistoryDeps{}
	handler := NewRaidHistoryHandler(deps)
	cases := []struct {
		name   string
		mutate func(*Envelope)
	}{
		{"test source", func(e *Envelope) { e.Source = "twitch-eventsub-test" }},
		{"foreign source", func(e *Envelope) { e.Source = "polar-webhook" }},
		{"follow type", func(e *Envelope) { e.Type = "channel.follow.received" }},
		{"bits type", func(e *Envelope) { e.Type = "channel.bits.received" }},
		{"domain topic", func(e *Envelope) { e.Topic = TopicDomain }},
		{"older schema", func(e *Envelope) { e.SchemaVersion = 0 }},
		{"newer schema", func(e *Envelope) { e.SchemaVersion = 2 }},
		{"missing channel", func(e *Envelope) { e.ChannelID = "" }},
	}
	for _, tc := range cases {
		event := raidHistoryTestEnvelope()
		tc.mutate(&event)
		if err := handler.Handle(context.Background(), event); err != nil {
			t.Fatalf("%s error: %v", tc.name, err)
		}
	}
	if len(deps.calls) != 0 {
		t.Fatalf("guarded events reached deps: %+v", deps.calls)
	}
}

func TestRaidHistoryHandlerPropagatesDependencyFailure(t *testing.T) {
	want := errors.New("raid analytics mongo unavailable")
	deps := &fakeRaidHistoryDeps{err: want}
	handler := NewRaidHistoryHandler(deps)
	err := handler.Handle(context.Background(), raidHistoryTestEnvelope())
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want dependency error", err)
	}
	if len(deps.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(deps.calls))
	}
}

func TestRaidHistoryHandlerRejectsUnconfiguredDependencies(t *testing.T) {
	event := raidHistoryTestEnvelope()
	if err := NewRaidHistoryHandler(nil).Handle(context.Background(), event); err == nil {
		t.Fatal("nil deps error = nil")
	}
	var handler *raidHistoryHandler
	if err := handler.Handle(context.Background(), event); err == nil {
		t.Fatal("nil handler error = nil")
	}
}
