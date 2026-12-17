package eventsubreconciliation

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/eventsub"
	"dimacron/internal/platform"
)

type serviceClock struct {
	mu     sync.Mutex
	now    time.Time
	after  chan time.Time
	sleeps []time.Duration
}

func newServiceClock(now time.Time) *serviceClock {
	return &serviceClock{now: now, after: make(chan time.Time)}
}

func (c *serviceClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *serviceClock) SetNow(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func (c *serviceClock) After(time.Duration) <-chan time.Time {
	return c.after
}

func (c *serviceClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	return nil
}

type lockCall struct {
	key   string
	token string
	ttl   time.Duration
}

type testLocker struct {
	mu            sync.Mutex
	acquireResult bool
	acquireErr    error
	renewResult   bool
	renewErr      error
	releaseErr    error
	ownerOverride string
	useOverride   bool
	token         string

	acquireCalls   []lockCall
	renewCalls     []lockCall
	releaseCalls   []lockCall
	releaseCtxErrs []error
	ownerCalls     int
	renewCh        chan struct{}
	renewOnce      sync.Once
}

func newTestLocker(acquire bool) *testLocker {
	return &testLocker{acquireResult: acquire, renewResult: true}
}

func (l *testLocker) AcquireLock(_ context.Context, key, token string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.acquireCalls = append(l.acquireCalls, lockCall{key: key, token: token, ttl: ttl})
	if l.acquireResult {
		l.token = token
	}
	return l.acquireResult, l.acquireErr
}

func (l *testLocker) RenewLock(_ context.Context, key, token string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.renewCalls = append(l.renewCalls, lockCall{key: key, token: token, ttl: ttl})
	if l.renewCh != nil {
		l.renewOnce.Do(func() { close(l.renewCh) })
	}
	return l.renewResult, l.renewErr
}

func (l *testLocker) ReleaseLock(ctx context.Context, key, token string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.releaseCalls = append(l.releaseCalls, lockCall{key: key, token: token})
	var err error
	if ctx != nil {
		err = ctx.Err()
	}
	l.releaseCtxErrs = append(l.releaseCtxErrs, err)
	return l.releaseErr
}

func (l *testLocker) LockOwner(_ context.Context, key string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ownerCalls++
	if l.useOverride {
		return l.ownerOverride, nil
	}
	return l.token, nil
}

type testReconciler struct {
	mu          sync.Mutex
	calls       int
	lastOptions eventsub.ReconcileOptions
	fn          func(ctx context.Context, options eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error)
	result      eventsub.ReconciliationResult
}

func (r *testReconciler) Reconcile(ctx context.Context, options eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error) {
	r.mu.Lock()
	r.calls++
	r.lastOptions = options
	fn := r.fn
	result := r.result
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, options)
	}
	return result, nil
}

type recordedLog struct {
	level       string
	worker      string
	message     string
	fields      map[string]any
	destination string
}

type testLogger struct {
	entries []recordedLog
}

func (l *testLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.entries = append(l.entries, recordedLog{
		level: level, worker: worker, message: message, fields: copied, destination: opt.Destination,
	})
	return nil
}

func baseTestConfig() Config {
	return Config{
		Enabled:        true,
		Interval:       6 * time.Hour,
		RequestDelay:   250 * time.Millisecond,
		LockKey:        defaultLockKey,
		LockTTL:        3 * time.Hour,
		MissingGrace:   12 * time.Hour,
		UnhealthyRatio: 0.25,
		UnhealthyMin:   5,
		RunOnStart:     true,
	}
}

func TestServiceLockBusyIsSilentNoOp(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := newServiceClock(now)
	locker := newTestLocker(false)
	reconciler := &testReconciler{}
	logger := &testLogger{}
	service := NewService(baseTestConfig(), locker, reconciler, logger, clock)
	outcome, err := service.Pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed {
		t.Fatalf("Pass = %+v err=%v", outcome, err)
	}
	if len(locker.acquireCalls) != 1 || locker.acquireCalls[0].key != defaultLockKey {
		t.Fatalf("acquire calls = %#v", locker.acquireCalls)
	}
	if reconciler.calls != 0 || len(locker.releaseCalls) != 0 || len(logger.entries) != 0 {
		t.Fatalf("busy lock side effects: reconcile=%d release=%d logs=%d", reconciler.calls, len(locker.releaseCalls), len(logger.entries))
	}
	if delay := service.Delay(outcome, err); delay != 6*time.Hour {
		t.Fatalf("delay = %v, want 6h", delay)
	}
}

func TestServiceSuccessLogsCountsAndReleasesLock(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := newServiceClock(now)
	locker := newTestLocker(true)
	reconciler := &testReconciler{result: eventsub.ReconciliationResult{
		ActiveChannels: 2, RemoteSubscriptions: 10, StaleLocalRemoved: 1,
		RemoteSubscriptionsRemoved: 1, LocalSubscriptionsSynced: 8,
		SubscriptionsCreated: 1, Errors: []string{},
	}}
	logger := &testLogger{}
	cfg := baseTestConfig()
	service := NewService(cfg, locker, reconciler, logger, clock)
	outcome, err := service.Pass(context.Background())
	if err != nil || outcome.Events != 1 || outcome.Failed {
		t.Fatalf("Pass = %+v err=%v", outcome, err)
	}
	if len(locker.acquireCalls) != 1 {
		t.Fatalf("acquire calls = %d", len(locker.acquireCalls))
	}
	acquired := locker.acquireCalls[0]
	if acquired.key != cfg.LockKey || acquired.ttl != cfg.LockTTL {
		t.Fatalf("acquire = %#v", acquired)
	}
	if len(acquired.token) == 0 || !strings.Contains(acquired.token, "-") {
		t.Fatalf("owner token = %q", acquired.token)
	}
	if len(locker.releaseCalls) != 1 || locker.releaseCalls[0].token != acquired.token || locker.releaseCalls[0].key != cfg.LockKey {
		t.Fatalf("release calls = %#v", locker.releaseCalls)
	}
	if len(locker.releaseCtxErrs) != 1 || locker.releaseCtxErrs[0] != nil {
		t.Fatalf("release context canceled: %#v", locker.releaseCtxErrs)
	}
	options := reconciler.lastOptions
	if options.RequestDelay != 250*time.Millisecond || options.MissingGrace != 12*time.Hour ||
		options.CircuitBreakerRatio == nil || *options.CircuitBreakerRatio != 0.25 ||
		options.CircuitBreakerMinCount == nil || *options.CircuitBreakerMinCount != 5 ||
		options.ShouldContinue == nil {
		t.Fatalf("reconcile options = %+v", options)
	}
	if len(logger.entries) != 1 {
		t.Fatalf("logs = %#v", logger.entries)
	}
	entry := logger.entries[0]
	if entry.level != platform.LogLevelInfo || entry.worker != logWorker ||
		entry.message != "EventSub reconciliation completed" ||
		entry.destination != platform.LogDestinationConsole {
		t.Fatalf("log entry = %+v", entry)
	}
	if entry.fields["activeChannels"] != 2 || entry.fields["subscriptionsCreated"] != 1 {
		t.Fatalf("log fields = %#v", entry.fields)
	}
	if errs, ok := entry.fields["errors"].([]string); !ok || len(errs) != 0 {
		t.Fatalf("log errors field = %#v", entry.fields["errors"])
	}
	if delay := service.Delay(outcome, err); delay != 6*time.Hour {
		t.Fatalf("delay = %v, want 6h", delay)
	}
}

func TestServicePassFailureLogsAndReleases(t *testing.T) {
	clock := newServiceClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	locker := newTestLocker(true)
	reconciler := &testReconciler{fn: func(context.Context, eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error) {
		return eventsub.ReconciliationResult{}, errors.New("provider boom")
	}}
	logger := &testLogger{}
	service := NewService(baseTestConfig(), locker, reconciler, logger, clock)
	_, err := service.Pass(context.Background())
	if err == nil || err.Error() != "provider boom" {
		t.Fatalf("err = %v", err)
	}
	if len(locker.releaseCalls) != 1 {
		t.Fatal("lock not released after failure")
	}
	if len(logger.entries) != 1 {
		t.Fatalf("logs = %#v", logger.entries)
	}
	entry := logger.entries[0]
	if entry.level != platform.LogLevelError || entry.message != "EventSub reconciliation failed" ||
		entry.destination != platform.LogDestinationBoth || entry.fields["error"] != "provider boom" {
		t.Fatalf("failure log = %+v", entry)
	}
	if delay := service.Delay(platform.Outcome{}, err); delay != 6*time.Hour {
		t.Fatalf("failure delay = %v, want 6h", delay)
	}
}

func TestServiceOwnershipLossWithoutHeartbeatLossLogsFailure(t *testing.T) {
	clock := newServiceClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	locker := newTestLocker(true)
	reconciler := &testReconciler{fn: func(context.Context, eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error) {
		return eventsub.ReconciliationResult{}, eventsub.ErrOwnershipLost
	}}
	logger := &testLogger{}
	service := NewService(baseTestConfig(), locker, reconciler, logger, clock)
	_, err := service.Pass(context.Background())
	if !errors.Is(err, eventsub.ErrOwnershipLost) {
		t.Fatalf("err = %v, want ownership lost", err)
	}
	if len(logger.entries) != 1 || logger.entries[0].message != "EventSub reconciliation failed" {
		t.Fatalf("ownership loss should log when heartbeat did not mark loss: %#v", logger.entries)
	}
	if len(locker.releaseCalls) != 1 {
		t.Fatal("lock not released")
	}
}

func TestServiceCancellationReleasesWithLiveContextAndSkipsFailureLog(t *testing.T) {
	clock := newServiceClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	locker := newTestLocker(true)
	ctx, cancel := context.WithCancel(context.Background())
	reconciler := &testReconciler{fn: func(context.Context, eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error) {
		cancel()
		return eventsub.ReconciliationResult{}, context.Canceled
	}}
	logger := &testLogger{}
	service := NewService(baseTestConfig(), locker, reconciler, logger, clock)
	_, err := service.Pass(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(logger.entries) != 0 {
		t.Fatalf("cancellation must not log failure: %#v", logger.entries)
	}
	if len(locker.releaseCalls) != 1 {
		t.Fatal("lock not released on cancellation")
	}
	if len(locker.releaseCtxErrs) != 1 || locker.releaseCtxErrs[0] != nil {
		t.Fatalf("release used canceled context: %#v", locker.releaseCtxErrs)
	}
}

func TestServiceRunOnStartFalseWaitsUntilDueAndRunOnceOverrides(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := newServiceClock(now)
	locker := newTestLocker(true)
	reconciler := &testReconciler{result: eventsub.ReconciliationResult{Errors: []string{}}}
	cfg := baseTestConfig()
	cfg.RunOnStart = false
	service := NewService(cfg, locker, reconciler, &testLogger{}, clock)
	outcome, err := service.Pass(context.Background())
	if err != nil || outcome.Events != 0 {
		t.Fatalf("premature Pass = %+v err=%v", outcome, err)
	}
	if reconciler.calls != 0 || len(locker.acquireCalls) != 0 {
		t.Fatal("runOnStart false must not run before interval")
	}
	if delay := service.Delay(outcome, err); delay != 6*time.Hour {
		t.Fatalf("initial delay = %v, want 6h", delay)
	}
	clock.SetNow(now.Add(6 * time.Hour))
	outcome, err = service.Pass(context.Background())
	if err != nil || outcome.Events != 1 || reconciler.calls != 1 {
		t.Fatalf("due Pass = %+v err=%v calls=%d", outcome, err, reconciler.calls)
	}

	onceClock := newServiceClock(now)
	onceLocker := newTestLocker(true)
	onceReconciler := &testReconciler{result: eventsub.ReconciliationResult{Errors: []string{}}}
	onceCfg := baseTestConfig()
	onceCfg.RunOnStart = false
	onceCfg.RunOnce = true
	onceService := NewService(onceCfg, onceLocker, onceReconciler, &testLogger{}, onceClock)
	outcome, err = onceService.Pass(context.Background())
	if err != nil || outcome.Events != 1 || onceReconciler.calls != 1 {
		t.Fatalf("once Pass = %+v err=%v calls=%d", outcome, err, onceReconciler.calls)
	}
}

func TestServiceHeartbeatRenewalLossAbortsWithoutFailureLog(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := newServiceClock(now)
	locker := newTestLocker(true)
	locker.renewResult = false
	locker.renewCh = make(chan struct{})
	reconciler := &testReconciler{}
	reconciler.fn = func(ctx context.Context, options eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error) {
		clock.after <- now
		<-locker.renewCh
		for attempt := 0; attempt < 1000; attempt++ {
			ok, err := options.ShouldContinue(ctx)
			if err != nil {
				return eventsub.ReconciliationResult{}, err
			}
			if !ok {
				return eventsub.ReconciliationResult{}, eventsub.ErrOwnershipLost
			}
			runtime.Gosched()
		}
		t.Fatal("ShouldContinue must be false after renewal loss")
		return eventsub.ReconciliationResult{}, nil
	}
	logger := &testLogger{}
	service := NewService(baseTestConfig(), locker, reconciler, logger, clock)
	outcome, err := service.Pass(context.Background())
	if err != nil || outcome.Events != 0 {
		t.Fatalf("Pass = %+v err=%v", outcome, err)
	}
	if len(locker.renewCalls) != 1 {
		t.Fatalf("renew calls = %#v", locker.renewCalls)
	}
	renewed := locker.renewCalls[0]
	if renewed.key != defaultLockKey || renewed.ttl != 3*time.Hour || renewed.token != locker.token {
		t.Fatalf("renew call = %#v token=%q", renewed, locker.token)
	}
	if len(logger.entries) != 0 {
		t.Fatalf("heartbeat lock loss must not log failure: %#v", logger.entries)
	}
	if len(locker.releaseCalls) != 1 {
		t.Fatal("lock not released after heartbeat loss")
	}
}

func TestServiceHeartbeatRenewalSuccessKeepsOwnership(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := newServiceClock(now)
	locker := newTestLocker(true)
	locker.renewCh = make(chan struct{})
	reconciler := &testReconciler{}
	reconciler.fn = func(ctx context.Context, options eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error) {
		clock.after <- now
		<-locker.renewCh
		ok, err := options.ShouldContinue(ctx)
		if err != nil || !ok {
			t.Fatalf("ShouldContinue after renewal = %v err=%v", ok, err)
		}
		return eventsub.ReconciliationResult{ActiveChannels: 1, Errors: []string{}}, nil
	}
	logger := &testLogger{}
	service := NewService(baseTestConfig(), locker, reconciler, logger, clock)
	outcome, err := service.Pass(context.Background())
	if err != nil || outcome.Events != 1 {
		t.Fatalf("Pass = %+v err=%v", outcome, err)
	}
	if len(locker.renewCalls) != 1 || len(logger.entries) != 1 || logger.entries[0].message != "EventSub reconciliation completed" {
		t.Fatalf("renew=%#v logs=%#v", locker.renewCalls, logger.entries)
	}
}

func TestHeartbeatIntervalUsesThirdOfTTLWithFiveSecondFloor(t *testing.T) {
	if got := heartbeatInterval(3 * time.Hour); got != time.Hour {
		t.Fatalf("heartbeatInterval(3h) = %v, want 1h", got)
	}
	if got := heartbeatInterval(600 * time.Second); got != 200*time.Second {
		t.Fatalf("heartbeatInterval(600s) = %v, want 200s", got)
	}
	if got := heartbeatInterval(9 * time.Second); got != 5*time.Second {
		t.Fatalf("heartbeatInterval(9s) = %v, want 5s", got)
	}
}

func TestServiceOwnerTokenAndShouldContinueUsesLockOwner(t *testing.T) {
	clock := newServiceClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	locker := newTestLocker(true)
	reconciler := &testReconciler{}
	reconciler.fn = func(ctx context.Context, options eventsub.ReconcileOptions) (eventsub.ReconciliationResult, error) {
		ok, err := options.ShouldContinue(ctx)
		if err != nil || !ok {
			t.Fatalf("initial ShouldContinue = %v err=%v", ok, err)
		}
		locker.mu.Lock()
		locker.useOverride = true
		locker.ownerOverride = "another-owner"
		locker.mu.Unlock()
		ok, err = options.ShouldContinue(ctx)
		if err != nil || ok {
			t.Fatalf("mismatched owner ShouldContinue = %v err=%v", ok, err)
		}
		return eventsub.ReconciliationResult{}, eventsub.ErrOwnershipLost
	}
	service := NewService(baseTestConfig(), locker, reconciler, &testLogger{}, clock)
	_, err := service.Pass(context.Background())
	if !errors.Is(err, eventsub.ErrOwnershipLost) {
		t.Fatalf("err = %v", err)
	}
	if locker.ownerCalls != 2 || !reflect.DeepEqual(locker.acquireCalls[0].key, defaultLockKey) {
		t.Fatalf("owner calls = %d acquire=%#v", locker.ownerCalls, locker.acquireCalls)
	}
}
