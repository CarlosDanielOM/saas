package eventsubreconciliation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"dimacron/internal/eventsub"
	"dimacron/internal/platform"
)

// Locker is the Redis lock boundary used for the worker lock, owner-token
// renewal and token-checked release.
type Locker interface {
	AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	RenewLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	ReleaseLock(ctx context.Context, key, token string) error
	LockOwner(ctx context.Context, key string) (string, error)
}

// Reconciler is the bounded reconciliation operation invoked under the lock.
type Reconciler interface {
	Reconcile(ctx context.Context, options eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error)
}

// Service owns the due-time schedule, lock heartbeat, cancellation checks and
// worker logging around one reconciliation pass.
type Service struct {
	cfg        Config
	locker     Locker
	reconciler Reconciler
	log        platform.Logger
	clock      platform.Clock

	initialized bool
	nextRunAt   time.Time
}

// NewService constructs the service over local dependency interfaces.
func NewService(cfg Config, locker Locker, reconciler Reconciler, logger platform.Logger, clock platform.Clock) *Service {
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &Service{
		cfg:        cfg,
		locker:     locker,
		reconciler: reconciler,
		log:        logger,
		clock:      clock,
	}
}

// Initialize fixes the first due time from the current clock. With run-on-start
// false the first reconciliation waits one full interval unless the worker is
// in --once mode (which always runs immediately).
func (s *Service) Initialize() {
	now := s.clock.Now()
	if s.cfg.RunOnce || s.cfg.RunOnStart {
		s.nextRunAt = now
	} else {
		s.nextRunAt = now.Add(s.cfg.Interval)
	}
	s.initialized = true
}

// Pass runs one due reconciliation attempt under the worker lock. A lock held
// by another process is a silent no-op.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !s.initialized {
		s.Initialize()
	}
	now := s.clock.Now()
	if !s.cfg.RunOnce && now.Before(s.nextRunAt) {
		return platform.Outcome{}, nil
	}
	outcome, err := s.runLocked(ctx)
	s.nextRunAt = s.clock.Now().Add(s.cfg.Interval)
	return outcome, err
}

// Delay waits until the next scheduled run, including after a failed pass.
func (s *Service) Delay(_ platform.Outcome, _ error) time.Duration {
	if !s.initialized {
		return 0
	}
	remaining := s.nextRunAt.Sub(s.clock.Now())
	if remaining < 0 {
		return 0
	}
	return remaining
}

func (s *Service) logLine(ctx context.Context, level, message string, fields map[string]any, destination string) {
	if s.log == nil {
		return
	}
	_ = s.log.Log(ctx, level, logWorker, message, fields, platform.LogOptions{Destination: destination})
}

func (s *Service) runLocked(ctx context.Context) (platform.Outcome, error) {
	owner := fmt.Sprintf("%d-%d", os.Getpid(), s.clock.Now().UnixMilli())
	acquired, err := s.locker.AcquireLock(ctx, s.cfg.LockKey, owner, s.cfg.LockTTL)
	if err != nil {
		return platform.Outcome{}, err
	}
	if !acquired {
		return platform.Outcome{}, nil
	}

	var lockLost atomic.Bool
	stopHeartbeat := make(chan struct{})
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		s.heartbeat(owner, &lockLost, stopHeartbeat)
	}()

	shouldContinue := func(checkCtx context.Context) (bool, error) {
		if checkCtx == nil {
			checkCtx = context.Background()
		}
		if err := checkCtx.Err(); err != nil {
			return false, err
		}
		if lockLost.Load() {
			return false, nil
		}
		current, err := s.locker.LockOwner(checkCtx, s.cfg.LockKey)
		if err != nil {
			return false, err
		}
		return current == owner, nil
	}
	ratio := s.cfg.UnhealthyRatio
	minCount := s.cfg.UnhealthyMin
	options := eventsub.ReconcileOptions{
		RequestDelay:           s.cfg.RequestDelay,
		MissingGrace:           s.cfg.MissingGrace,
		CircuitBreakerRatio:    &ratio,
		CircuitBreakerMinCount: &minCount,
		ShouldContinue:         shouldContinue,
	}
	result, reconcileErr := s.reconciler.Reconcile(ctx, options)
	close(stopHeartbeat)
	<-heartbeatDone

	releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	releaseErr := s.locker.ReleaseLock(releaseCtx, s.cfg.LockKey, owner)
	cancel()

	if reconcileErr != nil {
		if ctx.Err() != nil {
			// Graceful cancellation/shutdown: platform.Run turns this into a
			// clean exit (except an interrupted --once run).
			if releaseErr != nil {
				return platform.Outcome{}, errors.Join(reconcileErr, releaseErr)
			}
			return platform.Outcome{}, reconcileErr
		}
		if errors.Is(reconcileErr, eventsub.ErrOwnershipLost) && lockLost.Load() {
			if releaseErr != nil {
				return platform.Outcome{}, releaseErr
			}
			return platform.Outcome{}, nil
		}
		s.logLine(ctx, platform.LogLevelError, "EventSub reconciliation failed",
			map[string]any{"error": reconcileErr.Error()}, platform.LogDestinationBoth)
		if releaseErr != nil {
			return platform.Outcome{}, errors.Join(reconcileErr, releaseErr)
		}
		return platform.Outcome{}, reconcileErr
	}
	if releaseErr != nil {
		return platform.Outcome{}, releaseErr
	}
	s.logLine(ctx, platform.LogLevelInfo, "EventSub reconciliation completed", result.Fields(),
		platform.LogDestinationConsole)
	return platform.Outcome{Events: 1}, nil
}

func (s *Service) heartbeat(owner string, lockLost *atomic.Bool, stop <-chan struct{}) {
	interval := heartbeatInterval(s.cfg.LockTTL)
	if interval <= 0 {
		return
	}
	timer := s.clock.After(interval)
	for {
		select {
		case <-stop:
			return
		case <-timer:
			renewCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			extended, err := s.locker.RenewLock(renewCtx, s.cfg.LockKey, owner, s.cfg.LockTTL)
			cancel()
			if err != nil || !extended {
				lockLost.Store(true)
			}
			timer = s.clock.After(interval)
		}
	}
}

func heartbeatInterval(ttl time.Duration) time.Duration {
	interval := ttl.Milliseconds() / 3
	if interval < 5000 {
		interval = 5000
	}
	return time.Duration(interval) * time.Millisecond
}
