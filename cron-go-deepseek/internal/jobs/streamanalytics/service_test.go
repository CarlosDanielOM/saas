package streamanalytics

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type logEntry struct {
	level   string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type fakeDeps struct {
	now time.Time

	acquireResults []bool
	acquireErr     error
	acquireCalls   int
	acquireToken   string
	acquireTTL     time.Duration
	refreshResults []bool
	refreshErr     error
	refreshCalls   int
	refreshToken   string
	releaseToken   string
	releaseCalls   int

	sleepCalls []time.Duration
	sleepErr   error
	sleepHook  func()

	logs []logEntry

	loadErr          error
	reconcileCalls   int
	tickReasons      []string
	tickEvents       int
	closeGrowthCalls int
	closeGrowthErr   error
}

func newFakeDeps() *fakeDeps {
	return &fakeDeps{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}

func (f *fakeDeps) Now() time.Time { return f.now }
func (f *fakeDeps) Sleep(_ context.Context, d time.Duration) error {
	f.sleepCalls = append(f.sleepCalls, d)
	if f.sleepHook != nil {
		f.sleepHook()
	}
	return f.sleepErr
}
func (f *fakeDeps) AcquireLock(_ context.Context, token string, ttl time.Duration) (bool, error) {
	f.acquireCalls++
	f.acquireToken = token
	f.acquireTTL = ttl
	if f.acquireErr != nil {
		return false, f.acquireErr
	}
	if len(f.acquireResults) == 0 {
		return true, nil
	}
	result := f.acquireResults[0]
	f.acquireResults = f.acquireResults[1:]
	return result, nil
}
func (f *fakeDeps) RefreshLock(_ context.Context, token string, _ time.Duration) (bool, error) {
	f.refreshCalls++
	f.refreshToken = token
	if f.refreshErr != nil {
		return false, f.refreshErr
	}
	if len(f.refreshResults) == 0 {
		return true, nil
	}
	result := f.refreshResults[0]
	f.refreshResults = f.refreshResults[1:]
	return result, nil
}
func (f *fakeDeps) ReleaseLock(_ context.Context, token string) error {
	f.releaseCalls++
	f.releaseToken = token
	return nil
}
func (f *fakeDeps) LoadTwitchAccounts(context.Context) error { return f.loadErr }
func (f *fakeDeps) ReconcileStartup(context.Context) int {
	f.reconcileCalls++
	return 0
}
func (f *fakeDeps) Tick(_ context.Context, reason string) int {
	f.tickReasons = append(f.tickReasons, reason)
	return f.tickEvents
}
func (f *fakeDeps) CloseGrowth(context.Context) error {
	f.closeGrowthCalls++
	return f.closeGrowthErr
}
func (f *fakeDeps) Log(_ context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	f.logs = append(f.logs, logEntry{level: level, message: message, fields: fields, opt: opt})
}

func testConfig() Config {
	return Config{
		IntervalMS:     300000,
		Interval:       5 * time.Minute,
		RunOnStart:     true,
		LockKey:        defaultLockKey,
		LockTTLSeconds: 900,
		LockTTL:        900 * time.Second,
		LockRetryMS:    10000,
		LockRetry:      10 * time.Second,
	}
}

func TestInitializeWaitsForContendedLock(t *testing.T) {
	deps := newFakeDeps()
	deps.acquireResults = []bool{false, false, true}
	svc := NewService(deps, testConfig())
	if err := svc.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if deps.acquireCalls != 3 || len(deps.sleepCalls) != 2 {
		t.Fatalf("acquire/sleep calls = %d/%d, want 3/2", deps.acquireCalls, len(deps.sleepCalls))
	}
	for _, delay := range deps.sleepCalls {
		if delay != 10*time.Second {
			t.Fatalf("retry sleep = %v, want 10s", delay)
		}
	}
	if !svc.HasLock() || deps.acquireToken == "" {
		t.Fatal("lock token should be non-empty")
	}
	warns := 0
	for _, entry := range deps.logs {
		if entry.level == platform.LogLevelWarn && entry.message == "Another stream analytics worker is active. Waiting for lock." {
			warns++
			if entry.opt.Destination != platform.LogDestinationConsole {
				t.Fatalf("warn destination = %q", entry.opt.Destination)
			}
		}
	}
	if warns != 2 {
		t.Fatalf("contention warnings = %d, want 2", warns)
	}
}

func TestInitializeStopsOnCancellationDuringWait(t *testing.T) {
	deps := newFakeDeps()
	deps.acquireResults = []bool{false, false}
	deps.sleepErr = context.Canceled
	svc := NewService(deps, testConfig())
	err := svc.Initialize(context.Background())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Initialize error = %v, want context.Canceled", err)
	}
	if svc.HasLock() || deps.acquireCalls != 1 {
		t.Fatalf("cancelled wait acquired lock or made extra calls")
	}
}

func TestPassRunOnceRefreshesLockAndPropagatesLoss(t *testing.T) {
	deps := newFakeDeps()
	deps.tickEvents = 4
	cfg := testConfig()
	cfg.RunOnce = true
	svc := NewService(deps, cfg)
	if err := svc.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	outcome, err := svc.Pass(context.Background())
	if err != nil || outcome.Events != 4 {
		t.Fatalf("Pass = %+v, %v; want 4 events", outcome, err)
	}
	if len(deps.tickReasons) != 1 || deps.tickReasons[0] != "run_once" {
		t.Fatalf("tick reasons = %v", deps.tickReasons)
	}
	if deps.refreshCalls != 1 || deps.refreshToken != deps.acquireToken {
		t.Fatalf("refresh calls/token mismatch")
	}

	// Once tick lock loss propagates immediately.
	deps2 := newFakeDeps()
	deps2.refreshResults = []bool{false}
	svc2 := NewService(deps2, cfg)
	if err := svc2.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.Pass(context.Background()); err == nil || !strings.Contains(err.Error(), "Worker lock lost") {
		t.Fatalf("once lock loss error = %v", err)
	}
}

func TestPassRunOnStartAndIntervalErrorPolicy(t *testing.T) {
	deps := newFakeDeps()
	deps.tickEvents = 2
	svc := NewService(deps, testConfig())
	if err := svc.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	if outcome, err := svc.Pass(context.Background()); err != nil || outcome.Events != 2 {
		t.Fatalf("startup pass = %+v, %v", outcome, err)
	}
	if outcome, err := svc.Pass(context.Background()); err != nil || outcome.Events != 2 {
		t.Fatalf("interval pass = %+v, %v", outcome, err)
	}
	if len(deps.tickReasons) != 2 || deps.tickReasons[0] != "startup" || deps.tickReasons[1] != "interval" {
		t.Fatalf("tick reasons = %v", deps.tickReasons)
	}
	if svc.Delay(platform.Outcome{}, nil) != 5*time.Minute {
		t.Fatal("Delay must return configured interval")
	}

	// RunOnStart=false skips the first pass without ticking and then runs interval.
	depsOff := newFakeDeps()
	cfgOff := testConfig()
	cfgOff.RunOnStart = false
	svcOff := NewService(depsOff, cfgOff)
	if err := svcOff.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	outcome, err := svcOff.Pass(context.Background())
	if err != nil || outcome.Events != 0 || len(depsOff.tickReasons) != 0 || depsOff.refreshCalls != 0 {
		t.Fatalf("runOnStart false first pass = %+v,%v ticks=%v", outcome, err, depsOff.tickReasons)
	}
	if _, err := svcOff.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(depsOff.tickReasons) != 1 || depsOff.tickReasons[0] != "interval" {
		t.Fatalf("runOnStart false later reasons = %v", depsOff.tickReasons)
	}

	// Interval lock loss logs the tick error, rechecks, then exits on loss.
	depsLost := newFakeDeps()
	depsLost.refreshResults = []bool{true, false, false}
	svcLost := NewService(depsLost, testConfig())
	if err := svcLost.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := svcLost.Pass(context.Background()); err != nil { // startup consumes true
		t.Fatal(err)
	}
	_, err = svcLost.Pass(context.Background())
	if err == nil || err.Error() != "Worker lock is no longer valid" {
		t.Fatalf("interval lock loss error = %v", err)
	}
	if depsLost.refreshCalls != 3 {
		t.Fatalf("refresh calls = %d, want 3", depsLost.refreshCalls)
	}
	foundTickError := false
	foundWarn := false
	for _, entry := range depsLost.logs {
		if entry.level == platform.LogLevelError && entry.message == "Error during stream analytics snapshot tick" {
			foundTickError = true
		}
		if entry.level == platform.LogLevelWarn && entry.message == "Worker lock is no longer valid. Exiting process to avoid duplicate workers." {
			foundWarn = true
			if entry.fields["lockKey"] != defaultLockKey {
				t.Fatalf("lockKey field = %v", entry.fields["lockKey"])
			}
		}
	}
	if !foundTickError || !foundWarn {
		t.Fatalf("expected tick error and lock warning logs, got %+v", depsLost.logs)
	}
}

func TestReleaseAndCloseGrowthOwnership(t *testing.T) {
	deps := newFakeDeps()
	svc := NewService(deps, testConfig())
	if err := svc.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	token := deps.acquireToken
	if err := svc.CloseGrowth(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := svc.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deps.releaseCalls != 1 || deps.releaseToken != token || deps.closeGrowthCalls != 1 {
		t.Fatalf("cleanup calls = release %d token %q growth %d", deps.releaseCalls, deps.releaseToken, deps.closeGrowthCalls)
	}
	if svc.HasLock() {
		t.Fatal("lock must clear after release")
	}
	// Second release is a no-op (token fencing).
	if err := svc.Release(context.Background()); err != nil || deps.releaseCalls != 1 {
		t.Fatal("duplicate release should be a no-op")
	}
}
