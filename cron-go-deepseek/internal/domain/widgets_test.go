package domain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeWidgetActionsDeps struct {
	targets       []WidgetEventTarget
	targetErr     error
	applyErrors   map[string]error
	targetCalls   int
	targetChannel string
	applied       []string
}

func (f *fakeWidgetActionsDeps) ActiveWidgetEventTargets(ctx context.Context, channelID string) ([]WidgetEventTarget, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	f.targetCalls++
	f.targetChannel = channelID
	if f.targetErr != nil {
		return nil, f.targetErr
	}
	return f.targets, nil
}

func (f *fakeWidgetActionsDeps) ApplyWidgetEvent(ctx context.Context, target WidgetEventTarget, event Envelope) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	f.applied = append(f.applied, target.ID)
	if err := f.applyErrors[target.ID]; err != nil {
		return err
	}
	return nil
}

func widgetTestEvent(now time.Time, patch func(*Envelope)) Envelope {
	event := Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      "bits:receipt",
		Source:        "twitch-eventsub",
		SourceEventID: "receipt",
		Type:          "channel.bits.received",
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "123",
		OccurredAt:    now,
		JournaledAt:   now,
		ExpiresAt:     now.Add(24 * time.Hour),
	}
	if patch != nil {
		patch(&event)
	}
	return event
}

func TestWidgetEventEligibilityBoundaries(t *testing.T) {
	now := time.UnixMilli(1_000_000).UTC()
	activeSince := now.Add(-1000).UnixMilli()
	baseTarget := WidgetEventTarget{ID: "a", Enabled: true, Active: true, ActiveSince: &activeSince}
	event := widgetTestEvent(now, nil)
	if !WidgetEventEligible(baseTarget, event, now) {
		t.Fatal("eligible event rejected")
	}
	disabled := baseTarget
	disabled.Enabled = false
	if WidgetEventEligible(disabled, event, now) {
		t.Fatal("disabled target accepted")
	}
	inactive := baseTarget
	inactive.Active = false
	if WidgetEventEligible(inactive, event, now) {
		t.Fatal("inactive target accepted")
	}
	noBoundary := baseTarget
	noBoundary.ActiveSince = nil
	if WidgetEventEligible(noBoundary, event, now) {
		t.Fatal("legacy activeSince accepted")
	}
	historical := widgetTestEvent(now, func(e *Envelope) { e.OccurredAt = now.Add(-2000 * time.Millisecond) })
	if WidgetEventEligible(baseTarget, historical, now) {
		t.Fatal("historical event accepted")
	}
	oldJournal := widgetTestEvent(now, func(e *Envelope) { e.JournaledAt = now.Add(-2000 * time.Millisecond) })
	if WidgetEventEligible(baseTarget, oldJournal, now) {
		t.Fatal("old journal time accepted")
	}
	exactAge := widgetTestEvent(now, func(e *Envelope) {
		old := now.Add(-time.Duration(WidgetEventMaxAgeMs) * time.Millisecond)
		e.OccurredAt = old
		e.JournaledAt = old
	})
	zeroBoundary := int64(0)
	legacyBoundary := baseTarget
	legacyBoundary.ActiveSince = &zeroBoundary
	if !WidgetEventEligible(legacyBoundary, exactAge, now) {
		t.Fatal("exact max age rejected")
	}
	tooOld := widgetTestEvent(now, func(e *Envelope) {
		old := now.Add(-time.Duration(WidgetEventMaxAgeMs+1) * time.Millisecond)
		e.OccurredAt = old
		e.JournaledAt = old
	})
	if WidgetEventEligible(legacyBoundary, tooOld, now) {
		t.Fatal("stale event accepted")
	}
	testEvent := widgetTestEvent(now, func(e *Envelope) { e.Source = "twitch-eventsub-test" })
	if WidgetEventEligible(baseTarget, testEvent, now) {
		t.Fatal("test event accepted without opt-in")
	}
	opted := baseTarget
	opted.AllowTestEvents = true
	if !WidgetEventEligible(opted, testEvent, now) {
		t.Fatal("test event rejected with opt-in")
	}
	otherSource := widgetTestEvent(now, func(e *Envelope) { e.Source = "polar-webhook" })
	if WidgetEventEligible(opted, otherSource, now) {
		t.Fatal("non-Twitch source accepted")
	}
	zeroEvent := widgetTestEvent(now, func(e *Envelope) {
		e.OccurredAt = time.Time{}
		e.JournaledAt = time.Time{}
	})
	if WidgetEventEligible(baseTarget, zeroEvent, now) {
		t.Fatal("zero dates accepted")
	}
	future := widgetTestEvent(now, func(e *Envelope) {
		e.OccurredAt = now.Add(time.Minute)
		e.JournaledAt = now.Add(time.Minute)
	})
	if !WidgetEventEligible(baseTarget, future, now) {
		t.Fatal("future event should pass age boundary like baseline")
	}
}

func TestWidgetActionsHandlerFiltersEligibilityAndGuards(t *testing.T) {
	now := time.Now().UTC()
	activeSince := now.Add(-1000).UnixMilli()
	deps := &fakeWidgetActionsDeps{targets: []WidgetEventTarget{
		{ID: "widget-a", Enabled: true, Active: true, ActiveSince: &activeSince},
		{ID: "inactive", Enabled: true, Active: false, ActiveSince: &activeSince},
		{ID: "disabled", Enabled: false, Active: true, ActiveSince: &activeSince},
		{ID: "newly-active", Enabled: true, Active: true, ActiveSince: ptrInt64Domain(now.Add(time.Second).UnixMilli())},
		{ID: "legacy", Enabled: true, Active: true, ActiveSince: nil},
	}}
	handler := NewWidgetActionsHandler(deps)
	event := widgetTestEvent(now, nil)
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if deps.targetChannel != "123" || len(deps.applied) != 1 || deps.applied[0] != "widget-a" {
		t.Fatalf("channel=%q applied=%v", deps.targetChannel, deps.applied)
	}

	guards := NewWidgetActionsHandler(&fakeWidgetActionsDeps{targets: deps.targets})
	for _, patch := range []func(*Envelope){
		func(e *Envelope) { e.Type = "stream.started" },
		func(e *Envelope) { e.Topic = TopicDomain },
		func(e *Envelope) { e.Source = "polar-webhook" },
		func(e *Envelope) { e.ChannelID = "" },
		func(e *Envelope) { e.SchemaVersion = 2 },
	} {
		guardedEvent := widgetTestEvent(now, patch)
		if err := guards.Handle(context.Background(), guardedEvent); err != nil {
			t.Fatalf("guarded event error: %v", err)
		}
	}
	if guards.(*widgetActionsHandler).deps.(*fakeWidgetActionsDeps).targetCalls != 0 {
		t.Fatal("guarded events loaded targets")
	}

	var nilDeps WidgetActionsDeps
	if err := NewWidgetActionsHandler(nilDeps).Handle(context.Background(), event); err != nil {
		t.Fatalf("nil deps error: %v", err)
	}
}

func TestWidgetActionsHandlerTestEventsAndFailures(t *testing.T) {
	now := time.Now().UTC()
	activeSince := now.Add(-1000).UnixMilli()
	targets := []WidgetEventTarget{
		{ID: "plain", Enabled: true, Active: true, ActiveSince: &activeSince},
		{ID: "opt-in", Enabled: true, Active: true, ActiveSince: &activeSince, AllowTestEvents: true},
	}
	testEvent := widgetTestEvent(now, func(e *Envelope) { e.Source = "twitch-eventsub-test" })
	deps := &fakeWidgetActionsDeps{targets: targets}
	if err := NewWidgetActionsHandler(deps).Handle(context.Background(), testEvent); err != nil {
		t.Fatal(err)
	}
	if len(deps.applied) != 1 || deps.applied[0] != "opt-in" {
		t.Fatalf("test event applied = %v", deps.applied)
	}

	brokenErr := errors.New("storage ñ😀")
	errorDeps := &fakeWidgetActionsDeps{
		targets:     []WidgetEventTarget{targets[0], targets[1]},
		applyErrors: map[string]error{"plain": brokenErr},
	}
	err := NewWidgetActionsHandler(errorDeps).Handle(context.Background(), widgetTestEvent(now, nil))
	var effects *WidgetEventEffectsError
	if !errors.As(err, &effects) || len(effects.Errors) != 1 || !errors.Is(err, brokenErr) {
		t.Fatalf("effects error = %v (%#v)", err, err)
	}
	if len(errorDeps.applied) != 2 || errorDeps.applied[0] != "plain" || errorDeps.applied[1] != "opt-in" {
		t.Fatalf("partial failures starved widgets: %v", errorDeps.applied)
	}
	if !strings.Contains(err.Error(), "Widget event effects failed") {
		t.Fatalf("aggregate message = %q", err.Error())
	}

	targetErr := errors.New("targets unavailable ñ")
	targetDeps := &fakeWidgetActionsDeps{targetErr: targetErr}
	err = NewWidgetActionsHandler(targetDeps).Handle(context.Background(), widgetTestEvent(now, nil))
	if !errors.As(err, &effects) || len(effects.Errors) != 1 || !errors.Is(err, targetErr) {
		t.Fatalf("target error = %v", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewWidgetActionsHandler(&fakeWidgetActionsDeps{targets: targets}).Handle(canceled, widgetTestEvent(now, nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled handle error = %v", err)
	}
}

func ptrInt64Domain(value int64) *int64 { return &value }
