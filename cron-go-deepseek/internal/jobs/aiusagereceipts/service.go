package aiusagereceipts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"dimacron/internal/usage"
)

// UnitTimeoutError mirrors the 20-second per-operation watchdog error.
type UnitTimeoutError struct{}

func (e *UnitTimeoutError) Error() string {
	return "AI usage operation exceeded its 20-second watchdog"
}

// Queue is the local Redis queue/lock boundary.
type Queue interface {
	Claim(ctx context.Context, now time.Time) (string, error)
	Complete(ctx context.Context, raw string) error
	Fail(ctx context.Context, raw string, invalid bool) error
	Reclaim(ctx context.Context) error
	IncrGeneration(ctx context.Context, channelID string) error
	TryLock(ctx context.Context, owner string, ttl time.Duration) (bool, error)
	ExtendLock(ctx context.Context, owner string, ttl time.Duration) (bool, error)
	ReleaseLock(ctx context.Context, owner string) (bool, error)
}

// Ledger is the local receipt/plan/dashboard/queue-health boundary.
type Ledger interface {
	PlanTier(ctx context.Context, channelID string) (usage.Tier, error)
	PersistReceipt(ctx context.Context, receipt usage.QueuedAiUsageReceipt, tier usage.Tier, now time.Time) (string, error)
	RefreshDashboards(ctx context.Context, stopping func() bool, bound func(context.Context, func(context.Context) error) error) (int, error)
	MonitorQueues(ctx context.Context) error
}

// Logger is the worker log boundary.
type Logger interface {
	Info(ctx context.Context, message string, fields map[string]any) error
	Error(ctx context.Context, message string, fields map[string]any) error
}

type counts struct {
	Processed  int
	Inserted   int
	Duplicates int
	Expired    int
	Invalid    int
	Failed     int
}

func (c counts) Fields() map[string]any {
	return map[string]any{
		"processed": c.Processed, "inserted": c.Inserted, "duplicates": c.Duplicates,
		"expired": c.Expired, "invalid": c.Invalid, "failed": c.Failed,
	}
}

type planEntry struct {
	tier      usage.Tier
	expiresAt time.Time
}

// PassResult mirrors the worker pass outcome.
type PassResult struct {
	Events    int
	Failed    bool
	Ready     bool
	Processed int
}

type batchResult struct {
	Processed int
	Success   bool
	Ready     bool
}

type nextResult struct {
	Null    bool
	Handled bool
}

// Service holds the worker's bounded receipt decisions.
type Service struct {
	queue     Queue
	ledger    Ledger
	logger    Logger
	cfg       Config
	now       func() time.Time
	plan      map[string]planEntry
	lastMaint time.Time
}

// NewService builds the receipt service over local interfaces.
func NewService(queue Queue, ledger Ledger, logger Logger, cfg Config, now func() time.Time) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		queue: queue, ledger: ledger, logger: logger, cfg: cfg, now: now,
		plan: make(map[string]planEntry),
	}
}

func unitCall[T any](ctx context.Context, limit time.Duration, work func(context.Context) (T, error)) (T, error) {
	var zero T
	if limit <= 0 {
		return work(ctx)
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct {
		value T
		err   error
	}, 1)
	go func() {
		value, err := work(workCtx)
		done <- struct {
			value T
			err   error
		}{value: value, err: err}
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case result := <-done:
		return result.value, result.err
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-timer.C:
		return zero, &UnitTimeoutError{}
	}
}

func unitDone(ctx context.Context, limit time.Duration, work func(context.Context) error) error {
	_, err := unitCall(ctx, limit, func(workCtx context.Context) (struct{}, error) {
		return struct{}{}, work(workCtx)
	})
	return err
}

// Pass runs one batch and maintenance step.
func (s *Service) Pass(ctx context.Context, once bool) (PassResult, error) {
	batch, err := s.runBatch(ctx, once)
	if err != nil {
		return PassResult{}, err
	}
	if err := s.maintain(ctx, once); err != nil {
		return PassResult{}, err
	}
	events := 0
	if batch.Success {
		events = batch.Processed
	}
	return PassResult{Events: events, Failed: !batch.Success, Ready: batch.Ready, Processed: batch.Processed}, nil
}

func (s *Service) maintain(ctx context.Context, once bool) error {
	if ctx.Err() != nil {
		return nil
	}
	now := s.now()
	if !once && !s.lastMaint.IsZero() && now.Sub(s.lastMaint) < s.cfg.MaintenanceAge {
		return nil
	}
	bound := func(boundCtx context.Context, work func(context.Context) error) error {
		return unitDone(boundCtx, s.cfg.UnitLimit, work)
	}
	stopping := func() bool { return ctx.Err() != nil }
	if _, err := s.ledger.RefreshDashboards(ctx, stopping, bound); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := unitDone(ctx, s.cfg.UnitLimit, func(workCtx context.Context) error {
		return s.ledger.MonitorQueues(workCtx)
	}); err != nil {
		return err
	}
	s.lastMaint = s.now()
	return nil
}

func (s *Service) runBatch(ctx context.Context, once bool) (batchResult, error) {
	idle := batchResult{Processed: 0, Success: true, Ready: false}
	if ctx.Err() != nil {
		return idle, nil
	}
	owner := fmt.Sprintf("%d-%d", os.Getpid(), s.now().UnixMilli())
	var acquired bool
	if err := unitDone(ctx, s.cfg.UnitLimit, func(workCtx context.Context) error {
		value, err := s.queue.TryLock(workCtx, owner, s.cfg.LockTTL)
		acquired = value
		return err
	}); err != nil {
		return idle, err
	}
	if !acquired {
		return idle, nil
	}
	var lockLost atomic.Bool
	hbCtx, stopHeartbeat := context.WithCancel(context.Background())
	hbDone := make(chan struct{})
	heartbeatInterval := s.cfg.LockTTL / 3
	if heartbeatInterval < 5*time.Second {
		heartbeatInterval = 5 * time.Second
	}
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				extended, err := s.queue.ExtendLock(hbCtx, owner, s.cfg.LockTTL)
				if err != nil || !extended {
					lockLost.Store(true)
				}
			}
		}
	}()

	var current counts
	success := true
	released := false
	var failure error
	func() {
		defer func() {
			stopHeartbeat()
			<-hbDone
		}()
		if ctx.Err() == nil {
			if err := unitDone(ctx, s.cfg.UnitLimit, func(workCtx context.Context) error {
				return s.queue.Reclaim(workCtx)
			}); err != nil {
				failure = err
			} else {
				for ctx.Err() == nil && !lockLost.Load() && current.Processed < s.cfg.BatchSize {
					next, err := unitCall(ctx, s.cfg.UnitLimit, func(workCtx context.Context) (nextResult, error) {
						return s.processNext(workCtx, &current)
					})
					if err != nil {
						failure = err
						break
					}
					if next.Null {
						break
					}
					if !next.Handled {
						success = false
					}
				}
			}
		}
		if failure == nil && (current.Processed > 0 || once) {
			if err := s.logger.Info(ctx, "AI usage receipt batch completed", current.Fields()); err != nil {
				failure = err
			}
		}
	}()

	var timeoutErr *UnitTimeoutError
	if errors.As(failure, &timeoutErr) {
		// A stalled step may still be running: keep the lock until its TTL.
		return batchResult{}, failure
	}
	cleanupCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		cleanupCtx, cancel = context.WithTimeout(context.Background(), s.cfg.UnitLimit)
		defer cancel()
	}
	if err := unitDone(cleanupCtx, s.cfg.UnitLimit, func(workCtx context.Context) error {
		value, err := s.queue.ReleaseLock(workCtx, owner)
		released = value
		return err
	}); err != nil {
		if failure == nil {
			failure = err
		}
	}
	if failure != nil {
		return batchResult{}, failure
	}
	ready := success && current.Processed == s.cfg.BatchSize && ctx.Err() == nil && !lockLost.Load() && released
	return batchResult{Processed: current.Processed, Success: success, Ready: ready}, nil
}

func (s *Service) processNext(ctx context.Context, current *counts) (nextResult, error) {
	raw, err := s.queue.Claim(ctx, s.now())
	if err != nil {
		return nextResult{}, err
	}
	if raw == "" {
		return nextResult{Null: true}, nil
	}
	current.Processed++
	receipt := usage.ParseQueuedAiUsageReceipt(raw)
	if receipt == nil {
		current.Invalid++
		if err := s.queue.Fail(ctx, raw, true); err != nil {
			return nextResult{}, err
		}
		return nextResult{Handled: false}, nil
	}
	persistErr := func() error {
		tier, err := s.resolvePlan(ctx, receipt.ChannelID)
		if err != nil {
			return err
		}
		result, err := s.ledger.PersistReceipt(ctx, *receipt, tier, s.now())
		if err != nil {
			return err
		}
		switch result {
		case "inserted":
			current.Inserted++
		case "duplicate":
			current.Duplicates++
		default:
			current.Expired++
		}
		if err := s.queue.Complete(ctx, raw); err != nil {
			return err
		}
		if err := s.queue.IncrGeneration(ctx, receipt.ChannelID); err != nil {
			return err
		}
		return nil
	}()
	if persistErr != nil {
		current.Failed++
		if err := s.queue.Fail(ctx, raw, false); err != nil {
			return nextResult{}, err
		}
		if err := s.logger.Error(ctx, "Receipt persistence failed; requeued or retained in dead letters", map[string]any{
			"channelID": receipt.ChannelID,
			"error":     persistErr.Error(),
		}); err != nil {
			return nextResult{}, err
		}
		return nextResult{Handled: false}, nil
	}
	return nextResult{Handled: true}, nil
}

func (s *Service) resolvePlan(ctx context.Context, channelID string) (usage.Tier, error) {
	now := s.now()
	if cached, exists := s.plan[channelID]; exists && cached.expiresAt.After(now) {
		return cached.tier, nil
	}
	tier, err := s.ledger.PlanTier(ctx, channelID)
	if err != nil {
		return "", err
	}
	s.plan[channelID] = planEntry{tier: tier, expiresAt: now.Add(planCacheTTL)}
	return tier, nil
}
