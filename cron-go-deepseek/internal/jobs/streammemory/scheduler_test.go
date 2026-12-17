package streammemory

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

type manualTimer struct {
	deadline time.Time
	ch       chan time.Time
}

type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []manualTimer
	sleeps []time.Duration
	added  chan struct{}
}

func newManualClock(now time.Time) *manualClock {
	return &manualClock{now: now, added: make(chan struct{}, 64)}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, manualTimer{deadline: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	select {
	case c.added <- struct{}{}:
	default:
	}
	return ch
}

func (c *manualClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	c.Advance(d)
	return nil
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	fire := make([]chan time.Time, 0)
	keep := make([]manualTimer, 0, len(c.timers))
	for _, timer := range c.timers {
		if !timer.deadline.After(now) {
			fire = append(fire, timer.ch)
		} else {
			keep = append(keep, timer)
		}
	}
	c.timers = keep
	c.mu.Unlock()
	for _, ch := range fire {
		select {
		case ch <- now:
		default:
		}
	}
}

func (c *manualClock) WaitTimer(t *testing.T) {
	t.Helper()
	for i := 0; i < 1000000; i++ {
		select {
		case <-c.added:
			return
		default:
			runtime.Gosched()
		}
	}
	t.Fatal("clock timer was not registered")
}

// lockedDeps makes the existing fake deps safe to share between the
// scheduler loop, queue workflow and heartbeat goroutine. The workflow
// callback runs without the lock so tests can block it while the scheduler
// continues to tick.
type lockedDeps struct {
	mu   sync.Mutex
	deps *fakeDeps
}

func (l *lockedDeps) Claim(ctx context.Context, job queue.Job, queueKey, owner string) (queue.ClaimResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.Claim(ctx, job, queueKey, owner)
}

func (l *lockedDeps) Complete(ctx context.Context, claim queue.Claim) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.Complete(ctx, claim)
}

func (l *lockedDeps) Retry(ctx context.Context, claim queue.Claim, job queue.Job, due time.Time) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.Retry(ctx, claim, job, due)
}

func (l *lockedDeps) Dead(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.Dead(ctx, claim, reason)
}

func (l *lockedDeps) Uncertain(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.Uncertain(ctx, claim, reason)
}

func (l *lockedDeps) Renew(ctx context.Context, claim queue.Claim) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.Renew(ctx, claim)
}

func (l *lockedDeps) AssertActive(ctx context.Context, claim queue.Claim) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.AssertActive(ctx, claim)
}

func (l *lockedDeps) Recover(ctx context.Context, queueKey string, options queue.RecoverOptions) (queue.RecoverResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.Recover(ctx, queueKey, options)
}

func (l *lockedDeps) AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.AcquireLock(ctx, key, token, ttl)
}

func (l *lockedDeps) RenewLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.RenewLock(ctx, key, token, ttl)
}

func (l *lockedDeps) ReleaseLock(ctx context.Context, key, token string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.ReleaseLock(ctx, key, token)
}

func (l *lockedDeps) BLMove(ctx context.Context, source, destination string, timeout time.Duration) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.BLMove(ctx, source, destination, timeout)
}

func (l *lockedDeps) RPopLPush(ctx context.Context, source, destination string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.RPopLPush(ctx, source, destination)
}

func (l *lockedDeps) LPush(ctx context.Context, key, value string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.LPush(ctx, key, value)
}

func (l *lockedDeps) RPush(ctx context.Context, key, value string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.RPush(ctx, key, value)
}

func (l *lockedDeps) LRem(ctx context.Context, key string, count int64, value string) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.LRem(ctx, key, count, value)
}

func (l *lockedDeps) EvalInt(ctx context.Context, script string, keys []string, args []string) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.EvalInt(ctx, script, keys, args)
}

func (l *lockedDeps) GetStreamerIDs(ctx context.Context) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.GetStreamerIDs(ctx)
}

func (l *lockedDeps) EnqueueMaintenanceJob(ctx context.Context, channelID, cadence, periodToken, requestedBy, reason string) (memory.EnqueueJobResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deps.EnqueueMaintenanceJob(ctx, channelID, cadence, periodToken, requestedBy, reason)
}

func (l *lockedDeps) RecordJobMetric(ctx context.Context, input memory.StreamMemoryJobMetricInput) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deps.RecordJobMetric(ctx, input)
}

func (l *lockedDeps) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deps.Log(ctx, level, worker, message, fields, opt)
}

func (l *lockedDeps) RunStreamMemoryWorkflow(ctx context.Context, input memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error) {
	l.mu.Lock()
	l.deps.workflowCalls = append(l.deps.workflowCalls, input)
	fn := l.deps.workflowFn
	result := l.deps.workflowResult
	err := l.deps.workflowErr
	l.mu.Unlock()
	if fn != nil {
		return fn(input)
	}
	return result, err
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	for i := 0; i < 1000000; i++ {
		select {
		case <-ch:
			return
		default:
			runtime.Gosched()
		}
	}
	t.Fatal(what)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 1000000; i++ {
		if cond() {
			return
		}
		runtime.Gosched()
	}
	t.Fatal(what)
}

func waitResult(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	for i := 0; i < 1000000; i++ {
		select {
		case err := <-ch:
			return err
		default:
			runtime.Gosched()
		}
	}
	t.Fatal(what)
	return nil
}

func TestSchedulerTicksDuringSlowQueueWorkAcrossHourBoundary(t *testing.T) {
	start := time.Date(2024, 1, 7, 23, 59, 0, 0, time.UTC) // Sunday midnight boundary
	cfg := testServiceConfig(t)
	cfg.WeeklyScheduleUTCDay = 1 // Monday
	cfg.WeeklyScheduleUTCHour = 0
	cfg.WeeklyScheduleUTCMinute = 0
	cfg.MonthlyScheduleUTCDay = 2
	cfg.MonthlyScheduleUTCHour = 0
	cfg.MonthlyScheduleUTCMinute = 0

	clock := newManualClock(start)
	base := newFakeDeps(start)
	base.streamers = []string{"chan-ñ😀"}
	job := queue.Job{ID: "j-slow", Job: memory.StreamMemorySummaryJob, RequestedAt: "2024-01-07T23:59:00.000Z", ChannelID: "chan-ñ😀"}
	raw, err := queue.Serialize(job)
	if err != nil {
		t.Fatal(err)
	}
	base.queue = []string{raw}
	base.claimResult = queue.ClaimResult{
		Status: queue.ClaimStatusClaimed,
		Job:    job,
		Claim:  &queue.Claim{IntentID: "intent-slow", QueueKey: memory.StreamMemoryQueueKey, Owner: "owner", Token: "tok"},
	}
	base.locks[cfg.LockKey] = "owner"
	workflowStarted := make(chan struct{})
	releaseWorkflow := make(chan struct{})
	base.workflowFn = func(memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error) {
		close(workflowStarted)
		<-releaseWorkflow
		return memory.RunStreamMemoryWorkflowResult{Error: false, Status: "applied"}, nil
	}
	deps := &lockedDeps{deps: base}
	svc := NewService(deps, deps, cfg, clock)
	svc.lockMu.Lock()
	svc.lockOwner = "owner"
	svc.lockHeld = true
	svc.lockMu.Unlock()
	svc.ArmRuntime()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartScheduler(ctx)
	defer svc.StopScheduler()
	clock.WaitTimer(t)

	passDone := make(chan error, 1)
	go func() {
		_, passErr := svc.Pass(context.Background())
		passDone <- passErr
	}()
	waitSignal(t, workflowStarted, "queue workflow did not start")
	clock.Advance(time.Minute) // crosses into Monday 00:00 UTC while queue work is blocked
	waitUntil(t, "scheduler did not enqueue during blocked queue work", func() bool {
		deps.mu.Lock()
		defer deps.mu.Unlock()
		return len(base.enqueueLog) > 0
	})
	deps.mu.Lock()
	enqueued := append([]enqueueCall(nil), base.enqueueLog...)
	deps.mu.Unlock()
	if len(enqueued) != 1 || enqueued[0].channelID != "chan-ñ😀" || enqueued[0].cadence != "weekly" ||
		enqueued[0].periodToken != "2024-W02" || enqueued[0].requestedBy != "stream_memory_worker_scheduler" ||
		enqueued[0].reason != "weekly_scheduled" {
		t.Fatalf("enqueued during slow queue = %+v", enqueued)
	}
	select {
	case passErr := <-passDone:
		t.Fatalf("Pass finished before blocking workflow was released: %v", passErr)
	default:
	}
	close(releaseWorkflow)
	if passErr := waitResult(t, passDone, "queue pass did not finish"); passErr != nil {
		t.Fatalf("Pass error = %v", passErr)
	}
}

func TestSchedulerTickIndependentCadencesSameMinute(t *testing.T) {
	start := time.Date(2024, 1, 1, 0, 45, 0, 0, time.UTC) // Monday, late in the configured hour
	cfg := testServiceConfig(t)
	cfg.WeeklyScheduleUTCDay = 1
	cfg.WeeklyScheduleUTCHour = 0
	cfg.WeeklyScheduleUTCMinute = 15
	cfg.MonthlyScheduleUTCDay = 1
	cfg.MonthlyScheduleUTCHour = 0
	cfg.MonthlyScheduleUTCMinute = 30
	deps := newFakeDeps(start)
	deps.streamers = []string{"a", "b-ñ"}
	svc := NewService(deps, deps, cfg, deps.clock)
	count, err := svc.SchedulerTick(context.Background())
	if err != nil || count != 4 {
		t.Fatalf("late-hour tick = %d %v", count, err)
	}
	if len(deps.enqueueLog) != 4 ||
		deps.enqueueLog[0].cadence != "weekly" || deps.enqueueLog[0].periodToken != "2024-W01" ||
		deps.enqueueLog[2].cadence != "monthly" || deps.enqueueLog[2].periodToken != "2024-01" {
		t.Fatalf("independent cadence enqueue = %+v", deps.enqueueLog)
	}
	count, err = svc.SchedulerTick(context.Background())
	if err != nil || count != 0 || len(deps.enqueueLog) != 4 {
		t.Fatalf("duplicate same-minute tick = %d %v %+v", count, err, deps.enqueueLog)
	}
}

func TestSchedulerLockFenceStopsBeforeEnqueue(t *testing.T) {
	start := time.Date(2024, 1, 1, 0, 14, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	cfg.WeeklyScheduleUTCDay = 1
	cfg.WeeklyScheduleUTCHour = 0
	cfg.WeeklyScheduleUTCMinute = 15
	cfg.MonthlyScheduleUTCDay = 2
	cfg.MonthlyScheduleUTCHour = 0
	cfg.MonthlyScheduleUTCMinute = 15
	clock := newManualClock(start)
	base := newFakeDeps(start)
	base.streamers = []string{"a-ñ"}
	base.renewLockFn = func(context.Context, string, string, time.Duration) (bool, error) {
		return false, nil
	}
	deps := &lockedDeps{deps: base}
	svc := NewService(deps, deps, cfg, clock)
	svc.lockMu.Lock()
	svc.lockOwner = "owner"
	svc.lockHeld = true
	svc.lockMu.Unlock()
	svc.ArmRuntime()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartScheduler(ctx)
	defer svc.StopScheduler()
	clock.WaitTimer(t)
	clock.Advance(time.Minute)
	waitUntil(t, "scheduler did not stop on lost worker lock", func() bool {
		return svc.fatalError() != nil
	})
	if !errors.Is(svc.fatalError(), ErrWorkerLockLost) {
		t.Fatalf("fatal error = %v, want ErrWorkerLockLost", svc.fatalError())
	}
	deps.mu.Lock()
	enqueued := append([]enqueueCall(nil), base.enqueueLog...)
	logs := append([]logCall(nil), base.logs...)
	deps.mu.Unlock()
	if len(enqueued) != 0 {
		t.Fatalf("lost worker lock still enqueued: %+v", enqueued)
	}
	foundLockLog := false
	for _, entry := range logs {
		if entry.message == "Worker lock is no longer valid. Exiting queue consumer." {
			foundLockLog = true
		}
	}
	if !foundLockLog {
		t.Fatalf("missing lock loss log: %+v", logs)
	}
	if _, err := svc.Pass(context.Background()); !errors.Is(err, ErrWorkerLockLost) {
		t.Fatalf("Pass after scheduler lock loss = %v", err)
	}
}

func TestPassRefreshesWorkerLockBeforeSchedulerFallback(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 15, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	cfg.WeeklyScheduleUTCDay = 1
	cfg.WeeklyScheduleUTCHour = 0
	cfg.WeeklyScheduleUTCMinute = 15
	cfg.MonthlyScheduleUTCDay = 2
	deps := newFakeDeps(now)
	deps.streamers = []string{"a-ñ"}
	deps.renewLockFn = func(context.Context, string, string, time.Duration) (bool, error) {
		return false, nil
	}
	svc := NewService(deps, deps, cfg, deps.clock)
	svc.lockMu.Lock()
	svc.lockOwner = "owner"
	svc.lockHeld = true
	svc.lockMu.Unlock()
	svc.stateMu.Lock()
	svc.initialized = true
	svc.nextSchedulerAt = now.Add(-time.Second)
	svc.stateMu.Unlock()
	if _, err := svc.Pass(context.Background()); !errors.Is(err, ErrWorkerLockLost) {
		t.Fatalf("Pass lock loss = %v", err)
	}
	if len(deps.enqueueLog) != 0 {
		t.Fatalf("lost worker lock scheduled jobs: %+v", deps.enqueueLog)
	}
}

func TestRunOncePassSchedulesOnlyAndReleasesWorkerLock(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 15, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	cfg.RunOnce = true
	cfg.MonthlyScheduleUTCDay = 2
	deps := newFakeDeps(now)
	deps.streamers = []string{"chan-ñ"}
	queued := queue.Job{ID: "j-untouched", Job: memory.StreamMemorySummaryJob, RequestedAt: "2024-01-01T00:15:00.000Z", ChannelID: "chan-ñ"}
	raw, err := queue.Serialize(queued)
	if err != nil {
		t.Fatal(err)
	}
	deps.queue = []string{raw}
	deps.locks[cfg.LockKey] = "owner"
	svc := NewService(deps, deps, cfg, deps.clock)
	svc.lockMu.Lock()
	svc.lockOwner = "owner"
	svc.lockHeld = true
	svc.lockMu.Unlock()
	count, err := svc.RunOncePass(context.Background())
	if err != nil || count != 1 {
		t.Fatalf("RunOncePass = %d %v", count, err)
	}
	if len(deps.enqueueLog) != 1 || deps.enqueueLog[0].cadence != "weekly" || deps.enqueueLog[0].channelID != "chan-ñ" {
		t.Fatalf("RunOncePass enqueue = %+v", deps.enqueueLog)
	}
	if len(deps.releaseLog) != 1 || deps.releaseLog[0].key != cfg.LockKey || deps.releaseLog[0].token != "owner" {
		t.Fatalf("RunOncePass release = %+v", deps.releaseLog)
	}
	if svc.lockHeld || len(deps.queue) != 1 || deps.queue[0] != raw || deps.rpopCalls != 0 || deps.recoverCalls != 0 || len(deps.claimCalls) != 0 || deps.lremCalls != 0 {
		t.Fatalf("RunOncePass touched queue state lockHeld=%v queue=%v rpop=%d recover=%d claim=%+v lrem=%d",
			svc.lockHeld, deps.queue, deps.rpopCalls, deps.recoverCalls, deps.claimCalls, deps.lremCalls)
	}
}

func TestSchedulerStopCancelsWithoutTicking(t *testing.T) {
	start := time.Date(2024, 1, 1, 0, 14, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	cfg.WeeklyScheduleUTCDay = 1
	cfg.WeeklyScheduleUTCHour = 0
	cfg.WeeklyScheduleUTCMinute = 15
	cfg.MonthlyScheduleUTCDay = 2
	cfg.MonthlyScheduleUTCHour = 0
	cfg.MonthlyScheduleUTCMinute = 15
	clock := newManualClock(start)
	base := newFakeDeps(start)
	base.streamers = []string{"a"}
	deps := &lockedDeps{deps: base}
	svc := NewService(deps, deps, cfg, clock)
	svc.lockMu.Lock()
	svc.lockOwner = "owner"
	svc.lockHeld = true
	svc.lockMu.Unlock()
	svc.ArmRuntime()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartScheduler(ctx)
	clock.WaitTimer(t)
	svc.StopScheduler()
	svc.StopScheduler()
	clock.Advance(time.Minute)
	for i := 0; i < 100; i++ {
		runtime.Gosched()
	}
	deps.mu.Lock()
	enqueued := len(base.enqueueLog)
	deps.mu.Unlock()
	if enqueued != 0 {
		t.Fatalf("stopped scheduler enqueued %d jobs", enqueued)
	}
}

func TestProcessJobInterruptedCancellationRecordsUncertainAndReleases(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	job := queue.Job{ID: "j-cancel", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch-ñ"}
	deps := claimedDeps(now, job)
	ctx, cancel := context.WithCancel(context.Background())
	deps.workflowFn = func(memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error) {
		cancel()
		return memory.RunStreamMemoryWorkflowResult{}, ctx.Err()
	}
	deps.uncertainOK = true
	svc := NewService(deps, deps, testServiceConfig(t), deps.clock)
	removed, err := svc.processJob(ctx, job, "owner")
	if err != nil || !removed {
		t.Fatalf("interrupted processJob = %v %v", removed, err)
	}
	if len(deps.uncertainLog) != 1 || deps.uncertainLog[0] != "context canceled" {
		t.Fatalf("uncertain transition = %+v", deps.uncertainLog)
	}
	if len(deps.uncertainCtxErrs) != 1 || deps.uncertainCtxErrs[0] != nil {
		t.Fatalf("uncertain ctx errs = %+v", deps.uncertainCtxErrs)
	}
	if len(deps.completeLog) != 0 {
		t.Fatalf("interrupted job completed: %+v", deps.completeLog)
	}
	if len(deps.releaseLog) != 1 || deps.releaseLog[0].key != "cron:stream-memory:running:ch-ñ" {
		t.Fatalf("interrupted job did not release channel lock: %+v", deps.releaseLog)
	}
}

func TestConsumeOneInterruptedCleanupAndRestoreUseBoundedContexts(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	job := queue.Job{ID: "j-interrupted", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch-ñ"}
	raw, err := queue.Serialize(job)
	if err != nil {
		t.Fatal(err)
	}

	// Cancellation after effects must still record uncertain and remove the
	// processing payload with a fresh bounded cleanup context.
	deps := claimedDeps(now, job)
	deps.queue = []string{raw}
	ctx, cancel := context.WithCancel(context.Background())
	deps.workflowFn = func(memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error) {
		cancel()
		return memory.RunStreamMemoryWorkflowResult{}, ctx.Err()
	}
	svc := NewService(deps, deps, cfg, deps.clock)
	svc.lockMu.Lock()
	svc.lockOwner = "owner"
	svc.lockHeld = true
	svc.lockMu.Unlock()
	svc.nextRecoveryAt = now.Add(time.Minute)
	outcome, err := svc.consumeOne(ctx)
	if err != nil || outcome.Events != 1 {
		t.Fatalf("canceled consumeOne = %+v %v", outcome, err)
	}
	if deps.lremCalls != 1 || len(deps.uncertainLog) != 1 || deps.uncertainCtxErrs[0] != nil {
		t.Fatalf("canceled consume transitions lrem=%d uncertain=%+v ctx=%+v", deps.lremCalls, deps.uncertainLog, deps.uncertainCtxErrs)
	}

	// A claim failure after cancellation still restores the adopted legacy
	// payload using a bounded cleanup context.
	deps = newFakeDeps(now)
	deps.queue = []string{raw}
	svc = NewService(deps, deps, cfg, deps.clock)
	svc.lockMu.Lock()
	svc.lockOwner = "owner"
	svc.lockHeld = true
	svc.lockMu.Unlock()
	svc.nextRecoveryAt = now.Add(time.Minute)
	ctx2, cancel2 := context.WithCancel(context.Background())
	deps.claimFn = func(queue.Job) (queue.ClaimResult, error) {
		cancel2()
		return queue.ClaimResult{}, errors.New("claim failed")
	}
	_, err = svc.consumeOne(ctx2)
	if err == nil || err.Error() != "claim failed" {
		t.Fatalf("canceled claim consumeOne err = %v", err)
	}
	if len(deps.evalCalls) != 1 || deps.evalCtxErrs[0] != nil || deps.evalCalls[0].args[0] != "owner" {
		t.Fatalf("restore eval calls=%+v ctx=%+v", deps.evalCalls, deps.evalCtxErrs)
	}
}

func TestConsumeOneRecoveryStopsBetweenItemsOnCancellation(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	ctx, cancel := context.WithCancel(context.Background())
	deps.rpopFn = func(context.Context) (string, error) {
		cancel()
		return `{"id":"recovered","job":"stream-memory-summary","requestedAt":"2026-12-17T12:00:00.000Z"}`, nil
	}
	svc := NewService(deps, deps, testServiceConfig(t), deps.clock)
	_, err := svc.consumeOne(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted recovery err = %v", err)
	}
	if deps.rpopCalls != 1 {
		t.Fatalf("recovery moved %d payloads after cancellation, want 1", deps.rpopCalls)
	}
	if deps.recoverCalls != 0 {
		t.Fatalf("durable recovery ran after cancellation: %d", deps.recoverCalls)
	}
	if !svc.nextRecoveryAt.IsZero() {
		t.Fatalf("interrupted recovery advanced nextRecoveryAt: %v", svc.nextRecoveryAt)
	}
}

func TestProcessJobHeartbeatRenewalFailureStopsWithoutReplay(t *testing.T) {
	for _, kind := range []string{"claim", "channel"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
			cfg := testServiceConfig(t)
			job := queue.Job{ID: "j-heartbeat-" + kind, Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch-ñ"}
			base := claimedDeps(now, job)
			clock := newManualClock(now)
			workflowStarted := make(chan struct{})
			releaseWorkflow := make(chan struct{})
			base.workflowFn = func(memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error) {
				close(workflowStarted)
				<-releaseWorkflow
				return memory.RunStreamMemoryWorkflowResult{Error: false, Status: "applied"}, nil
			}
			lockRenewCalls := 0
			if kind == "claim" {
				base.renewFail = true
			} else {
				base.renewLockFn = func(context.Context, string, string, time.Duration) (bool, error) {
					lockRenewCalls++
					return lockRenewCalls == 1, nil
				}
			}
			deps := &lockedDeps{deps: base}
			svc := NewService(deps, deps, cfg, clock)
			done := make(chan error, 1)
			go func() {
				removed, err := svc.processJob(context.Background(), job, "owner")
				if err != nil {
					done <- err
					return
				}
				if !removed {
					done <- errors.New("processJob returned not removed")
					return
				}
				done <- nil
			}()
			waitSignal(t, workflowStarted, "queue workflow did not start")
			clock.WaitTimer(t)
			clock.Advance(time.Minute)
			waitUntil(t, "heartbeat renewal was not attempted", func() bool {
				deps.mu.Lock()
				defer deps.mu.Unlock()
				if kind == "claim" {
					return base.renewCalls > 0
				}
				return lockRenewCalls >= 2
			})
			close(releaseWorkflow)
			if err := waitResult(t, done, "processJob did not finish after renewal failure"); err != nil {
				t.Fatalf("processJob err = %v", err)
			}
			deps.mu.Lock()
			uncertain := append([]string(nil), base.uncertainLog...)
			uncertainCtxErrs := append([]error(nil), base.uncertainCtxErrs...)
			completes := len(base.completeLog)
			releases := append([]lockCall(nil), base.releaseLog...)
			deps.mu.Unlock()
			if len(uncertain) != 1 || uncertain[0] != "Stream memory Mongo claim renewal failed" {
				t.Fatalf("renewal failure uncertain = %+v", uncertain)
			}
			if len(uncertainCtxErrs) != 1 || uncertainCtxErrs[0] != nil {
				t.Fatalf("renewal failure uncertain ctx = %+v", uncertainCtxErrs)
			}
			if completes != 0 {
				t.Fatalf("renewal failure completed %d claims", completes)
			}
			if len(releases) != 1 || releases[0].key != "cron:stream-memory:running:ch-ñ" {
				t.Fatalf("renewal failure channel releases = %+v", releases)
			}
		})
	}
}
