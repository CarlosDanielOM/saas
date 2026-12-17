package followledger

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/ledger"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

// Dependencies are the bounded worker operations: clock, logging, Redis locks
// and queue operations, channel listing, and one channel sync.
type Dependencies interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
	Log(ctx context.Context, level, message string, fields map[string]any, channelID string)
	RefreshAccounts(ctx context.Context)
	AcquireDailyLock(ctx context.Context, key, runID string, ttl time.Duration) (bool, error)
	ReleaseDailyLock(ctx context.Context, key, runID string) error
	AcquireChannelLock(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	ReleaseChannelLock(ctx context.Context, key string) error
	PopJob(ctx context.Context, timeout time.Duration) (string, bool, error)
	PushQueue(ctx context.Context, payload string) error
	PushDeadLetter(ctx context.Context, payload string) error
	ClearDedupe(ctx context.Context, dedupeKey string) error
	ListChannelIDs(ctx context.Context) []string
	SyncChannel(ctx context.Context, channelID string, opts ledger.SyncOptions) ledger.SyncResult
}

type pacingClock struct {
	deps Dependencies
}

func (c pacingClock) Now() time.Time {
	return c.deps.Now()
}

func (c pacingClock) Sleep(ctx context.Context, d time.Duration) error {
	return c.deps.Sleep(ctx, d)
}

// Service owns the worker's daily sweep schedule, queue consumer and pacing.
// In scheduler mode the daily sweep runs in its own bounded goroutine, as the
// baseline's timer does, so a sweep and the queue consumer never delay each
// other. --once runs one synchronous sweep with no queue consumer.
type Service struct {
	cfg  Config
	deps Dependencies

	followersLimiter *ledger.RequestLimiter
	followingLimiter *ledger.RequestLimiter

	mu               sync.Mutex
	nextRunAt        time.Time
	runCtx           context.Context
	cancelRun        context.CancelFunc
	schedulerStarted bool
	schedulerDone    chan struct{}
	fatalErr         error
	dailyOutcomes    chan platform.Outcome
}

// NewService builds the worker service over its dependencies.
func NewService(deps Dependencies, cfg Config) *Service {
	if cfg.RequestDelay <= 0 {
		cfg.RequestDelay = time.Duration(requestDelayDefaultMS) * time.Millisecond
		cfg.RequestDelayMS = requestDelayDefaultMS
	}
	if cfg.WriteBatchSize <= 0 {
		cfg.WriteBatchSize = writeBatchDefaultSize
	}
	clock := pacingClock{deps: deps}
	return &Service{
		cfg:              cfg,
		deps:             deps,
		followersLimiter: ledger.NewRequestLimiter(cfg.RequestDelay, clock),
		followingLimiter: ledger.NewRequestLimiter(cfg.RequestDelay, clock),
	}
}

// Initialize logs bootstrap state and starts the normal-mode scheduler. The
// queue consumer is driven by Pass; in normal mode both run concurrently and
// independently, matching the baseline's detached queue loop and timer.
func (s *Service) Initialize(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	mode := "scheduler"
	if s.cfg.RunOnce {
		mode = "once"
	}
	s.deps.Log(ctx, "info", "Follow-ledger worker initialized", map[string]any{
		"mode":                     mode,
		"runOnStart":               s.cfg.RunOnStart,
		"requestDelayMs":           s.cfg.RequestDelayMS,
		"writeBatchSize":           s.cfg.WriteBatchSize,
		"queueBlockTimeoutSeconds": s.cfg.QueueBlockTimeoutSeconds,
		"channelLockSeconds":       s.cfg.ChannelLockSeconds,
	}, "")
	if s.cfg.RunOnce {
		return
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	s.mu.Lock()
	s.runCtx = runCtx
	s.cancelRun = cancelRun
	s.schedulerStarted = true
	s.schedulerDone = make(chan struct{})
	s.dailyOutcomes = make(chan platform.Outcome, 1)
	s.mu.Unlock()

	if s.cfg.RunOnStart {
		go s.schedulerLoop(runCtx, true, time.Time{})
		return
	}
	s.deps.Log(ctx, "info", "Run-on-start is disabled. Worker will process queued jobs and wait for 00:00 UTC sweep.", map[string]any{}, "")
	next := s.scheduleNext(ctx)
	go s.schedulerLoop(runCtx, false, next)
}

// scheduleNext logs and returns the next 00:00 UTC sweep boundary.
func (s *Service) scheduleNext(ctx context.Context) time.Time {
	now := s.deps.Now().UTC().Truncate(time.Millisecond)
	next := ledger.NextUTCMidnight(now)
	delay := next.Sub(now)
	if delay < 0 {
		delay = 0
	}
	s.mu.Lock()
	s.nextRunAt = next
	s.mu.Unlock()
	s.deps.Log(ctx, "info", "Scheduled next daily follow-ledger sync", map[string]any{
		"delayMs":      delay.Milliseconds(),
		"nextRunAtUtc": ledger.FormatISO(next),
	}, "")
	return next
}

// schedulerLoop mirrors the baseline timer: optionally run the startup sweep,
// then wait for each UTC midnight boundary without blocking the queue consumer.
func (s *Service) schedulerLoop(ctx context.Context, runNow bool, next time.Time) {
	defer close(s.schedulerDone)
	for {
		if runNow {
			if !s.runScheduledDaily(ctx) {
				return
			}
			if ctx.Err() != nil {
				return
			}
			next = s.scheduleNext(ctx)
			runNow = false
			continue
		}
		if ctx.Err() != nil {
			return
		}
		now := s.deps.Now().UTC().Truncate(time.Millisecond)
		delay := next.Sub(now)
		if delay < 0 {
			delay = 0
		}
		if err := s.waitDelay(ctx, delay); err != nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if !s.runScheduledDaily(ctx) {
			return
		}
		if ctx.Err() != nil {
			return
		}
		next = s.scheduleNext(ctx)
	}
}

type afterSource interface {
	After(time.Duration) <-chan time.Time
}

func (s *Service) waitDelay(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	if source, ok := s.deps.(afterSource); ok {
		timer := source.After(delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer:
			return nil
		}
	}
	return s.deps.Sleep(ctx, delay)
}

func (s *Service) runScheduledDaily(ctx context.Context) bool {
	processed, err := s.runDaily(ctx)
	if err != nil {
		s.setFatal(err)
		s.cancelRunContext()
		return false
	}
	if ctx.Err() != nil {
		return true
	}
	s.publishDailyOutcome(platform.Outcome{Events: processed})
	return true
}

func (s *Service) publishDailyOutcome(outcome platform.Outcome) {
	s.mu.Lock()
	outcomes := s.dailyOutcomes
	s.mu.Unlock()
	if outcomes == nil {
		return
	}
	select {
	case outcomes <- outcome:
	default:
		select {
		case previous := <-outcomes:
			outcome.Events += previous.Events
			outcome.Failed = outcome.Failed || previous.Failed
		default:
		}
		select {
		case outcomes <- outcome:
		default:
		}
	}
}

func (s *Service) takeDailyOutcome() (platform.Outcome, bool) {
	s.mu.Lock()
	outcomes := s.dailyOutcomes
	s.mu.Unlock()
	if outcomes == nil {
		return platform.Outcome{}, false
	}
	select {
	case outcome := <-outcomes:
		return outcome, true
	default:
		return platform.Outcome{}, false
	}
}

func (s *Service) setFatal(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	if s.fatalErr == nil {
		s.fatalErr = err
	}
	s.mu.Unlock()
}

func (s *Service) fatalError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fatalErr
}

func (s *Service) cancelRunContext() {
	s.mu.Lock()
	cancel := s.cancelRun
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Service) stopSchedulerAndWait() {
	s.mu.Lock()
	cancel := s.cancelRun
	started := s.schedulerStarted
	done := s.schedulerDone
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if started && done != nil {
		<-done
	}
}

func (s *Service) mergedPassContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	runCtx := s.runCtx
	s.mu.Unlock()
	merged, cancel := context.WithCancel(ctx)
	if runCtx == nil {
		return merged, cancel
	}
	stop := context.AfterFunc(runCtx, cancel)
	if runCtx.Err() != nil {
		cancel()
	}
	return merged, func() {
		stop()
		cancel()
	}
}

// Pass runs one platform loop step: in --once mode the single daily sweep;
// otherwise one queue consumer turn or a completed background sweep. The
// scheduler and queue consumer share limiters and channel locks, not turns.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.cfg.RunOnce {
		processed, err := s.runDaily(ctx)
		if err != nil {
			return platform.Outcome{}, err
		}
		return platform.Outcome{Events: processed}, nil
	}
	if fatal := s.fatalError(); fatal != nil {
		s.stopSchedulerAndWait()
		return platform.Outcome{}, fatal
	}
	if ctx.Err() != nil {
		s.stopSchedulerAndWait()
		if fatal := s.fatalError(); fatal != nil {
			return platform.Outcome{}, fatal
		}
		return platform.Outcome{}, nil
	}
	if outcome, ok := s.takeDailyOutcome(); ok {
		if fatal := s.fatalError(); fatal != nil {
			s.stopSchedulerAndWait()
			return platform.Outcome{}, fatal
		}
		return outcome, nil
	}

	passCtx, cancel := s.mergedPassContext(ctx)
	defer cancel()
	outcome, passErr := s.processQueue(passCtx)
	if fatal := s.fatalError(); fatal != nil {
		s.stopSchedulerAndWait()
		return platform.Outcome{}, fatal
	}
	if passErr != nil {
		s.stopSchedulerAndWait()
		return platform.Outcome{}, passErr
	}
	if ctx.Err() != nil || passCtx.Err() != nil {
		s.stopSchedulerAndWait()
		if fatal := s.fatalError(); fatal != nil {
			return platform.Outcome{}, fatal
		}
		return platform.Outcome{}, nil
	}
	return outcome, nil
}

// Delay returns the bounded retry wait after a failed sweep; the queue consumer
// handles its own 1 s error sleep and 1.5 s busy requeue sleep.
func (s *Service) Delay(_ platform.Outcome, err error) time.Duration {
	if err != nil {
		return queueErrorRetryDelay
	}
	return 0
}

func (s *Service) syncOptions() ledger.SyncOptions {
	return ledger.SyncOptions{
		WriteBatchSize:         s.cfg.WriteBatchSize,
		BeforeFollowersRequest: s.followersLimiter.WaitTurn,
		BeforeFollowingRequest: s.followingLimiter.WaitTurn,
	}
}

func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, lockCleanupTimeout)
}

func (s *Service) runDaily(ctx context.Context) (int, error) {
	runID := strconv.FormatInt(s.deps.Now().UnixMilli(), 10)
	acquired, err := s.deps.AcquireDailyLock(ctx, dailyLockKey, runID, s.cfg.LockTTL)
	if err != nil {
		return 0, err
	}
	if !acquired {
		s.deps.Log(ctx, "warn", "Daily follow-ledger sync already running. Skipping duplicate run.", map[string]any{}, "")
		return 0, nil
	}

	startedAt := s.deps.Now()
	s.deps.RefreshAccounts(ctx)
	channelIDs := s.deps.ListChannelIDs(ctx)
	s.deps.Log(ctx, "info", "Starting daily follow-ledger sync queue", map[string]any{
		"channels":       len(channelIDs),
		"requestDelayMs": s.cfg.RequestDelayMS,
		"writeBatchSize": s.cfg.WriteBatchSize,
	}, "")

	processed := 0
	failed := 0
	var unexpectedErr error

	for _, rawChannelID := range channelIDs {
		if ctx.Err() != nil {
			break
		}
		channelID := ledger.NormalizeValue(rawChannelID)
		lockKey := channelLockKey(channelID)
		lockValue := channelLockValue("daily_utc_sweep", s.deps.Now())
		hasLock, lockErr := s.deps.AcquireChannelLock(ctx, lockKey, lockValue, s.cfg.ChannelLockTTL)
		if lockErr != nil {
			if ctx.Err() != nil {
				break
			}
			unexpectedErr = lockErr
			break
		}
		if !hasLock {
			s.deps.Log(ctx, "warn", "Skipping daily follow-ledger sync because channel lock is busy", map[string]any{
				"channelID": channelID,
			}, channelID)
			continue
		}

		result := s.deps.SyncChannel(ctx, channelID, s.syncOptions())
		processed++
		if result.Error {
			failed++
			s.deps.Log(ctx, "warn", "Channel follow-ledger sync failed", map[string]any{
				"result": result.Fields(),
			}, channelID)
		} else {
			s.deps.Log(ctx, "info", "Channel follow-ledger sync completed", map[string]any{
				"result":   result.Fields(),
				"progress": fmt.Sprintf("%d/%d", processed, len(channelIDs)),
			}, channelID)
		}

		releaseCtx, cancel := cleanupContext(ctx)
		releaseErr := s.deps.ReleaseChannelLock(releaseCtx, lockKey)
		cancel()
		if releaseErr != nil {
			unexpectedErr = releaseErr
			break
		}
	}

	if unexpectedErr != nil {
		s.deps.Log(ctx, "error", "Unexpected error during daily follow-ledger sync", map[string]any{
			"error":      ledger.SafeMessage(unexpectedErr.Error(), "Unknown error"),
			"durationMs": s.deps.Now().Sub(startedAt).Milliseconds(),
		}, "")
	} else {
		s.deps.Log(ctx, "info", "Daily follow-ledger sync queue finished", map[string]any{
			"channels":   len(channelIDs),
			"processed":  processed,
			"failed":     failed,
			"durationMs": s.deps.Now().Sub(startedAt).Milliseconds(),
		}, "")
	}

	dailyReleaseCtx, cancelDaily := cleanupContext(ctx)
	releaseDailyErr := s.deps.ReleaseDailyLock(dailyReleaseCtx, dailyLockKey, runID)
	cancelDaily()
	if releaseDailyErr != nil {
		return processed, releaseDailyErr
	}
	return processed, nil
}

func (s *Service) processQueue(ctx context.Context) (platform.Outcome, error) {
	raw, ok, err := s.deps.PopJob(ctx, s.cfg.QueueBlockTimeout)
	if err != nil {
		if ctx.Err() != nil {
			return platform.Outcome{}, nil
		}
		s.logQueueError(ctx, err)
		s.sleepQueueRetry(ctx)
		return platform.Outcome{}, nil
	}
	if !ok {
		return platform.Outcome{}, nil
	}
	events, handleErr := s.handleQueuePayload(ctx, raw)
	if handleErr != nil {
		if ctx.Err() != nil {
			return platform.Outcome{}, nil
		}
		s.logQueueError(ctx, handleErr)
		s.sleepQueueRetry(ctx)
		return platform.Outcome{}, nil
	}
	return platform.Outcome{Events: events}, nil
}

func (s *Service) logQueueError(ctx context.Context, err error) {
	s.deps.Log(ctx, "error", "Queue consumer loop error", map[string]any{
		"error": ledger.SafeMessage(err.Error(), "Unknown error"),
	}, "")
}

func (s *Service) sleepQueueRetry(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	_ = s.deps.Sleep(ctx, queueErrorRetryDelay)
}

func (s *Service) handleQueuePayload(ctx context.Context, raw string) (int, error) {
	job, ok := queue.Parse(raw)
	if !ok {
		s.deps.Log(ctx, "warn", "Discarding invalid cron queue payload", map[string]any{
			"raw": raw,
		}, "")
		return 0, nil
	}
	if job.Job != ledger.JobName {
		serialized, err := queue.Serialize(job)
		if err != nil {
			return 0, err
		}
		if err := s.deps.PushDeadLetter(ctx, serialized); err != nil {
			return 0, err
		}
		s.deps.Log(ctx, "info", "Moved unsupported cron job to dead-letter queue", map[string]any{
			"job":   job.Job,
			"jobID": job.ID,
		}, "")
		if err := s.deps.ClearDedupe(ctx, job.DedupeKey); err != nil {
			return 0, err
		}
		return 0, nil
	}

	reason := ledger.CoerceReason(job.Data)
	channelID := jobChannelID(job)
	if channelID == "" {
		s.deps.Log(ctx, "warn", "Discarding follow-ledger cron job without channel ID", map[string]any{
			"job": jobFields(job),
		}, "")
		if err := s.deps.ClearDedupe(ctx, job.DedupeKey); err != nil {
			return 0, err
		}
		return 0, nil
	}

	lockKey := channelLockKey(channelID)
	lockValue := channelLockValue("queue:"+reason, s.deps.Now())
	hasLock, err := s.deps.AcquireChannelLock(ctx, lockKey, lockValue, s.cfg.ChannelLockTTL)
	if err != nil {
		return 0, err
	}
	if !hasLock {
		serialized, err := queue.Serialize(job)
		if err != nil {
			return 0, err
		}
		if err := s.deps.PushQueue(ctx, serialized); err != nil {
			return 0, err
		}
		if err := s.deps.Sleep(ctx, channelBusyRequeueDelay); err != nil {
			if ctx.Err() != nil {
				return 0, nil
			}
			return 0, err
		}
		return 0, nil
	}

	s.deps.Log(ctx, "info", "Processing queued follow-ledger sync job", map[string]any{
		"job": jobFields(job),
	}, channelID)
	result := s.deps.SyncChannel(ctx, channelID, s.syncOptions())
	if result.Error {
		s.deps.Log(ctx, "warn", "Queued follow-ledger sync job failed", map[string]any{
			"job":        jobFields(job),
			"syncResult": result.Fields(),
		}, channelID)
	} else {
		s.deps.Log(ctx, "info", "Queued follow-ledger sync job completed", map[string]any{
			"job":        jobFields(job),
			"syncResult": result.Fields(),
		}, channelID)
	}

	releaseCtx, cancel := cleanupContext(ctx)
	releaseErr := s.deps.ReleaseChannelLock(releaseCtx, lockKey)
	var clearErr error
	if releaseErr == nil {
		clearErr = s.deps.ClearDedupe(releaseCtx, job.DedupeKey)
	}
	cancel()
	if releaseErr != nil {
		return 0, releaseErr
	}
	if clearErr != nil {
		return 0, clearErr
	}
	if ctx.Err() != nil {
		return 0, nil
	}
	return 1, nil
}

func jobChannelID(job queue.Job) string {
	candidates := []any{job.ChannelID, job.AccountID, job.UserID}
	if job.Data != nil {
		candidates = append(candidates, doc.Get(job.Data, "channelID"))
	}
	for _, candidate := range candidates {
		if ledger.IsTruthy(candidate) {
			return ledger.NormalizeValue(candidate)
		}
	}
	return ""
}

func jobFields(job queue.Job) map[string]any {
	fields := map[string]any{
		"id":          job.ID,
		"job":         job.Job,
		"requestedAt": job.RequestedAt,
	}
	if job.RequestedBy != "" {
		fields["requestedBy"] = job.RequestedBy
	}
	if job.UserID != "" {
		fields["userID"] = job.UserID
	}
	if job.AccountID != "" {
		fields["accountID"] = job.AccountID
	}
	if job.ChannelID != "" {
		fields["channelID"] = job.ChannelID
	}
	if job.Data != nil {
		fields["data"] = job.Data
	}
	if job.DedupeKey != "" {
		fields["dedupeKey"] = job.DedupeKey
	}
	return fields
}

func channelLockKey(channelID string) string {
	return channelLockPrefix + ":" + ledger.NormalizeValue(channelID)
}

func channelLockValue(reason string, at time.Time) string {
	value := struct {
		Reason string `json:"reason"`
		At     string `json:"at"`
	}{
		Reason: reason,
		At:     ledger.FormatISO(at),
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "{}"
	}
	encoded := buffer.Bytes()
	if len(encoded) > 0 && encoded[len(encoded)-1] == '\n' {
		encoded = encoded[:len(encoded)-1]
	}
	return string(encoded)
}
