package domain

import (
	"context"
	"errors"
	"testing"
)

type fakeStreamAnalyticsDeps struct {
	events []StreamEvent
	err    error
}

func (f *fakeStreamAnalyticsDeps) ApplyStreamAnalyticsDomainEvent(_ context.Context, event StreamEvent) error {
	f.events = append(f.events, event)
	return f.err
}

func TestStreamAnalyticsHandlerDelegatesHandledTypes(t *testing.T) {
	handled := []string{
		"channel.bits.received",
		"channel.follow.received",
		"channel.subscription.received",
		"channel.subscription.gifted",
		"channel.subscription.ended",
		"stream.started",
		"stream.ended",
	}
	for _, eventType := range handled {
		deps := &fakeStreamAnalyticsDeps{}
		handler := NewStreamAnalyticsHandler(deps)
		envelope := streamTestEnvelope("twitch-eventsub", eventType, "canal-ñ😀")
		if err := handler.Handle(context.Background(), envelope); err != nil {
			t.Fatalf("%s error: %v", eventType, err)
		}
		if len(deps.events) != 1 || deps.events[0].Type != eventType ||
			deps.events[0].ChannelID != "canal-ñ😀" ||
			deps.events[0].Metadata["note"] != "multibyte-日本語" {
			t.Fatalf("%s converted events = %#v", eventType, deps.events)
		}
	}
}

func TestStreamAnalyticsHandlerGuardsAndChannelIdentityError(t *testing.T) {
	deps := &fakeStreamAnalyticsDeps{}
	handler := NewStreamAnalyticsHandler(deps)
	base := streamTestEnvelope("twitch-eventsub", "channel.follow.received", "channel-1")

	testSource := base
	testSource.Source = "twitch-eventsub-test"
	if err := handler.Handle(context.Background(), testSource); err != nil {
		t.Fatalf("test source err = %v", err)
	}
	wrongTopic := base
	wrongTopic.Topic = TopicDomain
	if err := handler.Handle(context.Background(), wrongTopic); err != nil {
		t.Fatalf("wrong topic err = %v", err)
	}
	wrongSchema := base
	wrongSchema.SchemaVersion = 2
	if err := handler.Handle(context.Background(), wrongSchema); err != nil {
		t.Fatalf("wrong schema err = %v", err)
	}
	unhandled := base
	unhandled.Type = "channel.chat.notification"
	if err := handler.Handle(context.Background(), unhandled); err != nil {
		t.Fatalf("unhandled err = %v", err)
	}
	if len(deps.events) != 0 {
		t.Fatalf("guarded events reached deps: %d", len(deps.events))
	}

	missingChannel := base
	missingChannel.ChannelID = ""
	if err := handler.Handle(context.Background(), missingChannel); err == nil ||
		err.Error() != "Stream analytics requires a channel identity" {
		t.Fatalf("missing channel err = %v", err)
	}
	if err := NewStreamAnalyticsHandler(nil).Handle(context.Background(), base); err != nil {
		t.Fatalf("nil deps err = %v", err)
	}
}

func TestStreamAnalyticsHandlerPropagatesPrerequisiteAndProviderErrors(t *testing.T) {
	missing := &PrerequisiteMissingError{Prerequisite: "metric-session:canal-ñ😀:2026-12-17T10:11:12.345Z"}
	deps := &fakeStreamAnalyticsDeps{err: missing}
	handler := NewStreamAnalyticsHandler(deps)
	envelope := streamTestEnvelope("twitch-eventsub", "channel.bits.received", "canal-ñ😀")
	err := handler.Handle(context.Background(), envelope)
	var got *PrerequisiteMissingError
	if !errors.As(err, &got) || got.Prerequisite != missing.Prerequisite {
		t.Fatalf("err = %v, want prerequisite %q", err, missing.Prerequisite)
	}

	providerErr := errors.New("provider unavailable 日本")
	deps = &fakeStreamAnalyticsDeps{err: providerErr}
	handler = NewStreamAnalyticsHandler(deps)
	if err := handler.Handle(context.Background(), envelope); !errors.Is(err, providerErr) {
		t.Fatalf("err = %v, want provider error", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	deps = &fakeStreamAnalyticsDeps{}
	handler = NewStreamAnalyticsHandler(deps)
	if err := handler.Handle(canceled, envelope); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	if len(deps.events) != 0 {
		t.Fatalf("canceled context still called deps")
	}
}
