package aiusagebackfill

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"dimacron/internal/backfill"
	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

type fakeClock struct {
	now        time.Time
	sleepCalls []time.Duration
	afterCh    map[time.Duration]chan time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleepCalls = append(c.sleepCalls, d)
	return ctx.Err()
}
func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	if c.afterCh != nil {
		if ch, ok := c.afterCh[d]; ok {
			return ch
		}
	}
	ch := make(chan time.Time)
	return ch
}

type fakeLifecycleStore struct {
	now             time.Time
	acquireConsumer bool
	acquireErr      error
	consumerTokens  []string
	consumerTTLs    []time.Duration
	renewResult     bool
	renewErr        error
	renewCalls      int
	reclaimCalls    int
	reclaimErr      error
	releaseCalls    []string
	releaseErr      error

	sweepAcquire      bool
	sweepAcquireErr   error
	sweepKeys         []string
	sweepOwners       []string
	sweepTTLs         []time.Duration
	releaseSweepCalls []string
	sweepUsers        []backfill.SweepUser
	enqueueCalls      []usage.BackfillEnqueueInput

	claimRaw           string
	completeCalls      []string
	failCalls          []string
	releaseDedupeCalls []string
	user               *backfill.JobUser
	syncResult         usage.AiUsageBackfillResult
	logs               []string
}

func (f *fakeLifecycleStore) Now() time.Time                                   { return f.now }
func (f *fakeLifecycleStore) Sleep(ctx context.Context, d time.Duration) error { return ctx.Err() }
func (f *fakeLifecycleStore) Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) error {
	f.logs = append(f.logs, message)
	return nil
}
func (f *fakeLifecycleStore) ClaimUsageJob(ctx context.Context) (string, error) {
	return f.claimRaw, nil
}
func (f *fakeLifecycleStore) CompleteUsageJob(ctx context.Context, raw string) error {
	f.completeCalls = append(f.completeCalls, raw)
	return nil
}
func (f *fakeLifecycleStore) FailUsageJob(ctx context.Context, raw string, invalid bool, maxAttempts int64) (int64, error) {
	f.failCalls = append(f.failCalls, raw)
	return 1, nil
}
func (f *fakeLifecycleStore) ReleaseDedupe(ctx context.Context, dedupeKey, owner string) error {
	f.releaseDedupeCalls = append(f.releaseDedupeCalls, dedupeKey)
	return nil
}
func (f *fakeLifecycleStore) FindJobUser(ctx context.Context, channelID string) (*backfill.JobUser, error) {
	return f.user, nil
}
func (f *fakeLifecycleStore) FindSweepUsers(ctx context.Context) ([]backfill.SweepUser, error) {
	return f.sweepUsers, nil
}
func (f *fakeLifecycleStore) EnqueueBackfill(ctx context.Context, input usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error) {
	f.enqueueCalls = append(f.enqueueCalls, input)
	return usage.BackfillEnqueueResult{Enqueued: true}, nil
}
func (f *fakeLifecycleStore) AcquireSweepLock(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	f.sweepKeys = append(f.sweepKeys, key)
	f.sweepOwners = append(f.sweepOwners, owner)
	f.sweepTTLs = append(f.sweepTTLs, ttl)
	return f.sweepAcquire, f.sweepAcquireErr
}
func (f *fakeLifecycleStore) ReleaseSweepLock(ctx context.Context, key, owner string) error {
	f.releaseSweepCalls = append(f.releaseSweepCalls, key)
	return nil
}
func (f *fakeLifecycleStore) SyncBackfill(ctx context.Context, job usage.AiUsageBackfillJob, now time.Time) (usage.AiUsageBackfillResult, error) {
	return f.syncResult, nil
}
func (f *fakeLifecycleStore) AcquireConsumer(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	f.consumerTokens = append(f.consumerTokens, token)
	f.consumerTTLs = append(f.consumerTTLs, ttl)
	return f.acquireConsumer, f.acquireErr
}
func (f *fakeLifecycleStore) RenewConsumer(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	f.renewCalls++
	return f.renewResult, f.renewErr
}
func (f *fakeLifecycleStore) ReleaseConsumer(ctx context.Context, token string) error {
	f.releaseCalls = append(f.releaseCalls, token)
	return f.releaseErr
}
func (f *fakeLifecycleStore) ReclaimProcessing(ctx context.Context) error {
	f.reclaimCalls++
	return f.reclaimErr
}

var _ lifecycleStore = (*fakeLifecycleStore)(nil)
var _ platform.Clock = (*fakeClock)(nil)

func testConfig() Config {
	return Config{
		Enabled:       true,
		RunOnStart:    true,
		RequestDelay:  time.Second,
		MaxAttempts:   3,
		QueueWait:     5 * time.Second,
		SweepLock:     86400 * time.Second,
		DedupeSeconds: 172800,
		Freshness:     24 * time.Hour,
		OverlapDays:   2,
	}
}

func TestSetupRuntimeOnceLockBusyReturnsNoopWithoutWork(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: now}
	env := &platform.Env{Args: []string{"--once"}, Clock: clock, Vars: platform.MapVars{}}
	st := &fakeLifecycleStore{now: now}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	state := &runState{}
	runtime, err := setupRuntime(ctx, env, testConfig(), cancel, state, func(context.Context, *platform.Env, Config) (lifecycleStore, error) {
		return st, nil
	})
	if err != nil {
		t.Fatalf("setupRuntime() error = %v", err)
	}
	if runtime == nil || runtime.Pass == nil {
		t.Fatal("setupRuntime returned nil runtime")
	}
	outcome, err := runtime.Pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed {
		t.Fatalf("noop Pass = %+v, %v", outcome, err)
	}
	if state.acquiredConsumer || st.reclaimCalls != 0 ||
		len(st.sweepKeys) != 0 || len(st.releaseCalls) != 0 {
		t.Fatalf("busy once lock should not do work: state=%+v store=%+v", state, st)
	}
	wantToken := fmt.Sprintf("%d-%d", os.Getpid(), now.UnixMilli())
	if len(st.consumerTokens) != 1 || st.consumerTokens[0] != wantToken || st.consumerTTLs[0] != backfill.ConsumerTTL {
		t.Fatalf("consumer acquire = tokens %v ttls %v, want %s", st.consumerTokens, st.consumerTTLs, wantToken)
	}
	if err := finishRun(context.Background(), state, nil); err != nil {
		t.Fatalf("finishRun() = %v", err)
	}
}

func TestSetupRuntimeOnceReclaimsSweepsDrainsAndFinishReleases(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: now}
	env := &platform.Env{Args: []string{"--once"}, Clock: clock, Vars: platform.MapVars{}}
	st := &fakeLifecycleStore{now: now, acquireConsumer: true, sweepAcquire: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	state := &runState{}
	runtime, err := setupRuntime(ctx, env, testConfig(), cancel, state, func(context.Context, *platform.Env, Config) (lifecycleStore, error) {
		return st, nil
	})
	if err != nil {
		t.Fatalf("setupRuntime() error = %v", err)
	}
	wantToken := fmt.Sprintf("%d-%d", os.Getpid(), now.UnixMilli())
	if !state.acquiredConsumer || st.reclaimCalls != 1 || len(st.sweepKeys) != 1 ||
		st.sweepKeys[0] != backfill.SweepKey || st.sweepOwners[0] != wantToken ||
		st.sweepTTLs[0] != 86400*time.Second || len(st.releaseSweepCalls) != 1 {
		t.Fatalf("setup work state=%+v store=%+v", state, st)
	}
	outcome, err := runtime.Pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed {
		t.Fatalf("empty drain Pass = %+v, %v", outcome, err)
	}
	if len(st.releaseCalls) != 0 {
		t.Fatalf("release called before finishRun: %v", st.releaseCalls)
	}
	if err := finishRun(context.Background(), state, nil); err != nil {
		t.Fatalf("finishRun() = %v", err)
	}
	if len(st.releaseCalls) != 1 || st.releaseCalls[0] != st.consumerTokens[0] {
		t.Fatalf("release calls = %v token=%s", st.releaseCalls, st.consumerTokens[0])
	}

	// A failed once run that was not cancelled must not release the lease.
	st2 := &fakeLifecycleStore{now: now, acquireConsumer: true, sweepAcquire: true}
	state2 := &runState{store: st2, acquiredConsumer: true, consumerToken: "tok"}
	if err := finishRun(context.Background(), state2, context.DeadlineExceeded); err == nil || len(st2.releaseCalls) != 0 {
		t.Fatalf("failed finishRun() = %v release=%v", err, st2.releaseCalls)
	}
	// Cancellation releases even when platform.Run reports interrupted once.
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if err := finishRun(canceled, state2, context.Canceled); err == nil || len(st2.releaseCalls) != 1 {
		t.Fatalf("canceled finishRun() = %v release=%v", err, st2.releaseCalls)
	}
}

func TestSetupRuntimeNormalRunOnStartFalseSchedulesAndDelays(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: now, afterCh: map[time.Duration]chan time.Time{
		backfill.ConsumerHeartbeat: make(chan time.Time),
		12 * time.Hour:             make(chan time.Time),
	}}
	env := &platform.Env{Args: nil, Clock: clock, Vars: platform.MapVars{}}
	cfg := testConfig()
	cfg.RunOnStart = false
	st := &fakeLifecycleStore{now: now, acquireConsumer: true}
	ctx, cancel := context.WithCancel(context.Background())
	state := &runState{}
	runtime, err := setupRuntime(ctx, env, cfg, cancel, state, func(context.Context, *platform.Env, Config) (lifecycleStore, error) {
		return st, nil
	})
	if err != nil {
		t.Fatalf("setupRuntime() error = %v", err)
	}
	if st.reclaimCalls != 1 || len(st.sweepKeys) != 0 {
		t.Fatalf("normal setup reclaim=%d sweeps=%v", st.reclaimCalls, st.sweepKeys)
	}
	outcome, err := runtime.Pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed {
		t.Fatalf("idle Pass = %+v, %v", outcome, err)
	}
	if delay := runtime.Delay(outcome, nil); delay != cfg.QueueWait {
		t.Fatalf("idle Delay = %s, want %s", delay, cfg.QueueWait)
	}
	worked := platform.Outcome{Events: 1}
	if delay := runtime.Delay(worked, nil); delay != 0 {
		t.Fatalf("worked Delay = %s, want 0", delay)
	}
	cancel()
	if err := finishRun(ctx, state, nil); err != nil {
		t.Fatalf("finishRun() = %v", err)
	}
	if len(st.releaseCalls) != 1 {
		t.Fatalf("release calls = %v", st.releaseCalls)
	}
}

func TestHeartbeatFailureCancelsRunAndFinishReportsLeaseLost(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	heartbeat := make(chan time.Time)
	clock := &fakeClock{now: now, afterCh: map[time.Duration]chan time.Time{
		backfill.ConsumerHeartbeat: heartbeat,
		12 * time.Hour:             make(chan time.Time),
	}}
	env := &platform.Env{Args: nil, Clock: clock, Vars: platform.MapVars{}}
	st := &fakeLifecycleStore{now: now, acquireConsumer: true, sweepAcquire: true, renewResult: false}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runCtx, cancelRun := context.WithCancel(context.Background())
	state := &runState{}
	if _, err := setupRuntime(runCtx, env, testConfig(), cancelRun, state, func(context.Context, *platform.Env, Config) (lifecycleStore, error) {
		return st, nil
	}); err != nil {
		t.Fatalf("setupRuntime() error = %v", err)
	}

	heartbeat <- now
	select {
	case <-runCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("heartbeat failure did not cancel run context")
	}
	if !state.heartbeatFailed.Load() {
		t.Fatal("heartbeat failure did not mark state")
	}
	err := finishRun(ctx, state, nil)
	if err != errConsumerLeaseLost {
		t.Fatalf("finishRun() = %v, want %v", err, errConsumerLeaseLost)
	}
	if len(st.releaseCalls) != 0 {
		t.Fatalf("lease-lost worker must not release consumer: %v", st.releaseCalls)
	}
}
