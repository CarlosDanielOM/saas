package domain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeOverlayInteractionsDeps struct {
	events []OverlayInteractionEvent
	err    error
}

func (f *fakeOverlayInteractionsDeps) ApplyOverlayInteractionEvent(_ context.Context, event OverlayInteractionEvent) error {
	f.events = append(f.events, event)
	return f.err
}

func overlayTestEnvelope(eventType, subscriptionType string) Envelope {
	occurred := time.Date(2026, 12, 17, 10, 11, 12, 345000000, time.UTC)
	return Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      "twitch-eventsub:receipt-ñ😀:" + eventType,
		Source:        "twitch-eventsub",
		SourceEventID: "receipt-ñ😀",
		Type:          eventType,
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "canal-ñ😀",
		OccurredAt:    occurred,
		JournaledAt:   occurred.Add(time.Second),
		ExpiresAt:     occurred.Add(24 * time.Hour),
		Payload: bson.M{
			"subscription": bson.M{
				"type":    subscriptionType,
				"version": "1",
				"id":      "subscription-日本語",
			},
			"event": bson.M{
				"id":         "poll-ñ😀",
				"title":      "¿Elegir? 😀",
				"started_at": "2026-12-17T10:00:00Z",
				"ends_at":    "2026-12-17T10:30:00Z",
				"choices": bson.A{
					bson.M{"id": "a", "title": "Sí ñ", "votes": 0},
					bson.M{"id": "b", "title": "No 日本語", "votes": 0},
				},
			},
		},
		Metadata: bson.M{
			"messageTimestamp": "2026-12-17T10:00:00.000Z",
			"note":             "multibyte-日本語",
		},
	}
}

func TestOverlayInteractionsHandlerDelegatesWithUTF8DTO(t *testing.T) {
	deps := &fakeOverlayInteractionsDeps{}
	handler := NewOverlayInteractionsHandler(deps)
	envelope := overlayTestEnvelope("channel.poll.began", "channel.poll.begin")
	if err := handler.Handle(context.Background(), envelope); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	if len(deps.events) != 1 {
		t.Fatalf("events = %d, want 1", len(deps.events))
	}
	got := deps.events[0]
	if got.ChannelID != "canal-ñ😀" || got.SourceEventID != "receipt-ñ😀" ||
		got.SubscriptionType != "channel.poll.begin" || got.Timestamp != "2026-12-17T10:00:00.000Z" {
		t.Fatalf("converted event = %#v", got)
	}
	if got.Event["title"] != "¿Elegir? 😀" || got.Event["id"] != "poll-ñ😀" {
		t.Fatalf("event payload lost UTF-8: %#v", got.Event)
	}
	if got.Event["started_at"] != "2026-12-17T10:00:00Z" {
		t.Fatalf("event payload fields = %#v", got.Event)
	}
}

func TestOverlayInteractionsHandlerTimestampFallback(t *testing.T) {
	for _, name := range []string{"missing", "empty"} {
		deps := &fakeOverlayInteractionsDeps{}
		handler := NewOverlayInteractionsHandler(deps)
		envelope := overlayTestEnvelope("channel.poll.began", "channel.poll.begin")
		if name == "missing" {
			delete(envelope.Metadata, "messageTimestamp")
		} else {
			envelope.Metadata["messageTimestamp"] = ""
		}
		if err := handler.Handle(context.Background(), envelope); err != nil {
			t.Fatalf("%s Handle error: %v", name, err)
		}
		if len(deps.events) != 1 || deps.events[0].Timestamp != "2026-12-17T10:11:12.345Z" {
			t.Fatalf("%s timestamp = %#v", name, deps.events)
		}
	}
}

func TestOverlayInteractionsHandlerDelegatesAllCanonicalTypes(t *testing.T) {
	subscriptions := map[string]string{
		"channel.poll.began":         "channel.poll.begin",
		"channel.poll.updated":       "channel.poll.progress",
		"channel.poll.ended":         "channel.poll.end",
		"channel.prediction.began":   "channel.prediction.begin",
		"channel.prediction.updated": "channel.prediction.progress",
		"channel.prediction.locked":  "channel.prediction.lock",
		"channel.prediction.ended":   "channel.prediction.end",
		"channel.hype_train.began":   "channel.hype_train.begin",
		"channel.hype_train.updated": "channel.hype_train.progress",
		"channel.hype_train.ended":   "channel.hype_train.end",
		"channel.ad_break.began":     "channel.ad_break.begin",
		"channel.goal.began":         "channel.goal.begin",
		"channel.goal.updated":       "channel.goal.progress",
		"channel.goal.ended":         "channel.goal.end",
	}
	for canonical, original := range subscriptions {
		deps := &fakeOverlayInteractionsDeps{}
		handler := NewOverlayInteractionsHandler(deps)
		envelope := overlayTestEnvelope(canonical, original)
		if err := handler.Handle(context.Background(), envelope); err != nil {
			t.Fatalf("%s error: %v", canonical, err)
		}
		if len(deps.events) != 1 || deps.events[0].SubscriptionType != original {
			t.Fatalf("%s events = %#v", canonical, deps.events)
		}
	}
}

func TestOverlayInteractionsHandlerGuards(t *testing.T) {
	deps := &fakeOverlayInteractionsDeps{}
	handler := NewOverlayInteractionsHandler(deps)
	base := overlayTestEnvelope("channel.poll.began", "channel.poll.begin")
	cases := []Envelope{}
	testSource := base
	testSource.Source = "twitch-eventsub-test"
	cases = append(cases, testSource)
	polar := base
	polar.Source = "polar-webhook"
	cases = append(cases, polar)
	wrongTopic := base
	wrongTopic.Topic = TopicDomain
	cases = append(cases, wrongTopic)
	wrongSchema := base
	wrongSchema.SchemaVersion = 2
	cases = append(cases, wrongSchema)
	noChannel := base
	noChannel.ChannelID = ""
	cases = append(cases, noChannel)
	unhandledType := base
	unhandledType.Type = "channel.follow.received"
	cases = append(cases, unhandledType)
	for i, envelope := range cases {
		if err := handler.Handle(context.Background(), envelope); err != nil {
			t.Fatalf("case %d error: %v", i, err)
		}
	}
	if len(deps.events) != 0 {
		t.Fatalf("guarded events reached deps: %d", len(deps.events))
	}
	if err := NewOverlayInteractionsHandler(nil).Handle(context.Background(), base); err != nil {
		t.Fatalf("nil deps error: %v", err)
	}
}

func TestOverlayInteractionsHandlerRejectsMissingSubscriptionAndPropagatesErrors(t *testing.T) {
	deps := &fakeOverlayInteractionsDeps{}
	handler := NewOverlayInteractionsHandler(deps)
	missing := overlayTestEnvelope("channel.poll.began", "channel.poll.begin")
	delete(missing.Payload, "subscription")
	if err := handler.Handle(context.Background(), missing); err == nil {
		t.Fatalf("missing subscription error = nil")
	}
	if len(deps.events) != 0 {
		t.Fatalf("malformed event reached deps")
	}

	want := errors.New("provider unavailable ñ😀")
	deps = &fakeOverlayInteractionsDeps{err: want}
	handler = NewOverlayInteractionsHandler(deps)
	if err := handler.Handle(context.Background(), overlayTestEnvelope("channel.poll.began", "channel.poll.begin")); !errors.Is(err, want) {
		t.Fatalf("err = %v, want dependency error", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	deps = &fakeOverlayInteractionsDeps{}
	handler = NewOverlayInteractionsHandler(deps)
	if err := handler.Handle(canceled, overlayTestEnvelope("channel.poll.began", "channel.poll.begin")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	if len(deps.events) != 0 {
		t.Fatalf("canceled context still called deps")
	}
}

func TestOverlayInteractionsPolicyAgeAndReplay(t *testing.T) {
	policy := OverlayInteractionsPolicy()
	if policy.Consumer != OverlayInteractionsConsumer && policy.Consumer != "overlay-interactions-v1" {
		t.Fatalf("consumer = %q", policy.Consumer)
	}
	if OverlayInteractionMaxAgeMs != 86_400_000 || policy.MaxEventAgeMs == nil || *policy.MaxEventAgeMs != 86_400_000 {
		t.Fatalf("max age = %#v", policy.MaxEventAgeMs)
	}
	if policy.AdminReplay || OverlayInteractionsAdminReplay {
		t.Fatalf("admin replay must be disabled")
	}
	if len(policy.SchemaVersions) != 1 || policy.SchemaVersions[0] != 1 {
		t.Fatalf("schema versions = %#v", policy.SchemaVersions)
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	base := Envelope{
		Source:        "twitch-eventsub",
		Type:          "channel.poll.began",
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "canal-ñ😀",
		OccurredAt:    now.Add(-24 * time.Hour),
		JournaledAt:   now.Add(-time.Hour),
		ExpiresAt:     now.Add(71 * time.Hour),
	}
	decision := EvaluateDeliveryPolicy(policy, base, now)
	if decision.Status != "skipped" || !strings.Contains(decision.Reason, "Event exceeds maxEventAgeMs 86400000") {
		t.Fatalf("exact boundary decision = %#v", decision)
	}
	fresh := base
	fresh.OccurredAt = now.Add(-24*time.Hour + time.Millisecond)
	if decision := EvaluateDeliveryPolicy(policy, fresh, now); decision.Status != "eligible" {
		t.Fatalf("fresh decision = %#v", decision)
	}
	futureOccurrence := base
	futureOccurrence.OccurredAt = now.Add(time.Hour)
	futureOccurrence.JournaledAt = now.Add(-24 * time.Hour)
	if decision := EvaluateDeliveryPolicy(policy, futureOccurrence, now); decision.Status != "skipped" {
		t.Fatalf("future occurrence with old journal decision = %#v", decision)
	}
	wrongSchema := fresh
	wrongSchema.SchemaVersion = 2
	if decision := EvaluateDeliveryPolicy(policy, wrongSchema, now); decision.Status != "dead" {
		t.Fatalf("schema decision = %#v", decision)
	}
	if CanAdminReplay(&policy, &fresh, now) {
		t.Fatalf("ephemeral consumer must not be admin-replayable")
	}
}
