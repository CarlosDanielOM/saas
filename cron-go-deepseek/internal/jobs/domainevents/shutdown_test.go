package domainevents

import (
	"context"
	"sync"
	"testing"
	"time"

	"dimacron/internal/domain"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type contextCheckingStore struct {
	*fakeStore
	mu       sync.Mutex
	writes   map[string]int
	canceled []string
}

func (s *contextCheckingStore) record(ctx context.Context, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil || ctx.Err() != nil {
		s.canceled = append(s.canceled, name)
		return
	}
	if s.writes == nil {
		s.writes = make(map[string]int)
	}
	s.writes[name]++
}

func (s *contextCheckingStore) snapshot() (map[string]int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writes := make(map[string]int, len(s.writes))
	for key, value := range s.writes {
		writes[key] = value
	}
	return writes, append([]string(nil), s.canceled...)
}

func (s *contextCheckingStore) ClaimDelivery(ctx context.Context, delivery Delivery, now time.Time, leaseToken string, leaseMs time.Duration, maxAttempts int64) (*Delivery, error) {
	s.record(ctx, "claim")
	return s.fakeStore.ClaimDelivery(ctx, delivery, now, leaseToken, leaseMs, maxAttempts)
}

func (s *contextCheckingStore) RenewDeliveryLease(ctx context.Context, id bson.ObjectID, leaseToken string, renewalStartedAt, newLockedUntil time.Time) (int64, error) {
	s.record(ctx, "renew")
	return s.fakeStore.RenewDeliveryLease(ctx, id, leaseToken, renewalStartedAt, newLockedUntil)
}

func (s *contextCheckingStore) CompleteDelivery(ctx context.Context, id bson.ObjectID, leaseToken string, now time.Time, durationMs *int64) (int64, error) {
	s.record(ctx, "complete")
	return s.fakeStore.CompleteDelivery(ctx, id, leaseToken, now, durationMs)
}

func (s *contextCheckingStore) FailDelivery(ctx context.Context, id bson.ObjectID, leaseToken string, now time.Time, update FailureWrite) (int64, error) {
	s.record(ctx, "fail")
	return s.fakeStore.FailDelivery(ctx, id, leaseToken, now, update)
}

func (s *contextCheckingStore) FinishPolicyDelivery(ctx context.Context, delivery Delivery, claimed bool, leaseToken string, now time.Time, decision domain.PolicyDecision, durationMs *int64) (int64, error) {
	s.record(ctx, "policy")
	return s.fakeStore.FinishPolicyDelivery(ctx, delivery, claimed, leaseToken, now, decision, durationMs)
}

func (s *contextCheckingStore) AdvanceCheckpoint(ctx context.Context, consumer string, topic domain.Topic, eventID bson.ObjectID) error {
	s.record(ctx, "checkpoint")
	return s.fakeStore.AdvanceCheckpoint(ctx, consumer, topic, eventID)
}

func TestDrainPreservesLeaseRenewalCompletionAndCheckpointOnShutdown(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "evento:ñ😀漢字", "test", "test.event", now)
	clock := newFakeClock(now)
	base := &fakeStore{checkpointEvts: []domain.Envelope{event}}
	store := &contextCheckingStore{fakeStore: base}
	outerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	drainer := &Drainer{Store: store, Clock: clock}
	definition := ConsumerDefinition{
		Consumer:       "test-v1",
		Topics:         []domain.Topic{domain.TopicChannel},
		SchemaVersions: []int{1},
		EventFilter:    bson.M{},
	}

	handlerStarted := make(chan struct{})
	releaseHandler := make(chan struct{})
	handlerSawCanceled := false
	done := make(chan struct{})
	var (
		result   DrainResult
		drainErr error
	)
	go func() {
		result, drainErr = drainer.Drain(outerCtx, DrainOptions{
			Definition:  definition,
			BatchSize:   100,
			MaxAttempts: 5,
			LeaseMs:     6000 * time.Millisecond,
			Handler: testHandler(func(ctx context.Context, _ domain.Envelope) error {
				close(handlerStarted)
				<-releaseHandler
				handlerSawCanceled = ctx.Err() != nil
				return nil
			}),
			Runtime: &ConsumerRuntime{
				ShouldStop: func() bool { return outerCtx.Err() != nil },
			},
		})
		close(done)
	}()

	select {
	case <-handlerStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not start")
	}
	select {
	case <-clock.registered:
	case <-time.After(5 * time.Second):
		t.Fatal("lease heartbeat did not schedule renewal")
	}
	cancel()
	clock.Advance(2 * time.Second)
	waitUntil(t, func() bool {
		base.mu.Lock()
		defer base.mu.Unlock()
		return base.renews == 1
	})
	close(releaseHandler)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("drain did not finish after shutdown")
	}

	if drainErr != nil {
		t.Fatalf("drain error after shutdown: %v", drainErr)
	}
	if handlerSawCanceled {
		t.Fatal("in-flight handler context was canceled on shutdown")
	}
	if result.Succeeded != 1 || result.Dead != 0 || result.Retried != 0 {
		t.Fatalf("drain result = %#v", result)
	}
	base.mu.Lock()
	renews := base.renews
	completes := base.completes
	checkpointUpdates := base.checkpointUpdates
	advanced := append([]bson.ObjectID(nil), base.advanced...)
	base.mu.Unlock()
	if renews != 1 || completes != 1 || checkpointUpdates != 1 || len(advanced) != 1 || advanced[0] != event.ID {
		t.Fatalf("shutdown writes renews=%d completes=%d checkpoints=%d advanced=%v", renews, completes, checkpointUpdates, advanced)
	}
	writes, canceledWrites := store.snapshot()
	if len(canceledWrites) != 0 {
		t.Fatalf("writes used a canceled context: %v", canceledWrites)
	}
	for _, name := range []string{"renew", "complete", "checkpoint"} {
		if writes[name] == 0 {
			t.Fatalf("%s write missing: %v", name, writes)
		}
	}
}
