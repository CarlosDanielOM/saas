package streammemory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

type serviceClock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *serviceClock) Now() time.Time { return c.now }
func (c *serviceClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}
func (c *serviceClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

type lockCall struct {
	key, token string
}

type retryCall struct {
	claim queue.Claim
	job   queue.Job
	due   time.Time
}

type enqueueCall struct {
	channelID, cadence, periodToken, requestedBy, reason string
}

type logCall struct {
	level, worker, message string
	fields                 map[string]any
}

type evalCall struct {
	script string
	keys   []string
	args   []string
}

type fakeDeps struct {
	clock *serviceClock

	acquireFn   func(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	renewLockFn func(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	locks       map[string]string
	lockCalls   []lockCall
	releaseLog  []lockCall

	queue       []string
	deadLetters []string
	lremCalls   int
	evalCalls   []evalCall
	evalCtxErrs []error
	rpopCalls   int
	rpopFn      func(ctx context.Context) (string, error)

	claimResult      queue.ClaimResult
	claimErr         error
	claimFn          func(job queue.Job) (queue.ClaimResult, error)
	claimCalls       []queue.Job
	completeOK       bool
	completeLog      []queue.Claim
	retryCalls       []retryCall
	deadCalls        []string
	deadClaims       []queue.Claim
	uncertainLog     []string
	uncertainCtxErrs []error
	uncertainOK      bool
	renewCalls       int
	renewFail        bool
	assertCalls      int
	assertOK         bool
	recoverCalls     int
	recoverResult    queue.RecoverResult

	streamers   []string
	enqueueLog  []enqueueCall
	enqueueFail error
	metrics     []memory.StreamMemoryJobMetricInput
	logs        []logCall

	workflowResult memory.RunStreamMemoryWorkflowResult
	workflowErr    error
	workflowFn     func(input memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error)
	workflowCalls  []memory.RunStreamMemoryWorkflowInput
}

func newFakeDeps(now time.Time) *fakeDeps {
	return &fakeDeps{
		clock:       &serviceClock{now: now},
		locks:       map[string]string{},
		completeOK:  true,
		uncertainOK: true,
		assertOK:    true,
	}
}

func (f *fakeDeps) Claim(_ context.Context, job queue.Job, _ string, _ string) (queue.ClaimResult, error) {
	f.claimCalls = append(f.claimCalls, job)
	if f.claimFn != nil {
		return f.claimFn(job)
	}
	if f.claimErr != nil {
		return queue.ClaimResult{}, f.claimErr
	}
	return f.claimResult, nil
}

func (f *fakeDeps) Complete(_ context.Context, claim queue.Claim) (bool, error) {
	f.completeLog = append(f.completeLog, claim)
	return f.completeOK, nil
}

func (f *fakeDeps) Retry(_ context.Context, claim queue.Claim, job queue.Job, due time.Time) (bool, error) {
	f.retryCalls = append(f.retryCalls, retryCall{claim: claim, job: job, due: due})
	return true, nil
}

func (f *fakeDeps) Dead(_ context.Context, claim queue.Claim, reason string) (bool, error) {
	f.deadClaims = append(f.deadClaims, claim)
	f.deadCalls = append(f.deadCalls, reason)
	return true, nil
}

func (f *fakeDeps) Uncertain(ctx context.Context, _ queue.Claim, reason string) (bool, error) {
	f.uncertainLog = append(f.uncertainLog, reason)
	f.uncertainCtxErrs = append(f.uncertainCtxErrs, ctx.Err())
	return f.uncertainOK, nil
}

func (f *fakeDeps) Renew(context.Context, queue.Claim) (bool, error) {
	f.renewCalls++
	return !f.renewFail, nil
}

func (f *fakeDeps) AssertActive(context.Context, queue.Claim) (bool, error) {
	f.assertCalls++
	return f.assertOK, nil
}

func (f *fakeDeps) Recover(context.Context, string, queue.RecoverOptions) (queue.RecoverResult, error) {
	f.recoverCalls++
	return f.recoverResult, nil
}

func (f *fakeDeps) AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	if f.acquireFn != nil {
		return f.acquireFn(ctx, key, token, ttl)
	}
	f.lockCalls = append(f.lockCalls, lockCall{key: key, token: token})
	if existing, exists := f.locks[key]; exists && existing != token {
		return false, nil
	}
	f.locks[key] = token
	return true, nil
}

func (f *fakeDeps) RenewLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	if f.renewLockFn != nil {
		return f.renewLockFn(ctx, key, token, ttl)
	}
	return f.locks[key] == token && f.locks[key] != "", nil
}

func (f *fakeDeps) ReleaseLock(_ context.Context, key, token string) error {
	f.releaseLog = append(f.releaseLog, lockCall{key: key, token: token})
	if f.locks[key] == token {
		delete(f.locks, key)
	}
	return nil
}

func (f *fakeDeps) BLMove(_ context.Context, _ string, _ string, _ time.Duration) (string, error) {
	if len(f.queue) == 0 {
		return "", nil
	}
	raw := f.queue[0]
	f.queue = f.queue[1:]
	return raw, nil
}

func (f *fakeDeps) RPopLPush(ctx context.Context, _ string, _ string) (string, error) {
	f.rpopCalls++
	if f.rpopFn != nil {
		return f.rpopFn(ctx)
	}
	return "", nil
}

func (f *fakeDeps) LPush(_ context.Context, key, value string) error {
	if strings.Contains(key, "dead") {
		f.deadLetters = append(f.deadLetters, value)
	}
	return nil
}

func (f *fakeDeps) RPush(_ context.Context, key, value string) error {
	if strings.Contains(key, "dead") {
		f.deadLetters = append(f.deadLetters, value)
	}
	return nil
}

func (f *fakeDeps) LRem(context.Context, string, int64, string) (int64, error) {
	f.lremCalls++
	return 1, nil
}

func (f *fakeDeps) EvalInt(ctx context.Context, script string, keys []string, args []string) (int64, error) {
	f.evalCalls = append(f.evalCalls, evalCall{script: script, keys: keys, args: args})
	f.evalCtxErrs = append(f.evalCtxErrs, ctx.Err())
	return 1, nil
}

func (f *fakeDeps) GetStreamerIDs(context.Context) ([]string, error) {
	return f.streamers, nil
}

func (f *fakeDeps) EnqueueMaintenanceJob(_ context.Context, channelID, cadence, periodToken, requestedBy, reason string) (memory.EnqueueJobResult, error) {
	f.enqueueLog = append(f.enqueueLog, enqueueCall{channelID: channelID, cadence: cadence, periodToken: periodToken, requestedBy: requestedBy, reason: reason})
	if f.enqueueFail != nil {
		return memory.EnqueueJobResult{}, f.enqueueFail
	}
	return memory.EnqueueJobResult{Enqueued: true}, nil
}

func (f *fakeDeps) RecordJobMetric(_ context.Context, input memory.StreamMemoryJobMetricInput) {
	f.metrics = append(f.metrics, input)
}

func (f *fakeDeps) Log(_ context.Context, level, worker, message string, fields map[string]any, _ platform.LogOptions) {
	f.logs = append(f.logs, logCall{level: level, worker: worker, message: message, fields: fields})
}

func (f *fakeDeps) RunStreamMemoryWorkflow(_ context.Context, input memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error) {
	f.workflowCalls = append(f.workflowCalls, input)
	if f.workflowFn != nil {
		return f.workflowFn(input)
	}
	return f.workflowResult, f.workflowErr
}

func testServiceConfig(t *testing.T) Config {
	t.Helper()
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{}})
	if err != nil {
		t.Fatalf("loadConfig err = %v", err)
	}
	return cfg
}

func TestSchedulerTickWeeklyMonthlyOncePerPeriod(t *testing.T) {
	start := time.Date(2024, 1, 1, 0, 15, 0, 0, time.UTC) // Monday
	deps := newFakeDeps(start)
	deps.streamers = []string{"a", "b-ñ"}
	svc := NewService(deps, deps, testServiceConfig(t), deps.clock)
	count, err := svc.SchedulerTick(context.Background())
	if err != nil || count != 2 {
		t.Fatalf("weekly tick = %d %v", count, err)
	}
	if len(deps.enqueueLog) != 2 || deps.enqueueLog[0].cadence != "weekly" || deps.enqueueLog[0].periodToken != "2024-W01" ||
		deps.enqueueLog[0].requestedBy != "stream_memory_worker_scheduler" || deps.enqueueLog[0].reason != "weekly_scheduled" || deps.enqueueLog[1].channelID != "b-ñ" {
		t.Fatalf("weekly enqueue = %+v", deps.enqueueLog)
	}
	count, err = svc.SchedulerTick(context.Background())
	if err != nil || count != 0 || len(deps.enqueueLog) != 2 {
		t.Fatalf("same-period weekly tick duplicated: %d %+v", count, deps.enqueueLog)
	}
	deps.clock.now = time.Date(2024, 1, 1, 0, 30, 0, 0, time.UTC)
	count, err = svc.SchedulerTick(context.Background())
	if err != nil || count != 2 || len(deps.enqueueLog) != 4 || deps.enqueueLog[2].cadence != "monthly" || deps.enqueueLog[2].periodToken != "2024-01" || deps.enqueueLog[2].reason != "monthly_scheduled" {
		t.Fatalf("monthly tick = %d err=%v %+v", count, err, deps.enqueueLog)
	}
	deps.clock.now = time.Date(2024, 2, 5, 0, 15, 0, 0, time.UTC) // Monday week 6
	count, err = svc.SchedulerTick(context.Background())
	if err != nil || count != 2 || len(deps.enqueueLog) != 6 || deps.enqueueLog[4].periodToken != "2024-W06" {
		t.Fatalf("next week tick = %d err=%v %+v", count, err, deps.enqueueLog)
	}
}

func TestAcquireWorkerLockRetriesAndReleases(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	attempts := 0
	deps.acquireFn = func(_ context.Context, key, token string, _ time.Duration) (bool, error) {
		attempts++
		if attempts == 1 {
			deps.lockCalls = append(deps.lockCalls, lockCall{key: key, token: token})
			return false, nil
		}
		return true, nil
	}
	svc := NewService(deps, deps, testServiceConfig(t), deps.clock)
	if err := svc.AcquireWorkerLock(context.Background()); err != nil {
		t.Fatalf("AcquireWorkerLock err = %v", err)
	}
	if attempts != 2 || len(deps.clock.sleeps) != 1 || deps.clock.sleeps[0] != 10*time.Second {
		t.Fatalf("attempts=%d sleeps=%v", attempts, deps.clock.sleeps)
	}
	if !svc.lockHeld || !strings.Contains(svc.LockOwner(), "-") {
		t.Fatalf("lock state owner=%q held=%v", svc.LockOwner(), svc.lockHeld)
	}
	deps.locks["worker:stream-memory:lock"] = svc.LockOwner()
	if err := svc.ReleaseWorkerLock(context.Background()); err != nil {
		t.Fatalf("release err = %v", err)
	}
	if svc.lockHeld || len(deps.releaseLog) != 1 || deps.locks["worker:stream-memory:lock"] != "" {
		t.Fatalf("release state held=%v release=%+v locks=%+v", svc.lockHeld, deps.releaseLog, deps.locks)
	}
}

func claimedDeps(now time.Time, job queue.Job) *fakeDeps {
	deps := newFakeDeps(now)
	deps.claimResult = queue.ClaimResult{
		Status: queue.ClaimStatusClaimed,
		Job:    job,
		Claim:  &queue.Claim{IntentID: "intent-1", QueueKey: memory.StreamMemoryQueueKey, Owner: "owner", Token: "tok"},
	}
	return deps
}

func TestProcessJobSuccessChannelLockAndMetric(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	job := queue.Job{
		ID: "job-1", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z",
		ChannelID: " ch-ñ ", Data: map[string]any{"sessionID": " ses-1 ", "streamID": " stream-🎬 "},
	}
	deps := claimedDeps(now, job)
	deps.workflowResult = memory.RunStreamMemoryWorkflowResult{Error: false, Status: "applied"}
	deps.workflowFn = func(input memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error) {
		if input.ChannelID != "ch-ñ" || input.SessionID != "ses-1" || input.StreamID != "stream-🎬" || input.Source != "stream_offline" {
			t.Fatalf("workflow input = %+v", input)
		}
		if input.AssertActive == nil {
			t.Fatal("assertActive missing")
		}
		if err := input.AssertActive(); err != nil {
			t.Fatalf("assertActive err = %v", err)
		}
		return deps.workflowResult, nil
	}
	svc := NewService(deps, deps, testServiceConfig(t), deps.clock)
	removed, err := svc.processJob(context.Background(), job, "owner-1")
	if err != nil || !removed {
		t.Fatalf("processJob = %v %v", removed, err)
	}
	if len(deps.completeLog) != 1 || len(deps.retryCalls) != 0 || len(deps.deadCalls) != 0 || len(deps.uncertainLog) != 0 {
		t.Fatalf("transitions complete=%v retry=%v dead=%v uncertain=%v", deps.completeLog, deps.retryCalls, deps.deadCalls, deps.uncertainLog)
	}
	if len(deps.lockCalls) != 1 || deps.lockCalls[0].key != "cron:stream-memory:running:ch-ñ" || deps.lockCalls[0].token != "owner-1:tok" {
		t.Fatalf("channel lock calls = %+v", deps.lockCalls)
	}
	if len(deps.releaseLog) != 1 || deps.releaseLog[0].key != "cron:stream-memory:running:ch-ñ" || deps.releaseLog[0].token != "owner-1:tok" {
		t.Fatalf("channel release = %+v", deps.releaseLog)
	}
	if len(deps.metrics) != 1 || deps.metrics[0].ChannelID != "ch-ñ" || deps.metrics[0].JobType != memory.StreamMemorySummaryJob ||
		deps.metrics[0].Source != "stream_offline" || deps.metrics[0].Status != "applied" || deps.metrics[0].Failed {
		t.Fatalf("metrics = %+v", deps.metrics)
	}
	if deps.assertCalls == 0 {
		t.Fatal("claim assertActive was not called")
	}
}

func TestProcessJobMissingFutureBusyAndTransitions(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cfg := testServiceConfig(t)

	missingJob := queue.Job{ID: "j0", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z"}
	deps := claimedDeps(now, missingJob)
	svc := NewService(deps, deps, cfg, deps.clock)
	if removed, err := svc.processJob(context.Background(), missingJob, "owner"); err != nil || !removed {
		t.Fatalf("missing channel = %v %v", removed, err)
	}
	if len(deps.deadCalls) != 1 || deps.deadCalls[0] != "Missing channel ID" || len(deps.lockCalls) != 0 || len(deps.metrics) != 0 {
		t.Fatalf("missing channel transitions dead=%v locks=%v metrics=%v", deps.deadCalls, deps.lockCalls, deps.metrics)
	}

	futureJob := queue.Job{
		ID: "j1", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch",
		Data: map[string]any{"notBeforeUnix": float64(now.Unix() + 100)},
	}
	deps = claimedDeps(now, futureJob)
	svc = NewService(deps, deps, cfg, deps.clock)
	if removed, err := svc.processJob(context.Background(), futureJob, "owner"); err != nil || !removed {
		t.Fatalf("future = %v %v", removed, err)
	}
	wantDue := time.UnixMilli((now.Unix() + 100) * 1000).UTC()
	if len(deps.retryCalls) != 1 || !deps.retryCalls[0].due.Equal(wantDue) || len(deps.lockCalls) != 0 {
		t.Fatalf("future retry = %+v", deps.retryCalls)
	}

	busyJob := queue.Job{ID: "j2", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch"}
	deps = claimedDeps(now, busyJob)
	deps.locks["cron:stream-memory:running:ch"] = "someone-else"
	svc = NewService(deps, deps, cfg, deps.clock)
	if removed, err := svc.processJob(context.Background(), busyJob, "owner"); err != nil || !removed {
		t.Fatalf("busy = %v %v", removed, err)
	}
	if len(deps.retryCalls) != 1 || !deps.retryCalls[0].due.Equal(now.Add(2500*time.Millisecond)) || len(deps.completeLog) != 0 || len(deps.metrics) != 0 {
		t.Fatalf("busy retry = %+v complete=%v", deps.retryCalls, deps.completeLog)
	}
	if len(deps.releaseLog) != 0 {
		t.Fatalf("busy must not release another owner's lock: %+v", deps.releaseLog)
	}

	failJob := queue.Job{ID: "j3", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch", Data: map[string]any{"attempt": 1}}
	deps = claimedDeps(now, failJob)
	deps.workflowResult = memory.RunStreamMemoryWorkflowResult{Error: true, Status: "failed", Message: "boom"}
	svc = NewService(deps, deps, cfg, deps.clock)
	if removed, err := svc.processJob(context.Background(), failJob, "owner"); err != nil || !removed {
		t.Fatalf("failure retry = %v %v", removed, err)
	}
	if len(deps.retryCalls) != 1 || deps.retryCalls[0].job.Data["attempt"] != int64(2) {
		t.Fatalf("attempt retry = %+v", deps.retryCalls)
	}
	if len(deps.metrics) != 1 || !deps.metrics[0].Failed || deps.metrics[0].Status != "failed" {
		t.Fatalf("failure metric = %+v", deps.metrics)
	}

	deadJob := failJob
	deadJob.ID = "j4"
	deadJob.Data = map[string]any{"attempt": 3}
	deps = claimedDeps(now, deadJob)
	deps.workflowResult = memory.RunStreamMemoryWorkflowResult{Error: true, Status: "failed", Message: "boom"}
	svc = NewService(deps, deps, cfg, deps.clock)
	if removed, err := svc.processJob(context.Background(), deadJob, "owner"); err != nil || !removed {
		t.Fatalf("dead = %v %v", removed, err)
	}
	if len(deps.deadCalls) != 1 || deps.deadCalls[0] != "boom" || len(deps.deadLetters) != 1 || !strings.Contains(deps.deadLetters[0], `"id":"j4"`) {
		t.Fatalf("dead letters = %+v deadCalls=%v", deps.deadLetters, deps.deadCalls)
	}

	uncertainJob := failJob
	uncertainJob.ID = "j5"
	uncertainJob.Data = map[string]any{}
	deps = claimedDeps(now, uncertainJob)
	deps.workflowResult = memory.RunStreamMemoryWorkflowResult{Error: true, Status: "failed", Uncertain: true, Message: "result uncertain"}
	svc = NewService(deps, deps, cfg, deps.clock)
	if removed, err := svc.processJob(context.Background(), uncertainJob, "owner"); err != nil || !removed {
		t.Fatalf("uncertain = %v %v", removed, err)
	}
	if len(deps.uncertainLog) != 1 || deps.uncertainLog[0] != "result uncertain" || len(deps.retryCalls) != 0 || len(deps.deadCalls) != 0 {
		t.Fatalf("uncertain transitions = %v retry=%v dead=%v", deps.uncertainLog, deps.retryCalls, deps.deadCalls)
	}
	if len(deps.metrics) != 1 || !deps.metrics[0].Failed {
		t.Fatalf("uncertain metric = %+v", deps.metrics)
	}
}

func TestProcessJobErrorsAndClaimTransitionFailure(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	job := queue.Job{ID: "j-error", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch"}
	deps := claimedDeps(now, job)
	deps.workflowErr = errors.New("provider lost")
	deps.workflowResult = memory.RunStreamMemoryWorkflowResult{}
	svc := NewService(deps, deps, cfg, deps.clock)
	removed, err := svc.processJob(context.Background(), job, "owner")
	if err != nil || !removed {
		t.Fatalf("workflow error result = %v %v", removed, err)
	}
	if len(deps.uncertainLog) != 1 || deps.uncertainLog[0] != "provider lost" {
		t.Fatalf("uncertain on workflow error = %v", deps.uncertainLog)
	}
	if len(deps.releaseLog) != 1 {
		t.Fatalf("channel lock not released: %+v", deps.releaseLog)
	}
	foundOutcomeLog := false
	for _, entry := range deps.logs {
		if entry.message == "Job outcome uncertain" {
			foundOutcomeLog = true
		}
	}
	if !foundOutcomeLog {
		t.Fatalf("missing uncertain log: %+v", deps.logs)
	}

	// transition failure after effects returns false and does not attempt a second transition
	deps2 := claimedDeps(now, job)
	deps2.completeOK = false
	deps2.workflowResult = memory.RunStreamMemoryWorkflowResult{Error: false, Status: "applied"}
	svc2 := NewService(deps2, deps2, cfg, deps2.clock)
	removed, err = svc2.processJob(context.Background(), job, "owner")
	if err != nil || removed {
		t.Fatalf("transition failure = %v %v", removed, err)
	}
	if len(deps2.completeLog) != 1 || len(deps2.uncertainLog) != 0 || len(deps2.releaseLog) != 1 {
		t.Fatalf("transition failure complete=%v uncertain=%v release=%+v", deps2.completeLog, deps2.uncertainLog, deps2.releaseLog)
	}
}

func TestConsumeOneInvalidUnsupportedRestoreAndSuccess(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	nowService := func(deps *fakeDeps) *Service {
		svc := NewService(deps, deps, cfg, deps.clock)
		svc.nextRecoveryAt = now.Add(time.Minute)
		svc.lockOwner = "owner"
		return svc
	}

	deps := newFakeDeps(now)
	deps.queue = []string{"not-json"}
	svc := nowService(deps)
	outcome, err := svc.consumeOne(context.Background())
	if err != nil || outcome.Events != 0 || deps.lremCalls != 1 || len(deps.logs) == 0 || deps.logs[0].message != "Discarding invalid stream memory payload" {
		t.Fatalf("invalid payload outcome=%+v err=%v lrem=%d logs=%+v", outcome, err, deps.lremCalls, deps.logs)
	}

	unsupported, _ := queue.Serialize(queue.Job{ID: "j-other", Job: "other-job", RequestedAt: "2026-12-17T12:00:00.000Z"})
	deps = newFakeDeps(now)
	deps.queue = []string{unsupported}
	svc = nowService(deps)
	outcome, err = svc.consumeOne(context.Background())
	if err != nil || outcome.Events != 0 || len(deps.deadLetters) != 1 || deps.deadLetters[0] != unsupported || deps.lremCalls != 1 {
		t.Fatalf("unsupported outcome=%+v err=%v dead=%v lrem=%d", outcome, err, deps.deadLetters, deps.lremCalls)
	}

	validRaw, _ := queue.Serialize(queue.Job{ID: "j-claim", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch"})
	deps = newFakeDeps(now)
	deps.queue = []string{validRaw}
	deps.claimErr = errors.New("mongo claim failed")
	svc = nowService(deps)
	_, err = svc.consumeOne(context.Background())
	if err == nil || !strings.Contains(err.Error(), "mongo claim failed") {
		t.Fatalf("claim error = %v", err)
	}
	if len(deps.evalCalls) != 1 || deps.evalCalls[0].script != restoreLegacyPayloadScript ||
		len(deps.evalCalls[0].keys) != 3 || deps.evalCalls[0].keys[0] != cfg.LockKey ||
		deps.evalCalls[0].keys[1] != memoryProcessingKey || deps.evalCalls[0].keys[2] != memory.StreamMemoryQueueKey ||
		len(deps.evalCalls[0].args) != 2 || deps.evalCalls[0].args[0] != "owner" || deps.evalCalls[0].args[1] != validRaw {
		t.Fatalf("restore eval = %+v", deps.evalCalls)
	}

	deps = claimedDeps(now, queue.Job{ID: "j-ok", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch"})
	deps.queue = []string{validRaw}
	deps.claimFn = func(job queue.Job) (queue.ClaimResult, error) {
		return queue.ClaimResult{Status: queue.ClaimStatusClaimed, Job: job, Claim: &queue.Claim{IntentID: "i", QueueKey: memory.StreamMemoryQueueKey, Owner: "owner", Token: "tok"}}, nil
	}
	deps.workflowResult = memory.RunStreamMemoryWorkflowResult{Error: false, Status: "skipped"}
	svc = nowService(deps)
	outcome, err = svc.consumeOne(context.Background())
	if err != nil || outcome.Events != 1 || deps.lremCalls != 1 || len(deps.completeLog) != 1 {
		t.Fatalf("success outcome=%+v err=%v lrem=%d complete=%v", outcome, err, deps.lremCalls, deps.completeLog)
	}
}

func TestPassLockLossAndQueueErrorSleep(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cfg := testServiceConfig(t)
	deps := newFakeDeps(now)
	deps.renewLockFn = func(context.Context, string, string, time.Duration) (bool, error) {
		return false, nil
	}
	svc := NewService(deps, deps, cfg, deps.clock)
	svc.lockOwner = "owner"
	_, err := svc.Pass(context.Background())
	if !errors.Is(err, ErrWorkerLockLost) {
		t.Fatalf("Pass lock loss err = %v", err)
	}
	if len(deps.logs) == 0 || deps.logs[0].message != "Worker lock is no longer valid. Exiting queue consumer." {
		t.Fatalf("lock loss logs = %+v", deps.logs)
	}

	deps = newFakeDeps(now)
	deps.locks[cfg.LockKey] = "owner"
	deps.queue = []string{"not-json"}
	svc = NewService(deps, deps, cfg, deps.clock)
	svc.lockOwner = "owner"
	svc.nextRecoveryAt = now.Add(time.Minute)
	svc.initialized = true
	svc.nextSchedulerAt = now.Add(time.Minute)
	// Force a queue error by making Eval irrelevant: use a fake deps whose LRem errors? Use claim path error after BLMOVE to verify sleep 1s.
	validRaw, _ := queue.Serialize(queue.Job{ID: "j", Job: memory.StreamMemorySummaryJob, RequestedAt: "2026-12-17T12:00:00.000Z", ChannelID: "ch"})
	deps.queue = []string{validRaw}
	deps.claimErr = errors.New("mongo down")
	outcome, err := svc.Pass(context.Background())
	if err != nil || outcome.Events != 0 {
		t.Fatalf("Pass queue error outcome=%+v err=%v", outcome, err)
	}
	if len(deps.clock.sleeps) != 1 || deps.clock.sleeps[0] != time.Second {
		t.Fatalf("queue error sleeps = %v", deps.clock.sleeps)
	}
	if len(deps.logs) == 0 || deps.logs[len(deps.logs)-1].message != "Queue consumer loop error" {
		t.Fatalf("queue error logs = %+v", deps.logs)
	}
}
