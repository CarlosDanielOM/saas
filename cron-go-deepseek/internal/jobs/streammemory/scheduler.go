package streammemory

import (
	"context"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

// ArmRuntime sets scheduler and recovery deadlines after bootstrap.
func (s *Service) ArmRuntime() {
	now := s.now()
	s.stateMu.Lock()
	s.nextSchedulerAt = now.Add(schedulerInterval)
	s.initialized = true
	s.stateMu.Unlock()
	s.nextRecoveryAt = time.Time{}
}

// StartupTick runs the optional run-on-start scheduler tick.
func (s *Service) StartupTick(ctx context.Context) error {
	_, err := s.SchedulerTick(ctx)
	return err
}

// RunOncePass executes the --once scheduler tick and releases the worker lock.
// It never consumes or recovers queued jobs.
func (s *Service) RunOncePass(ctx context.Context) (int, error) {
	count, err := s.SchedulerTick(ctx)
	if err != nil {
		return count, err
	}
	if err := s.ReleaseWorkerLock(ctx); err != nil {
		return count, err
	}
	return count, nil
}

func (s *Service) refreshWorkerLock(ctx context.Context) (bool, error) {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	if s.lockOwner == "" {
		return false, nil
	}
	return s.deps.RenewLock(ctx, s.cfg.LockKey, s.lockOwner, s.cfg.lockTTL())
}

func (s *Service) setFatal(err error) {
	if err == nil {
		return
	}
	s.stateMu.Lock()
	if s.fatalErr == nil {
		s.fatalErr = err
	}
	s.stateMu.Unlock()
}

func (s *Service) fatalError() error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.fatalErr
}

func (s *Service) cancelRunContext() {
	s.stateMu.Lock()
	cancel := s.cancelRun
	s.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Service) markWorkerLockLost(ctx context.Context) {
	s.log(ctx, platform.LogLevelWarn, "stream_memory", "Worker lock is no longer valid. Exiting queue consumer.", nil,
		platform.LogOptions{Destination: platform.LogDestinationConsole})
	s.setFatal(ErrWorkerLockLost)
	s.cancelRunContext()
}

// StartScheduler starts the independent normal-mode scheduler loop. It ticks
// the weekly/monthly UTC slots once per minute even while queue work blocks.
func (s *Service) StartScheduler(ctx context.Context) {
	if s == nil || s.cfg.RunOnce {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.stateMu.Lock()
	if s.schedulerManaged {
		s.stateMu.Unlock()
		return
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	s.runCtx = runCtx
	s.cancelRun = cancelRun
	s.schedulerManaged = true
	done := make(chan struct{})
	s.schedulerDone = done
	next := s.nextSchedulerAt
	if next.IsZero() {
		next = s.now().Add(schedulerInterval)
		s.nextSchedulerAt = next
	}
	s.stateMu.Unlock()
	go s.schedulerLoop(runCtx, done, next)
}

// StopScheduler cancels the scheduler and waits a bounded time for it to stop
// so the worker lock cannot be released while a tick is still running.
func (s *Service) StopScheduler() {
	if s == nil {
		return
	}
	s.stateMu.Lock()
	cancel := s.cancelRun
	done := s.schedulerDone
	s.cancelRun = nil
	s.runCtx = nil
	s.schedulerDone = nil
	s.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return
	}
	timer := time.NewTimer(releaseLockTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (s *Service) waitScheduler(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	timer := s.clock.After(delay)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer:
		return nil
	}
}

func (s *Service) schedulerLoop(ctx context.Context, done chan struct{}, next time.Time) {
	defer close(done)
	for {
		if ctx.Err() != nil || s.fatalError() != nil {
			return
		}
		if err := s.waitScheduler(ctx, next.Sub(s.now())); err != nil {
			return
		}
		if ctx.Err() != nil || s.fatalError() != nil {
			return
		}
		valid, err := s.refreshWorkerLock(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.setFatal(err)
			s.cancelRunContext()
			return
		}
		if !valid {
			s.markWorkerLockLost(ctx)
			return
		}
		if _, err := s.SchedulerTick(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log(ctx, platform.LogLevelError, "stream_memory", "Scheduler tick failed", map[string]any{
				"error": err.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
		if ctx.Err() != nil {
			return
		}
		next = next.Add(schedulerInterval)
		now := s.now()
		if !next.After(now) {
			next = now
		}
		s.stateMu.Lock()
		s.nextSchedulerAt = next
		s.stateMu.Unlock()
	}
}

// maybeSchedulerTick preserves direct Pass scheduling when no independent
// scheduler loop was started. When the loop is managed, Pass never ticks the
// scheduler itself, so ticks cannot overlap or duplicate.
func (s *Service) maybeSchedulerTick(ctx context.Context) {
	s.stateMu.Lock()
	managed := s.schedulerManaged
	initialized := s.initialized
	next := s.nextSchedulerAt
	s.stateMu.Unlock()
	if managed || !initialized || next.IsZero() || s.now().Before(next) {
		return
	}
	if _, err := s.SchedulerTick(ctx); err != nil && ctx.Err() == nil {
		s.log(ctx, platform.LogLevelError, "stream_memory", "Scheduler tick failed", map[string]any{
			"error": err.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
	}
	s.stateMu.Lock()
	s.nextSchedulerAt = s.now().Add(schedulerInterval)
	s.stateMu.Unlock()
}

func (s *Service) scheduleMaintenanceForCadence(ctx context.Context, cadence, periodToken string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	streamers, err := s.deps.GetStreamerIDs(ctx)
	if err != nil {
		return 0, err
	}
	if len(streamers) == 0 {
		return 0, nil
	}
	enqueued := 0
	for _, channelID := range streamers {
		if err := ctx.Err(); err != nil {
			return enqueued, err
		}
		result, enqueueErr := s.deps.EnqueueMaintenanceJob(
			ctx,
			channelID,
			cadence,
			periodToken,
			"stream_memory_worker_scheduler",
			cadence+"_scheduled",
		)
		if enqueueErr != nil {
			return enqueued, enqueueErr
		}
		if result.Enqueued {
			enqueued++
		}
	}
	s.log(ctx, platform.LogLevelInfo, "stream_memory", "Scheduled maintenance jobs for cadence", map[string]any{
		"cadence":     cadence,
		"periodToken": periodToken,
		"channels":    len(streamers),
		"enqueued":    enqueued,
	}, platform.LogOptions{Destination: platform.LogDestinationConsole})
	return enqueued, nil
}

// SchedulerTick mirrors runSchedulerTick: weekly and monthly UTC slots are
// checked independently and only fire once per period token. Ticks are
// serialized so a slow enqueue pass cannot overlap another tick.
func (s *Service) SchedulerTick(ctx context.Context) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.tickMu.Lock()
	defer s.tickMu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	now := s.now()
	utc := now.UTC()
	utcDay := int(utc.Weekday()) // Go Sunday=0 matches JS getUTCDay.
	utcHour := utc.Hour()
	utcMinute := utc.Minute()
	totalEnqueued := 0
	weeklyToken := memory.GetWeeklyMaintenancePeriodToken(now)
	if utcDay == int(s.cfg.WeeklyScheduleUTCDay) &&
		utcHour == int(s.cfg.WeeklyScheduleUTCHour) &&
		float64(utcMinute) >= s.cfg.WeeklyScheduleUTCMinute &&
		s.lastWeeklyPeriod != weeklyToken {
		s.lastWeeklyPeriod = weeklyToken
		enqueued, err := s.scheduleMaintenanceForCadence(ctx, "weekly", weeklyToken)
		if err != nil {
			return totalEnqueued, err
		}
		totalEnqueued += enqueued
	}
	if err := ctx.Err(); err != nil {
		return totalEnqueued, err
	}
	monthlyToken := memory.GetMonthlyMaintenancePeriodToken(now)
	if utc.Day() == int(s.cfg.MonthlyScheduleUTCDay) &&
		utcHour == int(s.cfg.MonthlyScheduleUTCHour) &&
		float64(utcMinute) >= s.cfg.MonthlyScheduleUTCMinute &&
		s.lastMonthlyPeriod != monthlyToken {
		s.lastMonthlyPeriod = monthlyToken
		enqueued, err := s.scheduleMaintenanceForCadence(ctx, "monthly", monthlyToken)
		if err != nil {
			return totalEnqueued, err
		}
		totalEnqueued += enqueued
	}
	return totalEnqueued, nil
}
