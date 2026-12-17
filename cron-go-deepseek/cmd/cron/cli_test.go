package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/registry"
)

type envRecord struct {
	name   string
	prefix string
	args   []string
	env    *platform.Env
}

type testEntry struct {
	deps       entryDeps
	envs       []envRecord
	cleanups   atomic.Int32
	lookupCall atomic.Int32
	superCall  atomic.Int32
	superErr   error
	closedCtx  atomic.Bool
}

func newTestEntry(getenv func(string) string, workers map[string]registry.Worker) *testEntry {
	entry := &testEntry{}
	entry.deps = entryDeps{
		getenv: getenv,
		lookup: func(name string) (registry.Worker, bool) {
			entry.lookupCall.Add(1)
			worker, ok := workers[name]
			return worker, ok
		},
		runSupervisor: func(ctx context.Context, env *platform.Env) error {
			entry.superCall.Add(1)
			if ctx == nil {
				return errors.New("nil context")
			}
			return entry.superErr
		},
		buildEnv: func(name, prefix string, args []string) (*platform.Env, *cleanupStack) {
			env := baseEnv(name, prefix, args)
			cleanup := &cleanupStack{}
			cleanup.add(closerFunc(func(ctx context.Context) error {
				entry.cleanups.Add(1)
				if ctx.Err() == nil {
					entry.closedCtx.Store(true)
				}
				return nil
			}))
			entry.envs = append(entry.envs, envRecord{
				name:   name,
				prefix: prefix,
				args:   append([]string(nil), args...),
				env:    env,
			})
			return env, cleanup
		},
	}
	return entry
}

func TestRunCLIDispatchesDirectChild(t *testing.T) {
	var gotCtx context.Context
	var gotEnv *platform.Env
	workers := map[string]registry.Worker{
		"timer": {
			Name:   "timer",
			Prefix: "timer",
			Run: func(ctx context.Context, env *platform.Env) error {
				gotCtx = ctx
				gotEnv = env
				return nil
			},
		},
	}
	getenv := func(key string) string {
		switch key {
		case "CRON_SUPERVISOR":
			return "true"
		case "CRON_WORKER_NAME":
			return "timer"
		default:
			return ""
		}
	}
	entry := newTestEntry(getenv, workers)
	ctx := context.Background()

	code, err := runCLI(ctx, []string{"--once", "--worker", "timer", "--dry-run"}, entry.deps)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	if gotCtx != ctx {
		t.Fatal("worker did not receive the entry context")
	}
	if gotEnv == nil || gotEnv != entry.envs[0].env {
		t.Fatal("worker did not receive built environment")
	}
	if entry.envs[0].name != "timer" || entry.envs[0].prefix != "timer" {
		t.Fatalf("buildEnv target = %q/%q", entry.envs[0].name, entry.envs[0].prefix)
	}
	if !reflect.DeepEqual(entry.envs[0].args, []string{"--once", "--dry-run"}) {
		t.Fatalf("env args = %#v", entry.envs[0].args)
	}
	if entry.cleanups.Load() != 1 {
		t.Fatalf("cleanup calls = %d, want 1", entry.cleanups.Load())
	}
	if !entry.closedCtx.Load() {
		t.Fatal("cleanup did not receive a live context")
	}
}

func TestRunCLIDirectChildFailureReturnsNonzeroAfterCleanup(t *testing.T) {
	workers := map[string]registry.Worker{
		"goals": {
			Name:   "goals",
			Prefix: "goals",
			Run: func(context.Context, *platform.Env) error {
				return errors.New("boom")
			},
		},
	}
	getenv := func(key string) string {
		if key == "CRON_SUPERVISOR" {
			return "true"
		}
		if key == "CRON_WORKER_NAME" {
			return "goals"
		}
		return ""
	}
	entry := newTestEntry(getenv, workers)
	code, err := runCLI(context.Background(), []string{"--worker=goals"}, entry.deps)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want worker error", err)
	}
	if entry.cleanups.Load() != 1 {
		t.Fatalf("cleanup calls = %d, want 1", entry.cleanups.Load())
	}
}

func TestRunCLIDirectChildValidation(t *testing.T) {
	validWorker := registry.Worker{
		Name:   "timer",
		Prefix: "timer",
		Run:    func(context.Context, *platform.Env) error { return nil },
	}
	tests := []struct {
		name       string
		args       []string
		getenv     map[string]string
		workers    map[string]registry.Worker
		wantErrSub string
	}{
		{
			name:       "missing supervisor marker",
			args:       []string{"--worker=timer"},
			getenv:     map[string]string{"CRON_WORKER_NAME": "timer"},
			workers:    map[string]registry.Worker{"timer": validWorker},
			wantErrSub: "CRON_SUPERVISOR",
		},
		{
			name:       "supervisor marker not exactly true",
			args:       []string{"--worker=timer"},
			getenv:     map[string]string{"CRON_SUPERVISOR": "TRUE", "CRON_WORKER_NAME": "timer"},
			workers:    map[string]registry.Worker{"timer": validWorker},
			wantErrSub: "CRON_SUPERVISOR",
		},
		{
			name:       "missing worker identity",
			args:       []string{"--worker=timer"},
			getenv:     map[string]string{"CRON_SUPERVISOR": "true"},
			workers:    map[string]registry.Worker{"timer": validWorker},
			wantErrSub: "CRON_WORKER_NAME",
		},
		{
			name:       "mismatched worker identity",
			args:       []string{"--worker", "timer"},
			getenv:     map[string]string{"CRON_SUPERVISOR": "true", "CRON_WORKER_NAME": "goals"},
			workers:    map[string]registry.Worker{"timer": validWorker},
			wantErrSub: "CRON_WORKER_NAME",
		},
		{
			name:       "unknown worker",
			args:       []string{"--worker=unknown"},
			getenv:     map[string]string{"CRON_SUPERVISOR": "true", "CRON_WORKER_NAME": "unknown"},
			workers:    map[string]registry.Worker{"timer": validWorker},
			wantErrSub: "unknown cron worker",
		},
		{
			name:       "registry identity mismatch",
			args:       []string{"--worker=timer"},
			getenv:     map[string]string{"CRON_SUPERVISOR": "true", "CRON_WORKER_NAME": "timer"},
			workers:    map[string]registry.Worker{"timer": {Name: "other", Prefix: "other", Run: validWorker.Run}},
			wantErrSub: "registry",
		},
		{
			name:       "worker without run function",
			args:       []string{"--worker=timer"},
			getenv:     map[string]string{"CRON_SUPERVISOR": "true", "CRON_WORKER_NAME": "timer"},
			workers:    map[string]registry.Worker{"timer": {Name: "timer", Prefix: "timer"}},
			wantErrSub: "no run function",
		},
		{
			name:       "malformed worker flag",
			args:       []string{"--worker"},
			getenv:     map[string]string{"CRON_SUPERVISOR": "true", "CRON_WORKER_NAME": "timer"},
			workers:    map[string]registry.Worker{"timer": validWorker},
			wantErrSub: "--worker",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entry := newTestEntry(func(key string) string { return test.getenv[key] }, test.workers)
			code, err := runCLI(context.Background(), test.args, entry.deps)
			if code != 1 {
				t.Fatalf("code = %d, want 1", code)
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErrSub) {
				t.Fatalf("err = %v, want substring %q", err, test.wantErrSub)
			}
			if len(entry.envs) != 0 {
				t.Fatalf("invalid child constructed environment: %#v", entry.envs)
			}
			if entry.cleanups.Load() != 0 {
				t.Fatalf("invalid child ran cleanup")
			}
		})
	}
}

func TestRunCLIWorkerErrorWrapsName(t *testing.T) {
	worker := registry.Worker{
		Name:   "widgets",
		Prefix: "widgets",
		Run: func(context.Context, *platform.Env) error {
			return fmt.Errorf("startup failed")
		},
	}
	getenv := func(key string) string {
		switch key {
		case "CRON_SUPERVISOR":
			return "true"
		case "CRON_WORKER_NAME":
			return "widgets"
		default:
			return ""
		}
	}
	entry := newTestEntry(getenv, map[string]registry.Worker{"widgets": worker})
	_, err := runCLI(context.Background(), []string{"--worker=widgets"}, entry.deps)
	if err == nil || !strings.Contains(err.Error(), "widgets") || !strings.Contains(err.Error(), "startup failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunCLISupervisor(t *testing.T) {
	entry := newTestEntry(func(string) string { return "" }, nil)
	code, err := runCLI(context.Background(), []string{"--once", "--dry-run"}, entry.deps)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	if entry.superCall.Load() != 1 {
		t.Fatalf("supervisor calls = %d, want 1", entry.superCall.Load())
	}
	if entry.lookupCall.Load() != 0 {
		t.Fatal("supervisor path performed worker lookup")
	}
	if len(entry.envs) != 1 {
		t.Fatalf("built %d environments, want 1", len(entry.envs))
	}
	if entry.envs[0].name != supervisorName || entry.envs[0].prefix != supervisorPrefix {
		t.Fatalf("supervisor env target = %q/%q", entry.envs[0].name, entry.envs[0].prefix)
	}
	if !reflect.DeepEqual(entry.envs[0].args, []string{"--once", "--dry-run"}) {
		t.Fatalf("supervisor env args = %#v", entry.envs[0].args)
	}
	if entry.cleanups.Load() != 1 {
		t.Fatalf("cleanup calls = %d, want 1", entry.cleanups.Load())
	}
}

func TestRunCLISupervisorErrorAndIgnoredChildEnv(t *testing.T) {
	getenv := func(key string) string {
		if key == "CRON_SUPERVISOR" {
			return "true"
		}
		return ""
	}
	entry := newTestEntry(getenv, nil)
	entry.superErr = errors.New("failed")
	code, err := runCLI(context.Background(), nil, entry.deps)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("err = %v", err)
	}
	if entry.superCall.Load() != 1 {
		t.Fatal("supervisor not called")
	}
	if entry.cleanups.Load() != 1 {
		t.Fatalf("cleanup calls = %d, want 1", entry.cleanups.Load())
	}
}

func TestRunCLIDomainEventsChildPreservesConsumer(t *testing.T) {
	var gotArgs []string
	worker := registry.Worker{
		Name:   "domain-events",
		Prefix: "domain_events",
		Run: func(_ context.Context, env *platform.Env) error {
			gotArgs = append([]string(nil), env.Args...)
			return nil
		},
	}
	getenv := func(key string) string {
		switch key {
		case "CRON_SUPERVISOR":
			return "true"
		case "CRON_WORKER_NAME":
			return "domain-events"
		default:
			return ""
		}
	}
	entry := newTestEntry(getenv, map[string]registry.Worker{"domain-events": worker})
	code, err := runCLI(context.Background(),
		[]string{"--consumer=polar-credits-v1", "--worker=domain-events", "--once"}, entry.deps)
	if err != nil || code != 0 {
		t.Fatalf("runCLI() = (%d, %v), want (0, nil)", code, err)
	}
	wantArgs := []string{"--consumer=polar-credits-v1", "--once"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("worker args = %#v, want %#v", gotArgs, wantArgs)
	}
	if len(entry.envs) != 1 || !reflect.DeepEqual(entry.envs[0].args, wantArgs) {
		t.Fatalf("built env args = %#v, want %#v", entry.envs, wantArgs)
	}
	if entry.cleanups.Load() != 1 {
		t.Fatalf("cleanup calls = %d, want 1", entry.cleanups.Load())
	}
}

func TestRunCLIDirectChildWatchdogSkipsCleanupAndHungPass(t *testing.T) {
	watchdogErr := &platform.WatchdogError{Phase: "pass", Timeout: time.Second}
	passHung := make(chan struct{})
	releasePass := make(chan struct{})
	defer close(releasePass)
	worker := registry.Worker{
		Name:   "timer",
		Prefix: "timer",
		Run: func(context.Context, *platform.Env) error {
			go func() {
				close(passHung)
				<-releasePass
			}()
			<-passHung
			return watchdogErr
		},
	}
	getenv := func(key string) string {
		switch key {
		case "CRON_SUPERVISOR":
			return "true"
		case "CRON_WORKER_NAME":
			return "timer"
		default:
			return ""
		}
	}
	entry := newTestEntry(getenv, map[string]registry.Worker{"timer": worker})
	cleanupStarted := make(chan struct{})
	releaseCleanup := make(chan struct{})
	entry.deps.buildEnv = func(name, prefix string, args []string) (*platform.Env, *cleanupStack) {
		cleanup := &cleanupStack{}
		cleanup.add(closerFunc(func(context.Context) error {
			close(cleanupStarted)
			<-releaseCleanup
			return nil
		}))
		return baseEnv(name, prefix, args), cleanup
	}
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := runCLI(context.Background(), []string{"--worker=timer"}, entry.deps)
		done <- result{code: code, err: err}
	}()
	select {
	case got := <-done:
		if got.code != 1 {
			t.Fatalf("code = %d, want 1", got.code)
		}
		if got.err == nil || !errors.Is(got.err, platform.ErrWatchdogTimeout) {
			t.Fatalf("err = %v, want ErrWatchdogTimeout", got.err)
		}
		var wd *platform.WatchdogError
		if !errors.As(got.err, &wd) || wd != watchdogErr {
			t.Fatalf("err = %#v, want wrapping the original *WatchdogError", got.err)
		}
		if !strings.Contains(got.err.Error(), "timer") {
			t.Fatalf("err = %v, want worker name in error", got.err)
		}
	case <-cleanupStarted:
		close(releaseCleanup)
		t.Fatal("watchdog path ran full process cleanup")
	}
}

func TestRunCLISupervisorWatchdogSkipsCleanup(t *testing.T) {
	watchdogErr := &platform.WatchdogError{Phase: "pass", Timeout: time.Second}
	entry := newTestEntry(func(string) string { return "" }, nil)
	entry.superErr = watchdogErr
	code, err := runCLI(context.Background(), nil, entry.deps)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if err == nil || !errors.Is(err, platform.ErrWatchdogTimeout) {
		t.Fatalf("err = %v, want ErrWatchdogTimeout", err)
	}
	if entry.cleanups.Load() != 0 {
		t.Fatalf("watchdog path cleanup calls = %d, want 0", entry.cleanups.Load())
	}
}

func TestRunCLICleanupUsesLiveContextAfterCancellation(t *testing.T) {
	worker := registry.Worker{
		Name:   "timer",
		Prefix: "timer",
		Run:    func(context.Context, *platform.Env) error { return nil },
	}
	getenv := func(key string) string {
		switch key {
		case "CRON_SUPERVISOR":
			return "true"
		case "CRON_WORKER_NAME":
			return "timer"
		default:
			return ""
		}
	}
	entry := newTestEntry(getenv, map[string]registry.Worker{"timer": worker})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, err := runCLI(ctx, []string{"--worker=timer"}, entry.deps)
	if err != nil || code != 0 {
		t.Fatalf("run = (%d, %v), want (0, nil)", code, err)
	}
	if !entry.closedCtx.Load() {
		t.Fatal("cleanup context was cancelled with the run context")
	}
}
