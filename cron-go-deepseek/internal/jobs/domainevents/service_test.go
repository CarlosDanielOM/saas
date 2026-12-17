package domainevents

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/domain"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeClock struct {
	mu         sync.Mutex
	now        time.Time
	afterMu    sync.Mutex
	afterChans []chan time.Time
	registered chan time.Time
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now, registered: make(chan time.Time, 16)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.afterMu.Lock()
	c.afterChans = append(c.afterChans, ch)
	c.afterMu.Unlock()
	select {
	case c.registered <- c.Now():
	default:
	}
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.After(d):
		return nil
	}
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	value := c.now
	c.mu.Unlock()
	c.afterMu.Lock()
	channels := c.afterChans
	c.afterChans = nil
	c.afterMu.Unlock()
	for _, ch := range channels {
		select {
		case ch <- value:
		default:
		}
	}
}

type fakeStore struct {
	mu sync.Mutex

	dispatchEvents []domain.Envelope
	dispatchLimit  int64
	matching       map[bson.ObjectID]bool
	initCalled     bool
	clearedIDs     []bson.ObjectID
	clearErr       error

	ensureErr  error
	ensureFn   func(consumer string, event domain.Envelope) (Delivery, error)
	deliveries []Delivery

	readyDeliveries []Delivery
	readyNow        time.Time
	events          map[bson.ObjectID]*domain.Envelope
	checkpoints     map[domain.Topic]*bson.ObjectID
	checkpointEvts  []domain.Envelope
	advanced        []bson.ObjectID

	markMissingCount int
	markMissingMod   int64
	retireMod        int64
	claimFn          func(Delivery, time.Time, string, time.Duration, int64) (*Delivery, error)
	renewFn          func(bson.ObjectID, string, time.Time, time.Time) (int64, error)
	completeFn       func(bson.ObjectID, string, time.Time, *int64) (int64, error)
	failFn           func(bson.ObjectID, string, time.Time, FailureWrite) (int64, error)
	finishPolicyFn   func(Delivery, bool, string, time.Time, domain.PolicyDecision, *int64) (int64, error)

	claims            []Delivery
	renews            int
	completes         int
	failures          []FailureWrite
	policyWrites      []domain.PolicyDecision
	checkpointUpdates int
	eventsByIDReads   int
}

func (s *fakeStore) InitDeliveryIndex(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initCalled = true
	return nil
}

func (s *fakeStore) FindDispatchPending(_ context.Context, limit int64) ([]domain.Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatchLimit = limit
	return append([]domain.Envelope(nil), s.dispatchEvents...), nil
}

func (s *fakeStore) FindMatchingEventIDs(_ context.Context, _ ConsumerDefinition, ids []bson.ObjectID) (map[bson.ObjectID]bool, error) {
	if s.matching != nil {
		return s.matching, nil
	}
	out := make(map[bson.ObjectID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

func (s *fakeStore) EnsureDelivery(_ context.Context, consumer string, event domain.Envelope) (Delivery, error) {
	if s.ensureFn != nil {
		return s.ensureFn(consumer, event)
	}
	if s.ensureErr != nil {
		return Delivery{}, s.ensureErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, delivery := range s.deliveries {
		if delivery.Consumer == consumer && delivery.EventKey == event.EventKey {
			return delivery, nil
		}
	}
	for _, delivery := range s.readyDeliveries {
		if delivery.EventKey == event.EventKey {
			return delivery, nil
		}
	}
	return Delivery{
		ID:        bson.NewObjectID(),
		Consumer:  consumer,
		Topic:     string(event.Topic),
		EventID:   event.ID,
		EventKey:  event.EventKey,
		Status:    deliveryPending,
		Attempts:  0,
		ExpiresAt: event.ExpiresAt,
	}, nil
}

func (s *fakeStore) ClearDispatchPending(_ context.Context, ids []bson.ObjectID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clearErr != nil {
		return s.clearErr
	}
	s.clearedIDs = append([]bson.ObjectID(nil), ids...)
	return nil
}

func (s *fakeStore) FindReadyDeliveries(_ context.Context, _ string, _ []domain.Topic, now time.Time, _ int64) ([]Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readyNow = now
	return append([]Delivery(nil), s.readyDeliveries...), nil
}

func (s *fakeStore) FindEventByID(_ context.Context, id bson.ObjectID) (*domain.Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eventsByIDReads++
	event := s.events[id]
	if event == nil {
		return nil, nil
	}
	copied := *event
	return &copied, nil
}

func (s *fakeStore) MarkJournalMissing(_ context.Context, _ Delivery, _ time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markMissingCount++
	if s.markMissingMod == 0 {
		return 1, nil
	}
	return s.markMissingMod, nil
}

func (s *fakeStore) RetireExhausted(_ context.Context, _ Delivery, _ time.Time, _ int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retireMod == 0 {
		return 1, nil
	}
	return s.retireMod, nil
}

func (s *fakeStore) ClaimDelivery(_ context.Context, delivery Delivery, now time.Time, leaseToken string, leaseMs time.Duration, maxAttempts int64) (*Delivery, error) {
	s.mu.Lock()
	s.claims = append(s.claims, delivery)
	fn := s.claimFn
	s.mu.Unlock()
	if fn != nil {
		return fn(delivery, now, leaseToken, leaseMs, maxAttempts)
	}
	claimed := delivery
	claimed.Status = deliveryProcessing
	claimed.Attempts = delivery.Attempts + 1
	claimed.LeaseToken = &leaseToken
	locked := now.Add(leaseMs)
	claimed.LockedUntil = &locked
	if claimed.FirstAttemptAt == nil {
		first := now
		claimed.FirstAttemptAt = &first
	}
	return &claimed, nil
}

func (s *fakeStore) RenewDeliveryLease(_ context.Context, _ bson.ObjectID, _ string, _ time.Time, _ time.Time) (int64, error) {
	s.mu.Lock()
	s.renews++
	fn := s.renewFn
	s.mu.Unlock()
	if fn != nil {
		return fn(bson.NilObjectID, "", time.Time{}, time.Time{})
	}
	return 1, nil
}

func (s *fakeStore) CompleteDelivery(_ context.Context, _ bson.ObjectID, _ string, _ time.Time, _ *int64) (int64, error) {
	s.mu.Lock()
	s.completes++
	fn := s.completeFn
	s.mu.Unlock()
	if fn != nil {
		return fn(bson.NilObjectID, "", time.Time{}, nil)
	}
	return 1, nil
}

func (s *fakeStore) FailDelivery(_ context.Context, _ bson.ObjectID, _ string, _ time.Time, update FailureWrite) (int64, error) {
	s.mu.Lock()
	s.failures = append(s.failures, update)
	fn := s.failFn
	s.mu.Unlock()
	if fn != nil {
		return fn(bson.NilObjectID, "", time.Time{}, update)
	}
	return 1, nil
}

func (s *fakeStore) FinishPolicyDelivery(_ context.Context, delivery Delivery, claimed bool, leaseToken string, now time.Time, decision domain.PolicyDecision, durationMs *int64) (int64, error) {
	s.mu.Lock()
	s.policyWrites = append(s.policyWrites, decision)
	fn := s.finishPolicyFn
	s.mu.Unlock()
	if fn != nil {
		return fn(delivery, claimed, leaseToken, now, decision, durationMs)
	}
	return 1, nil
}

func (s *fakeStore) AdvanceCheckpoint(_ context.Context, _ string, _ domain.Topic, eventID bson.ObjectID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advanced = append(s.advanced, eventID)
	s.checkpointUpdates++
	return nil
}

func (s *fakeStore) FindCheckpoint(_ context.Context, _ string, topic domain.Topic) (*bson.ObjectID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checkpoints == nil {
		return nil, nil
	}
	return s.checkpoints[topic], nil
}

func (s *fakeStore) FindEventsAfterCheckpoint(_ context.Context, _ ConsumerDefinition, _ domain.Topic, _ bson.ObjectID, _ int64) ([]domain.Envelope, error) {
	return append([]domain.Envelope(nil), s.checkpointEvts...), nil
}

type testHandler func(context.Context, domain.Envelope) error

func (h testHandler) Handle(ctx context.Context, event domain.Envelope) error {
	return h(ctx, event)
}

type captureLogger struct {
	mu      sync.Mutex
	entries []capturedLog
}

type capturedLog struct {
	level   string
	worker  string
	message string
	fields  map[string]any
}

func (l *captureLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, _ LogOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.entries = append(l.entries, capturedLog{level: level, worker: worker, message: message, fields: copied})
	return nil
}

type captureMetrics struct {
	mu      sync.Mutex
	kind    []string
	name    []string
	value   []float64
	outcome []string
	channel []string
}

func (m *captureMetrics) Observe(kind, name string, value float64, outcome, channel string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kind = append(m.kind, kind)
	m.name = append(m.name, name)
	m.value = append(m.value, value)
	m.outcome = append(m.outcome, outcome)
	m.channel = append(m.channel, channel)
}

func newTestEvent(id bson.ObjectID, key, source, eventType string, journaledAt time.Time) domain.Envelope {
	return domain.Envelope{
		ID:            id,
		EventKey:      key,
		Source:        source,
		SourceEventID: "receipt",
		Type:          eventType,
		Topic:         domain.TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "channel-1",
		OccurredAt:    journaledAt,
		JournaledAt:   journaledAt,
		ExpiresAt:     journaledAt.Add(90 * 24 * time.Hour),
		Payload:       bson.M{"value": "ñandú"},
		Metadata:      bson.M{},
	}
}

func TestDispatchFanoutWritesPolicyAndClearsAfterUpserts(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "key-1", "polar-webhook", "billing.order.paid", now)
	store := &fakeStore{dispatchEvents: []domain.Envelope{event}}
	definitions := []ConsumerDefinition{
		{Consumer: "c1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}},
		{Consumer: "c2", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, MaxEventAgeMs: domain.MaxAge(300_000), EventFilter: bson.M{}},
	}
	count, err := DispatchDomainEvents(context.Background(), store, newFakeClock(now.Add(300_000*time.Millisecond)), definitions, 100)
	if err != nil || count != 1 {
		t.Fatalf("dispatch = %d, %v", count, err)
	}
	if !store.initCalled || len(store.clearedIDs) != 1 || store.clearedIDs[0] != event.ID {
		t.Fatalf("dispatch did not init/clear: %#v", store)
	}
	if len(store.policyWrites) != 1 || store.policyWrites[0].Status != "skipped" {
		t.Fatalf("policy writes = %#v", store.policyWrites)
	}
}

func TestDispatchPartialFailureRetainsMarker(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "key-1", "test", "test.event", now)
	calls := 0
	store := &fakeStore{
		dispatchEvents: []domain.Envelope{event},
		ensureFn: func(consumer string, _ domain.Envelope) (Delivery, error) {
			calls++
			if consumer == "c2" {
				return Delivery{}, errors.New("Delivery write failed")
			}
			return Delivery{ID: bson.NewObjectID(), Consumer: consumer, EventKey: event.EventKey, Status: deliveryPending}, nil
		},
	}
	definitions := []ConsumerDefinition{
		{Consumer: "c1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}},
		{Consumer: "c2", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}},
	}
	if _, err := DispatchDomainEvents(context.Background(), store, newFakeClock(now), definitions, 100); err == nil {
		t.Fatal("expected partial fanout error")
	}
	if calls != 2 || len(store.clearedIDs) != 0 {
		t.Fatalf("calls=%d cleared=%d", calls, len(store.clearedIDs))
	}
}

func TestDrainCheckpointSuccessAndContractDead(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "key-1", "test", "test.event", now)
	logger := &captureLogger{}
	metrics := &captureMetrics{}
	store := &fakeStore{checkpointEvts: []domain.Envelope{event}}
	drainer := &Drainer{Store: store, Clock: newFakeClock(now), Logger: logger, Metrics: metrics}
	definition := ConsumerDefinition{Consumer: "test-v1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}}
	result, err := drainer.Drain(context.Background(), DrainOptions{
		Definition:  definition,
		Handler:     testHandler(func(context.Context, domain.Envelope) error { return nil }),
		BatchSize:   100,
		MaxAttempts: 5,
		LeaseMs:     60 * time.Second,
	})
	if err != nil {
		t.Fatalf("drain error: %v", err)
	}
	if result.Scanned != 1 || result.Succeeded != 1 || len(store.advanced) != 1 || store.advanced[0] != event.ID {
		t.Fatalf("result=%#v advanced=%#v", result, store.advanced)
	}
	if len(metrics.kind) < 2 || metrics.kind[0] != "queue_wait" || metrics.kind[1] != "queue_total" {
		t.Fatalf("metrics = %#v", metrics.kind)
	}
	if len(logger.entries) == 0 || logger.entries[0].message != "Domain event drain completed" {
		t.Fatalf("logs = %#v", logger.entries)
	}

	badEvent := newTestEvent(bson.NewObjectID(), "key-2", "twitch-eventsub", "channel.follow.received", now)
	badEvent.Payload = bson.M{}
	badEvent.Subject = &domain.Subject{Provider: "twitch", Kind: "streaming-account", ID: "channel-1"}
	badEvent.Metadata = bson.M{}
	store = &fakeStore{checkpointEvts: []domain.Envelope{badEvent}}
	drainer = &Drainer{Store: store, Clock: newFakeClock(now)}
	result, err = drainer.Drain(context.Background(), DrainOptions{
		Definition:  definition,
		Handler:     testHandler(func(context.Context, domain.Envelope) error { t.Fatal("invalid contract reached handler"); return nil }),
		BatchSize:   100,
		MaxAttempts: 5,
		LeaseMs:     60 * time.Second,
	})
	if err != nil {
		t.Fatalf("contract drain error: %v", err)
	}
	if result.Dead != 1 || store.completes != 0 || len(store.failures) != 1 {
		t.Fatalf("result=%#v failures=%#v", result, store.failures)
	}
	failure := store.failures[0]
	if failure.Status != deliveryDead || failure.LastErrorCode != "contract_invalid" || !failure.RefundAttempt ||
		!strings.Contains(failure.LastDeadLetterError, "Domain event contract:") {
		t.Fatalf("contract failure = %#v", failure)
	}
	if len(store.advanced) != 1 {
		t.Fatalf("dead checkpoint did not advance: %#v", store.advanced)
	}
}

func TestDrainPrerequisiteRetryAndMetricGraceSkip(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "key-1", "test", "test.event", now)
	store := &fakeStore{checkpointEvts: []domain.Envelope{event}}
	drainer := &Drainer{Store: store, Clock: newFakeClock(now)}
	definition := ConsumerDefinition{Consumer: "test-v1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}}
	result, err := drainer.Drain(context.Background(), DrainOptions{
		Definition: definition,
		Handler: testHandler(func(context.Context, domain.Envelope) error {
			return &domain.PrerequisiteMissingError{Prerequisite: "owner:polar mapping"}
		}),
		BatchSize:   100,
		MaxAttempts: 5,
		LeaseMs:     60 * time.Second,
	})
	if err != nil {
		t.Fatalf("drain error: %v", err)
	}
	if result.Deferred != 1 || len(store.failures) != 1 {
		t.Fatalf("result=%#v failures=%#v", result, store.failures)
	}
	failure := store.failures[0]
	if failure.Status != deliveryRetry || failure.LastErrorCode != "prerequisite_missing" ||
		failure.LastPrerequisiteKind != "owner" || !failure.RefundAttempt ||
		failure.NextAttemptAt == nil || !failure.NextAttemptAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("prerequisite failure = %#v", failure)
	}
	if len(store.advanced) != 1 {
		t.Fatal("retry-scheduled checkpoint should advance")
	}

	metricEvent := newTestEvent(bson.NewObjectID(), "key-2", "test", "test.event", now.Add(-14*time.Minute))
	metricEvent.OccurredAt = metricEvent.JournaledAt
	metricEvent.ExpiresAt = metricEvent.JournaledAt.Add(90 * 24 * time.Hour)
	store = &fakeStore{checkpointEvts: []domain.Envelope{metricEvent}}
	drainer = &Drainer{Store: store, Clock: newFakeClock(now)}
	result, err = drainer.Drain(context.Background(), DrainOptions{
		Definition: definition,
		Handler: testHandler(func(context.Context, domain.Envelope) error {
			return &domain.PrerequisiteMissingError{Prerequisite: "metric-session:channel:occurrence"}
		}),
		BatchSize:   100,
		MaxAttempts: 1,
		LeaseMs:     60 * time.Second,
	})
	if err != nil {
		t.Fatalf("metric drain error: %v", err)
	}
	failure = store.failures[0]
	if result.Deferred != 1 || failure.LastPrerequisiteKind != "metric" || failure.NextAttemptAt == nil ||
		!failure.NextAttemptAt.Equal(now.Add(60*time.Second)) {
		t.Fatalf("metric failure = %#v result=%#v", failure, result)
	}

	expiredMetric := newTestEvent(bson.NewObjectID(), "key-3", "test", "test.event", now.Add(-15*time.Minute))
	expiredMetric.OccurredAt = expiredMetric.JournaledAt
	expiredMetric.ExpiresAt = expiredMetric.JournaledAt.Add(90 * 24 * time.Hour)
	store = &fakeStore{checkpointEvts: []domain.Envelope{expiredMetric}}
	drainer = &Drainer{Store: store, Clock: newFakeClock(now)}
	result, err = drainer.Drain(context.Background(), DrainOptions{
		Definition: definition,
		Handler: testHandler(func(context.Context, domain.Envelope) error {
			return &domain.PrerequisiteMissingError{Prerequisite: "metric-session:channel:occurrence"}
		}),
		BatchSize:   100,
		MaxAttempts: 1,
		LeaseMs:     60 * time.Second,
	})
	if err != nil {
		t.Fatalf("expired metric drain error: %v", err)
	}
	failure = store.failures[0]
	if result.Skipped != 1 || failure.Status != deliverySkipped || failure.LastError != "" ||
		!strings.HasPrefix(failure.SkipReason, "Metric session recovery window exceeded:") ||
		failure.NextAttemptAt != nil || failure.CompletedAt == nil || failure.DeadLetteredAt != nil || !failure.RefundAttempt {
		t.Fatalf("metric skipped failure = %#v result=%#v", failure, result)
	}
}

func TestDrainOrdinaryRetriesAndExhaustion(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "key-1", "test", "test.event", now)
	store := &fakeStore{checkpointEvts: []domain.Envelope{event}}
	store.deliveries = []Delivery{{ID: bson.NewObjectID(), Consumer: "test-v1", EventID: event.ID, EventKey: event.EventKey, Status: deliveryPending, Attempts: 4}}
	drainer := &Drainer{Store: store, Clock: newFakeClock(now)}
	definition := ConsumerDefinition{Consumer: "test-v1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}}
	result, err := drainer.Drain(context.Background(), DrainOptions{
		Definition: definition,
		Handler: testHandler(func(context.Context, domain.Envelope) error {
			return errors.New("Sensitive provider detail " + strings.Repeat("ñ", 9000))
		}),
		BatchSize:   100,
		MaxAttempts: 5,
		LeaseMs:     60 * time.Second,
	})
	if err != nil {
		t.Fatalf("drain error: %v", err)
	}
	if result.Dead != 1 || len(store.failures) != 1 {
		t.Fatalf("result=%#v failures=%#v", result, store.failures)
	}
	failure := store.failures[0]
	if failure.Status != deliveryDead || failure.LastErrorCode != "handler_failed" || failure.RefundAttempt ||
		failure.NextAttemptAt != nil || failure.CompletedAt == nil || failure.DeadLetteredAt == nil ||
		len(failure.LastDeadLetterError) > 8000 || failure.LastPrerequisiteKind != "" {
		t.Fatalf("exhausted failure = %#v", failure)
	}
}

func TestDrainMissingJournalAndExhaustedRetirement(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	missing := Delivery{ID: bson.NewObjectID(), Consumer: "test-v1", EventID: bson.NewObjectID(), EventKey: "missing", Status: deliveryPending}
	store := &fakeStore{readyDeliveries: []Delivery{missing}, events: map[bson.ObjectID]*domain.Envelope{}}
	drainer := &Drainer{Store: store, Clock: newFakeClock(now)}
	definition := ConsumerDefinition{Consumer: "test-v1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}}
	result, err := drainer.Drain(context.Background(), DrainOptions{Definition: definition, Handler: testHandler(func(context.Context, domain.Envelope) error { return nil }), BatchSize: 100, MaxAttempts: 5, LeaseMs: 60 * time.Second})
	if err != nil || result.Dead != 1 || store.markMissingCount != 1 {
		t.Fatalf("missing journal result=%#v err=%v count=%d", result, err, store.markMissingCount)
	}

	event := newTestEvent(bson.NewObjectID(), "key-retire", "test", "test.event", now)
	exhausted := Delivery{ID: bson.NewObjectID(), Consumer: "test-v1", EventID: event.ID, EventKey: event.EventKey, Status: deliveryProcessing, Attempts: 5}
	store = &fakeStore{readyDeliveries: []Delivery{exhausted}, events: map[bson.ObjectID]*domain.Envelope{event.ID: &event}}
	drainer = &Drainer{Store: store, Clock: newFakeClock(now)}
	result, err = drainer.Drain(context.Background(), DrainOptions{Definition: definition, Handler: testHandler(func(context.Context, domain.Envelope) error { t.Fatal("exhausted delivery executed"); return nil }), BatchSize: 100, MaxAttempts: 5, LeaseMs: 60 * time.Second})
	if err != nil || result.Dead != 1 || len(store.claims) != 0 {
		t.Fatalf("retirement result=%#v err=%v claims=%d", result, err, len(store.claims))
	}
}

func TestDrainLeaseRenewalLossStopsBeforeWrites(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "key-lease", "test", "test.event", now)
	store := &fakeStore{
		checkpointEvts: []domain.Envelope{event},
		renewFn: func(bson.ObjectID, string, time.Time, time.Time) (int64, error) {
			return 0, nil
		},
	}
	clock := newFakeClock(now)
	drainer := &Drainer{Store: store, Clock: clock}
	definition := ConsumerDefinition{Consumer: "test-v1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}}
	started := make(chan struct{})
	leaseLost := make(chan error, 1)
	var lifecycleMu sync.Mutex
	lifecycle := []string{}
	addLifecycle := func(value string) {
		lifecycleMu.Lock()
		lifecycle = append(lifecycle, value)
		lifecycleMu.Unlock()
	}
	done := make(chan error, 1)
	go func() {
		_, err := drainer.Drain(context.Background(), DrainOptions{
			Definition: definition,
			Handler: testHandler(func(ctx context.Context, _ domain.Envelope) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}),
			BatchSize:   100,
			MaxAttempts: 5,
			LeaseMs:     6000 * time.Millisecond,
			Runtime: &ConsumerRuntime{
				BeforeClaim: func(string) { addLifecycle("beforeClaim") },
				Claimed:     func(ExecutionLease) { addLifecycle("claimed") },
				Renewed:     func(ExecutionLease) { addLifecycle("renewed") },
				LeaseLost: func(err error) {
					addLifecycle("leaseLost")
					leaseLost <- err
				},
				Finished: func() { addLifecycle("finished") },
			},
		})
		done <- err
	}()
	<-started
	<-clock.registered
	clock.Advance(2 * time.Second)
	select {
	case lost := <-leaseLost:
		if lost == nil || !strings.Contains(lost.Error(), "renewal") {
			t.Fatalf("lease lost error = %v", lost)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("lease loss was not reported")
	}
	drainErr := <-done
	if drainErr == nil || !strings.Contains(drainErr.Error(), "renewal") {
		t.Fatalf("drain err = %v, want renewal loss", drainErr)
	}
	if store.completes != 0 || len(store.failures) != 0 || len(store.policyWrites) != 0 {
		t.Fatalf("writes after lease loss: completes=%d failures=%d", store.completes, len(store.failures))
	}
	lifecycleMu.Lock()
	joined := strings.Join(lifecycle, ",")
	lifecycleMu.Unlock()
	if joined != "beforeClaim,claimed,leaseLost,finished" {
		t.Fatalf("lifecycle = %s", joined)
	}
}

func TestDrainExpiredLeasePreventsCompletionAndPolicyRefunds(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	event := newTestEvent(bson.NewObjectID(), "key-expired", "test", "test.event", now)
	expiredStore := &fakeStore{checkpointEvts: []domain.Envelope{event}}
	clock := newFakeClock(now)
	drainer := &Drainer{Store: expiredStore, Clock: clock}
	definition := ConsumerDefinition{Consumer: "test-v1", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, EventFilter: bson.M{}}
	_, err := drainer.Drain(context.Background(), DrainOptions{
		Definition: definition,
		Handler: testHandler(func(context.Context, domain.Envelope) error {
			clock.Advance(7000 * time.Millisecond)
			return nil
		}),
		BatchSize:   100,
		MaxAttempts: 5,
		LeaseMs:     6000 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "lease expired") {
		t.Fatalf("expired drain err = %v", err)
	}
	if expiredStore.completes != 0 || len(expiredStore.failures) != 0 {
		t.Fatalf("writes after expiry: completes=%d failures=%d", expiredStore.completes, len(expiredStore.failures))
	}

	// Policy age boundary recheck after claim refunds the attempt and skips.
	oldEvent := newTestEvent(bson.NewObjectID(), "key-age", "test", "test.event", now.Add(-299_999*time.Millisecond))
	oldEvent.OccurredAt = oldEvent.JournaledAt
	claimClock := newFakeClock(now)
	policyStore := &fakeStore{
		checkpointEvts: []domain.Envelope{oldEvent},
		claimFn: func(delivery Delivery, claimNow time.Time, token string, leaseMs time.Duration, _ int64) (*Delivery, error) {
			claimClock.Advance(2 * time.Millisecond)
			claimed := delivery
			claimed.Status = deliveryProcessing
			claimed.Attempts = 1
			claimed.LeaseToken = &token
			locked := claimNow.Add(leaseMs)
			claimed.LockedUntil = &locked
			return &claimed, nil
		},
	}
	drainer = &Drainer{Store: policyStore, Clock: claimClock}
	ageDefinition := ConsumerDefinition{Consumer: "ephemeral", Topics: []domain.Topic{domain.TopicChannel}, SchemaVersions: []int{1}, MaxEventAgeMs: domain.MaxAge(300_000), EventFilter: bson.M{}}
	result, err := drainer.Drain(context.Background(), DrainOptions{
		Definition:  ageDefinition,
		Handler:     testHandler(func(context.Context, domain.Envelope) error { t.Fatal("stale event executed"); return nil }),
		BatchSize:   100,
		MaxAttempts: 5,
		LeaseMs:     6000 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("age policy drain error: %v", err)
	}
	if result.Skipped != 1 || len(policyStore.policyWrites) != 1 || policyStore.policyWrites[0].Status != "skipped" {
		t.Fatalf("age result=%#v writes=%#v", result, policyStore.policyWrites)
	}
	if len(policyStore.failures) != 0 || policyStore.completes != 0 {
		t.Fatalf("age policy wrote failure/completion")
	}
}
