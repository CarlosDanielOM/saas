package growthdelivery

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// DrainResult is the worker's view of one bounded runtime outbox pass.
type DrainResult struct {
	Claimed   int
	Sent      int
	Rejected  int
	Retried   int
	Exhausted int
	Deferred  int
	Requests  int
	Halted    bool
}

// Store is the local interface for the bounded growth-delivery operations.
type Store interface {
	Initialize(ctx context.Context) error
	IdentifyCron()
	Heartbeat(ctx context.Context) error
	DrainRuntime(ctx context.Context) (DrainResult, error)
	DeliveryHealth(ctx context.Context) (map[string]any, error)
}

// WarnFunc logs a failed delivery pass as the TS worker does with console.warn.
type WarnFunc func(ctx context.Context, result DrainResult)

// Service contains the worker's bounded decisions over local interfaces.
type Service struct {
	store Store
	warn  WarnFunc
	idle  func(worked bool) time.Duration
}

func newService(store Store, warn WarnFunc) *Service {
	return &Service{store: store, warn: warn, idle: idleBackoff()}
}

func idleBackoff() func(worked bool) time.Duration {
	next := time.Second
	return func(worked bool) time.Duration {
		if worked {
			next = time.Second
			return 0
		}
		wait := next
		next *= 2
		if next > 5*time.Second {
			next = 5 * time.Second
		}
		return wait
	}
}

func drainFailed(result DrainResult) bool {
	return result.Halted || result.Retried > 0 || result.Rejected > 0 || result.Exhausted > 0
}

// Pass writes the producer heartbeat (at most once per minute), drains the
// runtime queue once and reports engine refusals/retries/halts as failed.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if err := s.store.Heartbeat(ctx); err != nil {
		return platform.Outcome{}, err
	}
	result, err := s.store.DrainRuntime(ctx)
	if err != nil {
		return platform.Outcome{}, err
	}
	failed := drainFailed(result)
	if failed && s.warn != nil {
		s.warn(ctx, result)
	}
	return platform.Outcome{Events: result.Sent, Failed: failed}, nil
}

// Delay returns 5 s after a failed/errored pass without events, else the idle
// backoff (0 after work, then 1/2/4/5 s).
func (s *Service) Delay(outcome platform.Outcome, err error) time.Duration {
	if err != nil || (outcome.Failed && outcome.Events == 0) {
		return retryDelay
	}
	return s.idle(outcome.Events > 0)
}

// Health reports the runtime queue backlog without inventing values.
func (s *Service) Health(ctx context.Context) (map[string]any, error) {
	return s.store.DeliveryHealth(ctx)
}
