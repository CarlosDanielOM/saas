package domain

import (
	"context"
	"errors"
	"testing"
)

type fakeStreamOperationsDeps struct {
	events []StreamEvent
	err    error
}

func (f *fakeStreamOperationsDeps) ApplyStreamOperationsDomainEvent(_ context.Context, event StreamEvent) error {
	f.events = append(f.events, event)
	return f.err
}

func TestStreamOperationsHandlerDelegatesLifecycleEvents(t *testing.T) {
	for _, eventType := range []string{"stream.started", "stream.ended"} {
		deps := &fakeStreamOperationsDeps{}
		handler := NewStreamOperationsHandler(deps)
		envelope := streamTestEnvelope("twitch-eventsub", eventType, "canal-ñ😀")
		if err := handler.Handle(context.Background(), envelope); err != nil {
			t.Fatalf("%s err = %v", eventType, err)
		}
		if len(deps.events) != 1 || deps.events[0].Type != eventType ||
			deps.events[0].ChannelID != "canal-ñ😀" ||
			deps.events[0].StreamID != "stream-日本語" ||
			deps.events[0].Metadata["note"] != "multibyte-日本語" {
			t.Fatalf("%s events = %#v", eventType, deps.events)
		}
	}
}

func TestStreamOperationsHandlerGuardsAndChannelIdentityError(t *testing.T) {
	deps := &fakeStreamOperationsDeps{}
	handler := NewStreamOperationsHandler(deps)
	base := streamTestEnvelope("twitch-eventsub", "stream.started", "channel-1")

	testSource := base
	testSource.Source = "twitch-eventsub-test"
	if err := handler.Handle(context.Background(), testSource); err != nil {
		t.Fatalf("test source err = %v", err)
	}
	unrelated := base
	unrelated.Type = "channel.follow.received"
	if err := handler.Handle(context.Background(), unrelated); err != nil {
		t.Fatalf("unrelated err = %v", err)
	}
	wrongTopic := base
	wrongTopic.Topic = TopicActivity
	if err := handler.Handle(context.Background(), wrongTopic); err != nil {
		t.Fatalf("wrong topic err = %v", err)
	}
	wrongSchema := base
	wrongSchema.SchemaVersion = 2
	if err := handler.Handle(context.Background(), wrongSchema); err != nil {
		t.Fatalf("wrong schema err = %v", err)
	}
	if len(deps.events) != 0 {
		t.Fatalf("guarded events reached deps: %d", len(deps.events))
	}

	missingChannel := base
	missingChannel.ChannelID = ""
	if err := handler.Handle(context.Background(), missingChannel); err == nil ||
		err.Error() != "Stream operations require a channel identity" {
		t.Fatalf("missing channel err = %v", err)
	}
	if err := NewStreamOperationsHandler(nil).Handle(context.Background(), base); err != nil {
		t.Fatalf("nil deps err = %v", err)
	}
}

func TestStreamOperationsHandlerPropagatesProviderErrors(t *testing.T) {
	want := errors.New("Reconciling channel editors failed: Refresh unavailable 😀")
	deps := &fakeStreamOperationsDeps{err: want}
	handler := NewStreamOperationsHandler(deps)
	envelope := streamTestEnvelope("twitch-eventsub", "stream.ended", "channel-1")
	if err := handler.Handle(context.Background(), envelope); !errors.Is(err, want) {
		t.Fatalf("err = %v, want provider error", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	deps = &fakeStreamOperationsDeps{}
	handler = NewStreamOperationsHandler(deps)
	if err := handler.Handle(canceled, envelope); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	if len(deps.events) != 0 {
		t.Fatalf("canceled context still called deps")
	}
}
