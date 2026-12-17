package domainevents

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/domain"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	deliveryPending    = "pending"
	deliveryProcessing = "processing"
	deliveryRetry      = "retry"
	deliverySucceeded  = "succeeded"
	deliverySkipped    = "skipped"
	deliveryDead       = "dead"

	outcomeSucceeded       = "succeeded"
	outcomeSkipped         = "skipped"
	outcomeRetry           = "retry"
	outcomeDead            = "dead"
	outcomeDeferred        = "deferred"
	outcomeRetryScheduled  = "retry-scheduled"
	outcomeAlreadyComplete = "already-complete"

	journalMissingMessage = "Journal event expired or was removed before delivery"
	retryExhaustedMessage = "Attempt limit exhausted after interrupted execution"
	maxErrorBytes         = 8000
)

var (
	retryDelays        = []time.Duration{5 * time.Second, 30 * time.Second, 5 * time.Minute, 30 * time.Minute}
	metricRetryOffsets = []time.Duration{
		30 * time.Second,
		90 * time.Second,
		210 * time.Second,
		450 * time.Second,
		750 * time.Second,
		900 * time.Second,
	}
)

const (
	prerequisiteHorizon = 24 * time.Hour
	prerequisiteRetry   = 30 * time.Second
	metricGrace         = 15 * time.Minute
)

// Clock is the minimal time source the delivery engine and worker loop need.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
	Sleep(context.Context, time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func clockOf(clock Clock) Clock {
	if clock == nil {
		return realClock{}
	}
	return clock
}

// LogOptions mirrors platform.LogOptions without importing the platform
// package into the decision layer.
type LogOptions struct {
	Destination string
	Platform    string
	ChannelID   string
}

// Logger is the local logging boundary used by the drainer.
type Logger interface {
	Log(ctx context.Context, level, worker, message string, fields map[string]any, opt LogOptions) error
}

// Metrics is the local metrics boundary; platform.Metrics matches Observe.
type Metrics interface {
	Observe(kind, name string, value float64, outcome, channel string)
}

// ExecutionLease is the IPC/runtime lease shape. LockedUntil is epoch
// milliseconds, matching the TypeScript child-process message.
type ExecutionLease struct {
	EventKey    string `json:"eventKey"`
	LeaseToken  string `json:"leaseToken"`
	LockedUntil *int64 `json:"lockedUntil"`
}

// ConsumerRuntime exposes lifecycle hooks for IPC supervision. Callbacks must
// not block; LeaseLost in production terminates the process synchronously.
type ConsumerRuntime struct {
	ShouldStop  func() bool
	BeforeClaim func(eventKey string)
	Claimed     func(lease ExecutionLease)
	Renewed     func(lease ExecutionLease)
	LeaseLost   func(err error)
	Finished    func()
}

// Delivery is the in-memory projection of one domain_event_delivery row.
type Delivery struct {
	ID                    bson.ObjectID
	Consumer              string
	Topic                 string
	EventID               bson.ObjectID
	EventKey              string
	Status                string
	Attempts              int64
	NextAttemptAt         *time.Time
	LockedUntil           *time.Time
	LeaseToken            *string
	LastError             string
	LastErrorCode         string
	LastPrerequisiteKind  string
	LastAttemptDurationMs *int64
	LastDeadLetterError   string
	FirstAttemptAt        *time.Time
	CompletedAt           *time.Time
	SkipReason            string
	DeadLetteredAt        *time.Time
	ReplayCount           int64
	LastReplayedAt        *time.Time
	ExpiresAt             time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// FailureWrite carries the fields of one failed-attempt update. Nil pointers
// stand for BSON null; RefundAttempt adds {$inc:{attempts:-1}}.
type FailureWrite struct {
	Status                string
	NextAttemptAt         *time.Time
	LastError             string
	SkipReason            string
	LastErrorCode         string
	LastPrerequisiteKind  string
	LastAttemptDurationMs *int64
	LastDeadLetterError   string
	CompletedAt           *time.Time
	DeadLetteredAt        *time.Time
	RefundAttempt         bool
}

// Store is the persistence boundary for dispatch and drain decisions.
type Store interface {
	InitDeliveryIndex(ctx context.Context) error
	FindDispatchPending(ctx context.Context, limit int64) ([]domain.Envelope, error)
	FindMatchingEventIDs(ctx context.Context, definition ConsumerDefinition, eventIDs []bson.ObjectID) (map[bson.ObjectID]bool, error)
	EnsureDelivery(ctx context.Context, consumer string, event domain.Envelope) (Delivery, error)
	ClearDispatchPending(ctx context.Context, eventIDs []bson.ObjectID) error

	FindReadyDeliveries(ctx context.Context, consumer string, topics []domain.Topic, now time.Time, limit int64) ([]Delivery, error)
	FindEventByID(ctx context.Context, id bson.ObjectID) (*domain.Envelope, error)
	MarkJournalMissing(ctx context.Context, delivery Delivery, now time.Time) (int64, error)
	RetireExhausted(ctx context.Context, delivery Delivery, now time.Time, maxAttempts int64) (int64, error)
	ClaimDelivery(ctx context.Context, delivery Delivery, now time.Time, leaseToken string, leaseMs time.Duration, maxAttempts int64) (*Delivery, error)
	RenewDeliveryLease(ctx context.Context, id bson.ObjectID, leaseToken string, renewalStartedAt, newLockedUntil time.Time) (int64, error)
	CompleteDelivery(ctx context.Context, id bson.ObjectID, leaseToken string, now time.Time, durationMs *int64) (int64, error)
	FailDelivery(ctx context.Context, id bson.ObjectID, leaseToken string, now time.Time, update FailureWrite) (int64, error)
	FinishPolicyDelivery(ctx context.Context, delivery Delivery, claimed bool, leaseToken string, now time.Time, decision domain.PolicyDecision, durationMs *int64) (int64, error)
	AdvanceCheckpoint(ctx context.Context, consumer string, topic domain.Topic, eventID bson.ObjectID) error
	FindCheckpoint(ctx context.Context, consumer string, topic domain.Topic) (*bson.ObjectID, error)
	FindEventsAfterCheckpoint(ctx context.Context, definition ConsumerDefinition, topic domain.Topic, lastEventID bson.ObjectID, limit int64) ([]domain.Envelope, error)
}

// DrainResult matches DomainEventDrainResult.
type DrainResult struct {
	Ready           int
	Scanned         int
	Succeeded       int
	Skipped         int
	AlreadyComplete int
	Retried         int
	Dead            int
	Deferred        int
}

// DrainOptions bound one drain pass for a single consumer.
type DrainOptions struct {
	Definition  ConsumerDefinition
	Handler     domain.Handler
	BatchSize   int64
	MaxAttempts int64
	LeaseMs     time.Duration
	Runtime     *ConsumerRuntime
}

// Drainer runs bounded delivery/checkpoint passes over a Store.
type Drainer struct {
	Store   Store
	Clock   Clock
	Logger  Logger
	Metrics Metrics
}

func (d *Drainer) clock() Clock {
	if d == nil {
		return clockOf(nil)
	}
	return clockOf(d.Clock)
}

func (d *Drainer) now() time.Time {
	return d.clock().Now()
}

// DispatchDomainEvents fans journaled events out to idempotent pending
// deliveries and clears dispatchPending only after every delivery exists.
func DispatchDomainEvents(ctx context.Context, store Store, clock Clock, definitions []ConsumerDefinition, batchSize int64) (int, error) {
	if store == nil {
		return 0, errors.New("domain events store is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	if batchSize < 1 {
		batchSize = 1
	}
	if batchSize > 500 {
		batchSize = 500
	}
	clk := clockOf(clock)
	events, err := store.FindDispatchPending(ctx, batchSize)
	if err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, nil
	}
	if err := store.InitDeliveryIndex(ctx); err != nil {
		return 0, err
	}
	eventIDs := make([]bson.ObjectID, 0, len(events))
	for _, event := range events {
		eventIDs = append(eventIDs, event.ID)
	}
	for _, definition := range definitions {
		matching, err := store.FindMatchingEventIDs(ctx, definition, eventIDs)
		if err != nil {
			return 0, err
		}
		policy := definition.Policy()
		for _, event := range events {
			if !matching[event.ID] || !domain.SchemaCompatible(policy, event.SchemaVersion) {
				continue
			}
			delivery, err := store.EnsureDelivery(ctx, definition.Consumer, event)
			if err != nil {
				return 0, err
			}
			decision := domain.EvaluateDeliveryPolicy(policy, event, clk.Now())
			if decision.Status != "eligible" {
				if _, err := store.FinishPolicyDelivery(ctx, delivery, false, "", clk.Now(), decision, nil); err != nil {
					return 0, err
				}
			}
		}
	}
	if err := store.ClearDispatchPending(ctx, eventIDs); err != nil {
		return 0, err
	}
	return len(events), nil
}

// Drain runs the ready-delivery pass followed by per-topic checkpoint scans.
func (d *Drainer) Drain(ctx context.Context, options DrainOptions) (DrainResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	callerCtx := ctx
	// Shutdown cancels waits between items, but an in-flight delivery must
	// finish its handler, lease renewals/completion and checkpoint update.
	ctx = context.WithoutCancel(ctx)
	result := DrainResult{}
	consumer := strings.TrimSpace(options.Definition.Consumer)
	if consumer == "" {
		return result, errors.New("Domain event consumer name is required")
	}
	definition := options.Definition
	definition.Consumer = consumer
	batchSize := options.BatchSize
	if batchSize == 0 {
		batchSize = 100
	}
	if batchSize < 1 {
		batchSize = 1
	}
	if batchSize > 500 {
		batchSize = 500
	}
	maxAttempts := options.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 5
	}
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	leaseMs := options.LeaseMs
	if leaseMs == 0 {
		leaseMs = 60 * time.Second
	}
	if leaseMs < 5000*time.Millisecond {
		leaseMs = 5000 * time.Millisecond
	}
	policy := definition.Policy()
	effectiveRuntime := &ConsumerRuntime{}
	if options.Runtime != nil {
		copied := *options.Runtime
		effectiveRuntime = &copied
	}
	callerStop := effectiveRuntime.ShouldStop
	effectiveRuntime.ShouldStop = func() bool {
		if callerCtx.Err() != nil {
			return true
		}
		return callerStop != nil && callerStop()
	}
	runtime := effectiveRuntime
	handler := options.Handler

	readyDeliveries, err := d.Store.FindReadyDeliveries(ctx, consumer, definition.Topics, d.now(), batchSize)
	if err != nil {
		return result, err
	}
	result.Ready = len(readyDeliveries)
	for _, delivery := range readyDeliveries {
		if runtime != nil && runtime.ShouldStop != nil && runtime.ShouldStop() {
			break
		}
		event, err := d.Store.FindEventByID(ctx, delivery.EventID)
		if err != nil {
			return result, err
		}
		if event == nil {
			modified, err := d.Store.MarkJournalMissing(ctx, delivery, d.now())
			if err != nil {
				return result, err
			}
			if modified > 0 {
				result.Dead++
			} else {
				result.Deferred++
			}
			continue
		}
		outcome, err := d.processDelivery(ctx, policy, *event, handler, maxAttempts, leaseMs, runtime)
		if err != nil {
			return result, err
		}
		applyOutcome(&result, outcome)
	}

	for _, topic := range definition.Topics {
		if runtime != nil && runtime.ShouldStop != nil && runtime.ShouldStop() {
			break
		}
		checkpoint, err := d.Store.FindCheckpoint(ctx, consumer, topic)
		if err != nil {
			return result, err
		}
		lastEventID := bson.NilObjectID
		if checkpoint != nil {
			lastEventID = *checkpoint
		}
		events, err := d.Store.FindEventsAfterCheckpoint(ctx, definition, topic, lastEventID, batchSize)
		if err != nil {
			return result, err
		}
		for _, event := range events {
			if runtime != nil && runtime.ShouldStop != nil && runtime.ShouldStop() {
				break
			}
			result.Scanned++
			if !domain.SchemaCompatible(policy, event.SchemaVersion) {
				if err := d.Store.AdvanceCheckpoint(ctx, consumer, topic, event.ID); err != nil {
					return result, err
				}
				continue
			}
			outcome, err := d.processDelivery(ctx, policy, event, handler, maxAttempts, leaseMs, runtime)
			if err != nil {
				return result, err
			}
			applyOutcome(&result, outcome)
			if outcome == outcomeDeferred {
				break
			}
			if err := d.Store.AdvanceCheckpoint(ctx, consumer, topic, event.ID); err != nil {
				return result, err
			}
		}
	}

	if result.Ready > 0 || result.Scanned > 0 || result.Retried > 0 || result.Dead > 0 {
		d.log(ctx, "info", consumer, "Domain event drain completed", map[string]any{
			"ready":           result.Ready,
			"scanned":         result.Scanned,
			"succeeded":       result.Succeeded,
			"skipped":         result.Skipped,
			"alreadyComplete": result.AlreadyComplete,
			"retried":         result.Retried,
			"dead":            result.Dead,
			"deferred":        result.Deferred,
		}, LogOptions{Destination: "console"})
	}
	return result, nil
}

func applyOutcome(result *DrainResult, outcome string) {
	switch outcome {
	case outcomeSucceeded:
		result.Succeeded++
	case outcomeSkipped:
		result.Skipped++
	case outcomeAlreadyComplete:
		result.AlreadyComplete++
	case outcomeRetry:
		result.Retried++
	case outcomeDead:
		result.Dead++
	case outcomeDeferred, outcomeRetryScheduled:
		result.Deferred++
	}
}

func (d *Drainer) processDelivery(
	ctx context.Context,
	policy domain.DeliveryPolicy,
	event domain.Envelope,
	handler domain.Handler,
	maxAttempts int64,
	leaseMs time.Duration,
	runtime *ConsumerRuntime,
) (string, error) {
	consumer := policy.Consumer
	if runtime != nil && runtime.ShouldStop != nil && runtime.ShouldStop() {
		return outcomeDeferred, nil
	}
	if runtime != nil && runtime.BeforeClaim != nil {
		runtime.BeforeClaim(event.EventKey)
	}
	if runtime != nil && runtime.Finished != nil {
		defer runtime.Finished()
	}
	delivery, err := d.Store.EnsureDelivery(ctx, consumer, event)
	if err != nil {
		return "", err
	}
	if delivery.Status == deliverySucceeded || delivery.Status == deliveryDead || delivery.Status == deliverySkipped {
		return outcomeAlreadyComplete, nil
	}
	decision := domain.EvaluateDeliveryPolicy(policy, event, d.now())
	if decision.Status != "eligible" {
		modified, err := d.Store.FinishPolicyDelivery(ctx, delivery, false, "", d.now(), decision, nil)
		if err != nil {
			return "", err
		}
		if modified > 0 {
			return decision.Status, nil
		}
		return outcomeDeferred, nil
	}
	if delivery.Attempts >= maxAttempts {
		modified, err := d.Store.RetireExhausted(ctx, delivery, d.now(), maxAttempts)
		if err != nil {
			return "", err
		}
		if modified > 0 {
			return outcomeDead, nil
		}
		return outcomeDeferred, nil
	}
	claimed, err := d.claimDelivery(ctx, delivery, maxAttempts, leaseMs)
	if err != nil {
		return "", err
	}
	if claimed == nil {
		if delivery.Status == deliveryRetry {
			return outcomeRetryScheduled, nil
		}
		return outcomeDeferred, nil
	}
	if claimed.LeaseToken == nil || *claimed.LeaseToken == "" {
		return "", errors.New("claimed delivery has no lease token")
	}
	leaseToken := *claimed.LeaseToken
	attemptStarted := time.Now()
	attemptDurationMs := func() *int64 {
		value := time.Since(attemptStarted).Milliseconds()
		if value < 0 {
			value = 0
		}
		return &value
	}
	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()
	guard := newLeaseGuard(d.clock(), claimed.LockedUntilOrNow(d.now(), leaseMs), func(lost error) {
		cancelAttempt()
		if runtime != nil && runtime.LeaseLost != nil {
			runtime.LeaseLost(lost)
		}
	})
	heartbeatStop := make(chan struct{})
	heartbeatDone := make(chan struct{})
	stopOnce := sync.Once{}
	stopHeartbeat := func() {
		stopOnce.Do(func() {
			close(heartbeatStop)
		})
		<-heartbeatDone
	}
	defer stopHeartbeat()

	renewEveryMs := leaseMs.Milliseconds() / 3
	if renewEveryMs < 1000 {
		renewEveryMs = 1000
	}
	renewEvery := time.Duration(renewEveryMs) * time.Millisecond
	go d.heartbeat(attemptCtx, heartbeatStop, heartbeatDone, guard, d.Store, claimed.ID, event.EventKey, leaseToken, leaseMs, renewEvery, runtime)

	if err := guard.assert(); err != nil {
		return "", err
	}
	if runtime != nil && runtime.Claimed != nil {
		runtime.Claimed(guard.lease(event.EventKey, leaseToken))
	}
	if err := guard.assert(); err != nil {
		return "", err
	}
	if runtime != nil && runtime.ShouldStop != nil && runtime.ShouldStop() {
		stopHeartbeat()
		return outcomeDeferred, nil
	}
	executionDecision := domain.EvaluateDeliveryPolicy(policy, event, d.now())
	if executionDecision.Status != "eligible" {
		stopHeartbeat()
		if err := guard.assert(); err != nil {
			return "", err
		}
		duration := attemptDurationMs()
		modified, err := d.Store.FinishPolicyDelivery(ctx, *claimed, true, leaseToken, d.now(), executionDecision, duration)
		if err != nil {
			return "", err
		}
		if modified > 0 {
			return executionDecision.Status, nil
		}
		return outcomeDeferred, nil
	}
	envelope := domain.EnsureEnvelopeMetadata(event)
	if envelope.Source == "twitch-eventsub" || envelope.Source == "twitch-eventsub-test" || envelope.Source == "polar-webhook" {
		if err := domain.ValidateDomainEventContract(envelope, domain.ContractModeRetained); err != nil {
			return d.handleAttemptFailure(ctx, stopHeartbeat, guard, claimed, leaseToken, event, policy, maxAttempts, leaseMs, err, attemptDurationMs, runtime)
		}
	}
	if handler == nil {
		return d.handleAttemptFailure(ctx, stopHeartbeat, guard, claimed, leaseToken, event, policy, maxAttempts, leaseMs, errors.New("handler is not configured"), attemptDurationMs, runtime)
	}
	d.observe("queue_wait", consumer, queueAgeMs(d.now(), event.JournaledAt), envelope.ChannelID)
	if err := handler.Handle(attemptCtx, envelope); err != nil {
		return d.handleAttemptFailure(ctx, stopHeartbeat, guard, claimed, leaseToken, event, policy, maxAttempts, leaseMs, err, attemptDurationMs, runtime)
	}
	d.observe("queue_total", consumer, queueAgeMs(d.now(), event.JournaledAt), envelope.ChannelID)
	stopHeartbeat()
	if err := guard.assert(); err != nil {
		return "", err
	}
	modified, err := d.Store.CompleteDelivery(ctx, claimed.ID, leaseToken, d.now(), attemptDurationMs())
	if err != nil {
		return "", err
	}
	if modified == 0 {
		guard.lose(errors.New("Domain event completion lost ownership"))
		return outcomeDeferred, nil
	}
	return outcomeSucceeded, nil
}

func (d *Drainer) handleAttemptFailure(
	ctx context.Context,
	stopHeartbeat func(),
	guard *leaseGuard,
	claimed *Delivery,
	leaseToken string,
	event domain.Envelope,
	policy domain.DeliveryPolicy,
	maxAttempts int64,
	leaseMs time.Duration,
	handlerErr error,
	attemptDurationMs func() *int64,
	runtime *ConsumerRuntime,
) (string, error) {
	stopHeartbeat()
	if err := guard.assert(); err != nil {
		return "", err
	}
	var prerequisite *domain.PrerequisiteMissingError
	prerequisiteMissing := errors.As(handlerErr, &prerequisite)
	var contractErr *domain.ContractError
	contractInvalid := errors.As(handlerErr, &contractErr)
	errorCode := "handler_failed"
	if prerequisiteMissing {
		errorCode = "prerequisite_missing"
	} else if contractInvalid {
		errorCode = "contract_invalid"
	}
	prerequisiteKind := ""
	if prerequisiteMissing {
		prerequisiteKind = prerequisite.Kind()
	}
	durationMs := attemptDurationMs()
	now := d.now()
	metricMissing := prerequisiteKind == "metric"
	prerequisiteDeadline := time.Time{}
	if prerequisiteMissing {
		journaledAt := event.JournaledAt
		window := prerequisiteHorizon
		if metricMissing {
			window = metricGrace
		}
		prerequisiteDeadline = journaledAt.Add(window)
		if !event.ExpiresAt.IsZero() && event.ExpiresAt.Before(prerequisiteDeadline) {
			prerequisiteDeadline = event.ExpiresAt
		}
	}
	deadlineInvalid := prerequisiteDeadline.IsZero()
	exhausted := contractInvalid || (prerequisiteMissing &&
		(deadlineInvalid || !now.Before(prerequisiteDeadline)))
	if !prerequisiteMissing && !contractInvalid {
		exhausted = claimed.Attempts >= maxAttempts
	}
	metricSkipped := metricMissing && exhausted
	var errorMessage string
	switch {
	case metricSkipped:
		errorMessage = "Metric session recovery window exceeded: " + prerequisite.Prerequisite
	case prerequisiteMissing && exhausted:
		errorMessage = "Prerequisite horizon exceeded: " + prerequisite.Prerequisite
	default:
		errorMessage = handlerErr.Error()
	}
	var nextAttemptAt *time.Time
	if prerequisiteMissing {
		var candidate time.Time
		if metricMissing {
			offset := metricRetryOffsets[len(metricRetryOffsets)-1]
			for _, value := range metricRetryOffsets {
				if event.JournaledAt.Add(value).After(now) {
					offset = value
					break
				}
			}
			candidate = event.JournaledAt.Add(offset)
		} else {
			candidate = now.Add(prerequisiteRetry)
		}
		if !prerequisiteDeadline.IsZero() && prerequisiteDeadline.Before(candidate) {
			candidate = prerequisiteDeadline
		}
		nextAttemptAt = &candidate
	} else {
		index := int(claimed.Attempts - 1)
		if index < 0 {
			index = 0
		}
		if index >= len(retryDelays) {
			index = len(retryDelays) - 1
		}
		candidate := now.Add(retryDelays[index])
		nextAttemptAt = &candidate
	}
	status := deliveryRetry
	if metricSkipped {
		status = deliverySkipped
	} else if exhausted {
		status = deliveryDead
	}
	if exhausted {
		nextAttemptAt = nil
	}
	truncatedMessage := doc.LimitBytes(errorMessage, maxErrorBytes)
	lastError := truncatedMessage
	if metricSkipped {
		lastError = ""
	}
	skipReason := ""
	if metricSkipped {
		skipReason = truncatedMessage
	}
	lastDeadLetterError := claimed.LastDeadLetterError
	if exhausted && !metricSkipped {
		lastDeadLetterError = truncatedMessage
	}
	var completedAt *time.Time
	if exhausted {
		value := now
		completedAt = &value
	}
	var deadLetteredAt *time.Time
	if exhausted && !metricSkipped {
		value := now
		deadLetteredAt = &value
	}
	update := FailureWrite{
		Status:                status,
		NextAttemptAt:         nextAttemptAt,
		LastError:             lastError,
		SkipReason:            skipReason,
		LastErrorCode:         errorCode,
		LastPrerequisiteKind:  prerequisiteKind,
		LastAttemptDurationMs: durationMs,
		LastDeadLetterError:   lastDeadLetterError,
		CompletedAt:           completedAt,
		DeadLetteredAt:        deadLetteredAt,
		RefundAttempt:         prerequisiteMissing || contractInvalid,
	}
	modified, err := d.Store.FailDelivery(ctx, claimed.ID, leaseToken, now, update)
	if err != nil {
		return "", err
	}
	if modified == 0 {
		guard.lose(errors.New("Domain event failure update lost ownership"))
		return outcomeDeferred, nil
	}
	logPayload := map[string]any{
		"function":         "processDomainEventDelivery",
		"eventKey":         event.EventKey,
		"eventType":        event.Type,
		"attempts":         claimed.Attempts,
		"maxAttempts":      maxAttempts,
		"exhausted":        exhausted,
		"errorCode":        errorCode,
		"prerequisiteKind": prerequisiteKind,
		"durationMs":       durationValue(durationMs),
		"leaseExpiresAt":   isoMillis(guard.lockedUntilTime()),
	}
	channelID := event.ChannelID
	if metricSkipped {
		d.log(ctx, "info", policy.Consumer, "processDomainEventDelivery", logPayload, LogOptions{Destination: "console", ChannelID: channelID})
		return outcomeSkipped, nil
	}
	if exhausted {
		d.log(ctx, "error", policy.Consumer, "processDomainEventDelivery", logPayload, LogOptions{Destination: "console", ChannelID: channelID})
		return outcomeDead, nil
	}
	d.log(ctx, "warn", policy.Consumer, "processDomainEventDelivery", logPayload, LogOptions{Destination: "console", ChannelID: channelID})
	if prerequisiteMissing {
		return outcomeRetryScheduled, nil
	}
	return outcomeRetry, nil
}

func durationValue(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func (d *Drainer) heartbeat(
	ctx context.Context,
	stop <-chan struct{},
	done chan<- struct{},
	guard *leaseGuard,
	store Store,
	deliveryID bson.ObjectID,
	eventKey string,
	leaseToken string,
	leaseMs time.Duration,
	renewEvery time.Duration,
	runtime *ConsumerRuntime,
) {
	defer close(done)
	clock := d.clock()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-clock.After(renewEvery):
		}
		if guard.lost() != nil {
			return
		}
		if err := guard.assert(); err != nil {
			return
		}
		renewalStartedAt := d.now()
		modified, err := store.RenewDeliveryLease(ctx, deliveryID, leaseToken, renewalStartedAt, renewalStartedAt.Add(leaseMs))
		if err != nil {
			guard.lose(fmt.Errorf("Domain event execution lease renewal failed: %w", err))
			return
		}
		if err := guard.assert(); err != nil {
			return
		}
		if modified == 0 {
			guard.lose(errors.New("Domain event execution lease renewal lost ownership"))
			return
		}
		guard.setLockedUntil(renewalStartedAt.Add(leaseMs))
		if runtime != nil && runtime.Renewed != nil {
			runtime.Renewed(guard.lease(eventKey, leaseToken))
		}
	}
}

func (d *Drainer) claimDelivery(ctx context.Context, delivery Delivery, maxAttempts int64, leaseMs time.Duration) (*Delivery, error) {
	now := d.now()
	if delivery.Status == deliverySucceeded || delivery.Status == deliveryDead || delivery.Status == deliverySkipped {
		return nil, nil
	}
	if delivery.Status == deliveryProcessing && delivery.LockedUntil != nil && delivery.LockedUntil.After(now) {
		return nil, nil
	}
	if delivery.Status == deliveryRetry && delivery.NextAttemptAt != nil && delivery.NextAttemptAt.After(now) {
		return nil, nil
	}
	leaseToken, err := newUUID()
	if err != nil {
		return nil, err
	}
	return d.Store.ClaimDelivery(ctx, delivery, now, leaseToken, leaseMs, maxAttempts)
}

func (d *Drainer) log(ctx context.Context, level, worker, message string, fields map[string]any, opt LogOptions) {
	if d == nil || d.Logger == nil {
		return
	}
	_ = d.Logger.Log(ctx, level, worker, message, fields, opt)
}

func (d *Drainer) observe(kind, name string, valueMs float64, channel string) {
	if d == nil || d.Metrics == nil {
		return
	}
	d.Metrics.Observe(kind, name, valueMs, "ok", channel)
}

func queueAgeMs(now, journaledAt time.Time) float64 {
	if journaledAt.IsZero() {
		return 0
	}
	age := now.Sub(journaledAt).Milliseconds()
	if age < 0 {
		return 0
	}
	return float64(age)
}

func isoMillis(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format("2006-01-02T15:04:05.000Z")
}

// LockedUntilOrNow resolves a claimed lease expiry; the claim update always
// writes a future lockedUntil, so a missing test value falls back to now+lease.
func (d Delivery) LockedUntilOrNow(now time.Time, leaseMs time.Duration) time.Time {
	if d.LockedUntil != nil {
		return *d.LockedUntil
	}
	return now.Add(leaseMs)
}

func newUUID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	const hex = "0123456789abcdef"
	out := make([]byte, 36)
	position := 0
	for i, b := range raw {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out[position] = '-'
			position++
		}
		out[position] = hex[b>>4]
		position++
		out[position] = hex[b&0x0f]
		position++
	}
	return string(out), nil
}
