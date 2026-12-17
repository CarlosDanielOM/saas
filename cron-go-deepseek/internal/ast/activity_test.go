package ast

import (
	"context"
	"errors"
	"sync"
	"testing"

	"dimacron/internal/platform"
)

type fakeActivityStorage struct {
	mu         sync.Mutex
	hasAccount func(ctx context.Context, channelID string) (bool, error)
	lookups    []string
	inserted   []map[string]any
}

func (s *fakeActivityStorage) channelHasAccount(ctx context.Context, channelID string) (bool, error) {
	s.mu.Lock()
	s.lookups = append(s.lookups, channelID)
	lookup := s.hasAccount
	s.mu.Unlock()
	if lookup != nil {
		return lookup(ctx, channelID)
	}
	return true, nil
}

func (s *fakeActivityStorage) insertActivity(ctx context.Context, row map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inserted = append(s.inserted, row)
	return nil
}

func (s *fakeActivityStorage) counts() (lookups, inserts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lookups), len(s.inserted)
}

func TestActivityRecorderEnabledAndDeletedAccountGuards(t *testing.T) {
	storage := &fakeActivityStorage{}
	clock := newFakeClock()
	env := &platform.Env{
		Vars:  platform.MapVars{"ACTIVITY_LOG_ENABLED": "false"},
		Clock: clock,
	}
	recorder := &MongoActivityRecorder{Env: env, store: storage}
	input := ActivityInput{Kind: "command", Name: "!ping", ChannelID: "123", Outcome: "ok", Actor: Actor{ID: "42", Login: "Viewer"}}
	if err := recorder.Record(context.Background(), input); err != nil {
		t.Fatalf("disabled Record error = %v", err)
	}
	if lookups, inserts := storage.counts(); lookups != 0 || inserts != 0 {
		t.Fatalf("disabled recorder touched storage: lookups=%d inserts=%d", lookups, inserts)
	}

	// Only the exact string "false" disables recording.
	env.Vars = platform.MapVars{"ACTIVITY_LOG_ENABLED": "False"}
	if err := recorder.Record(context.Background(), input); err != nil {
		t.Fatalf("enabled Record error = %v", err)
	}
	if lookups, inserts := storage.counts(); lookups != 1 || inserts != 1 {
		t.Fatalf("enabled recorder counts = %d/%d", lookups, inserts)
	}

	// A deleted channel account drops the row right before the write.
	storage.hasAccount = func(context.Context, string) (bool, error) { return false, nil }
	if err := recorder.Record(context.Background(), input); err != nil {
		t.Fatalf("deleted account Record error = %v", err)
	}
	if lookups, inserts := storage.counts(); lookups != 2 || inserts != 1 {
		t.Fatalf("deleted account counts = %d/%d", lookups, inserts)
	}

	// Rows without a channel pass without an account lookup.
	if err := recorder.Record(context.Background(), ActivityInput{Kind: "system", Name: "boot"}); err != nil {
		t.Fatalf("system Record error = %v", err)
	}
	if lookups, inserts := storage.counts(); lookups != 2 || inserts != 2 {
		t.Fatalf("system row counts = %d/%d", lookups, inserts)
	}

	// A failed account lookup fails the row instead of writing it.
	storage.hasAccount = func(context.Context, string) (bool, error) { return false, errors.New("mongo down") }
	if err := recorder.Record(context.Background(), input); err == nil {
		t.Fatal("account lookup failure was swallowed")
	}
	if lookups, inserts := storage.counts(); lookups != 3 || inserts != 2 {
		t.Fatalf("lookup failure counts = %d/%d", lookups, inserts)
	}
}

func TestDefaultDeliveryHonorsActivityLogDisabled(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{"ACTIVITY_LOG_ENABLED": "false"}}
	sender := &fakeSender{}
	activity := &fakeActivity{}
	delivery := &DefaultDelivery{Env: env, Sender: sender, Activity: activity, Clock: newFakeClock()}
	result, err := delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: "Hello"}, DeliveryOptions{ChatEnabled: true, Origin: "command"})
	if err != nil || result.Error || result.Sent != 1 {
		t.Fatalf("delivery = %#v, %v", result, err)
	}
	if len(activity.inputs) != 0 {
		t.Fatalf("disabled activity recorded rows: %#v", activity.inputs)
	}
	env.Vars = platform.MapVars{}
	if _, err := delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: "Hello"}, DeliveryOptions{ChatEnabled: true, Origin: "command"}); err != nil {
		t.Fatal(err)
	}
	if len(activity.inputs) != 1 || activity.inputs[0].Kind != "bot_message" {
		t.Fatalf("enabled activity = %#v", activity.inputs)
	}
}
