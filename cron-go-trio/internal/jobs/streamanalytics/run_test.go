package streamanalytics

import (
	"bytes"
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/core"
)

const wantDryRun = `{
  "worker": "stream_analytics",
  "message": "Dry run mode - resolved configuration",
  "config": {
    "intervalMs": 300000,
    "runOnStart": true,
    "runOnce": false,
    "dryRun": true,
    "lockKey": "worker:stream-analytics:lock",
    "lockTtlSeconds": 900,
    "lockRetryMs": 10000,
    "nodeEnv": "development"
  }
}
`

func TestDryRunPrintsConfigWithoutConnecting(t *testing.T) {
	var out bytes.Buffer
	env := fakes.Env(nil, fakes.NewClock(time.Unix(0, 0)), nil, &fakes.Log{}, &out, "--dry-run")
	// Deps is empty: any connection attempt would panic.
	if err := RunWith(context.Background(), env, Deps{}); err != nil {
		t.Fatal(err)
	}
	if out.String() != wantDryRun {
		t.Fatalf("dry run output:\n%s\nwant:\n%s", out.String(), wantDryRun)
	}
}

func TestResolveMatchesNumberSemantics(t *testing.T) {
	env := fakes.Env(core.MapVars{
		"STREAM_ANALYTICS_INTERVAL_MS":             "abc",
		"STREAM_ANALYTICS_RUN_ON_START":            "FALSE",
		"STREAM_ANALYTICS_WORKER_LOCK_TTL_SECONDS": " 5 ",
		"STREAM_ANALYTICS_WORKER_LOCK_RETRY_MS":    "0x2710",
		"STREAM_ANALYTICS_WORKER_LOCK_KEY":         "lock:ñ😀",
		"NODE_ENV":                                 "production",
	}, fakes.NewClock(time.Unix(0, 0)), nil, &fakes.Log{}, nil, "--once")
	c := Resolve(env)
	if !math.IsNaN(c.IntervalMs) || !c.RunOnStart || c.LockTTLSeconds != 120 || c.LockRetryMs != 10000 || !c.RunOnce || c.LockKey != "lock:ñ😀" {
		t.Fatalf("config = %+v", c)
	}
	out, err := DryRunJSON(c)
	if err != nil || !bytes.Contains(out, []byte(`"intervalMs": null`)) || !bytes.Contains(out, []byte(`"lockKey": "lock:ñ😀"`)) {
		t.Fatalf("json = %s, %v", out, err)
	}
	if timerDelay(c.IntervalMs) != time.Millisecond || timerDelay(3e9) != time.Millisecond || timerDelay(60000) != time.Minute {
		t.Error("timerDelay differs from setTimeout")
	}
}

type fakeLock struct {
	mu      sync.Mutex
	holder  string
	busy    int
	expires int
	deleted bool
}

func (l *fakeLock) Acquire(_ context.Context, _, owner string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ttl != 900*time.Second {
		return false, errors.New("unexpected ttl")
	}
	if l.busy > 0 {
		l.busy--
		return false, nil
	}
	if l.holder != "" {
		return false, nil
	}
	l.holder = owner
	return true, nil
}

func (l *fakeLock) Owner(context.Context, string) (string, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holder, l.holder != "", nil
}

func (l *fakeLock) Expire(context.Context, string, time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expires++
	return nil
}

func (l *fakeLock) Delete(context.Context, string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holder, l.deleted = "", true
	return nil
}

func (l *fakeLock) steal(owner string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holder = owner
}

type recorder struct {
	mu     sync.Mutex
	steps  []string
	closed int
}

func (r *recorder) add(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, step)
}

func (r *recorder) deps(lock *fakeLock, reconcileErr error, collect func()) Deps {
	return Deps{
		Connect:      func(context.Context) (Locker, error) { r.add("connect"); return lock, nil },
		LoadAccounts: func(context.Context) error { r.add("accounts"); return errors.New("cache down") },
		Startup:      func(context.Context) { r.add("startup") },
		Reconcile: func(context.Context, *core.Env) error {
			r.add("reconcile")
			return reconcileErr
		},
		Collect: func(context.Context) (int, error) {
			r.add("collect")
			if collect != nil {
				collect()
			}
			return 0, nil
		},
		CloseGrowth: func(context.Context) error { r.mu.Lock(); r.closed++; r.mu.Unlock(); return nil },
		Owner:       "me",
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRunOnceReleasesLockAndSurvivesReconcileFailure(t *testing.T) {
	log := &fakes.Log{}
	clock := fakes.NewClock(time.Unix(1_800_000_000, 0))
	env := fakes.Env(nil, clock, nil, log, nil, "--once")
	lock := &fakeLock{busy: 2}
	r := &recorder{}
	if err := RunWith(context.Background(), env, r.deps(lock, errors.New("mongo timeout"), nil)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"connect", "accounts", "startup", "reconcile", "collect"}; !equal(r.steps, want) {
		t.Errorf("steps = %v, want %v", r.steps, want)
	}
	if !lock.deleted || lock.holder != "" || r.closed != 1 {
		t.Errorf("deleted=%v holder=%q closed=%d", lock.deleted, lock.holder, r.closed)
	}
	if slept := clock.Slept(); len(slept) != 2 || slept[0] != 10*time.Second {
		t.Errorf("lock retry sleeps = %v", slept)
	}
	if n := len(log.Entries("warn")); n != 2 {
		t.Errorf("busy-lock warnings = %d, want 2", n)
	}
	errs := log.Entries("error")
	if len(errs) != 1 || errs[0].Fields["operation"] != "authorization_reconciliation" {
		t.Fatalf("errors = %#v", errs)
	}
	for _, e := range log.Entries("") {
		for _, v := range e.Fields {
			if s, ok := v.(string); ok && (s == "mongo timeout" || s == "cache down") {
				t.Errorf("raw error logged: %#v", e)
			}
		}
	}
}

func TestRunOnceLostLockFailsWithoutDeleting(t *testing.T) {
	env := fakes.Env(nil, fakes.NewClock(time.Unix(0, 0)), nil, &fakes.Log{}, nil, "--once")
	lock := &fakeLock{}
	r := &recorder{}
	deps := r.deps(lock, nil, nil)
	deps.Startup = func(context.Context) { lock.steal("other") }
	err := RunWith(context.Background(), env, deps)
	if !errors.Is(err, errLockLost) {
		t.Fatalf("err = %v", err)
	}
	if lock.deleted || lock.holder != "other" || r.closed != 1 {
		t.Errorf("deleted=%v holder=%q closed=%d", lock.deleted, lock.holder, r.closed)
	}
}

func TestIntervalLoopStopsOnShutdownAndReleases(t *testing.T) {
	clock := fakes.NewClock(time.Unix(0, 0))
	log := &fakes.Log{}
	env := fakes.Env(nil, clock, nil, log, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lock := &fakeLock{}
	r := &recorder{}
	collects := 0
	if err := RunWith(ctx, env, r.deps(lock, nil, func() {
		if collects++; collects == 3 {
			cancel()
		}
	})); err != nil {
		t.Fatal(err)
	}
	ticks := 0
	for _, e := range log.Entries("info") {
		if e.Message == "Running stream analytics snapshot tick" {
			ticks++
		}
	}
	if ticks != 3 || collects != 3 {
		t.Errorf("ticks=%d collects=%d, want startup + 2 intervals", ticks, collects)
	}
	if slept := clock.Slept(); len(slept) != 2 || slept[0] != 5*time.Minute || slept[1] != 5*time.Minute {
		t.Errorf("interval sleeps = %v", slept)
	}
	if !lock.deleted || r.closed != 1 || lock.expires != 3 {
		t.Errorf("deleted=%v closed=%d expires=%d", lock.deleted, r.closed, lock.expires)
	}
}

func TestIntervalLoopExitsWhenLockTaken(t *testing.T) {
	env := fakes.Env(core.MapVars{"STREAM_ANALYTICS_RUN_ON_START": "false"}, fakes.NewClock(time.Unix(0, 0)), nil, &fakes.Log{}, nil)
	lock := &fakeLock{}
	r := &recorder{}
	deps := r.deps(lock, nil, nil)
	deps.Startup = func(context.Context) { lock.steal("other") }
	if err := RunWith(context.Background(), env, deps); err != nil {
		t.Fatalf("lost lock in the loop must exit cleanly, got %v", err)
	}
	if lock.deleted || lock.holder != "other" || r.closed != 1 {
		t.Errorf("deleted=%v holder=%q closed=%d", lock.deleted, lock.holder, r.closed)
	}
	for _, step := range r.steps {
		if step == "collect" {
			t.Error("collected without the lock")
		}
	}
}
