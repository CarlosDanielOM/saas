package supervisor

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"dimacron/internal/registry"
)

func containsSignal(signals []os.Signal, want os.Signal) bool {
	for _, sig := range signals {
		if sig == want {
			return true
		}
	}
	return false
}

func metricCount(metrics *fakeMetrics) int {
	metrics.mu.Lock()
	defer metrics.mu.Unlock()
	return len(metrics.calls)
}

func TestDryRunSpawnsAllRegistryWorkersWithoutRestart(t *testing.T) {
	logger := newFakeLogger()
	metrics := newFakeMetrics()
	clock := newFakeClock()
	pid := 0
	spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
		pid++
		process := newFakeProcess(pid)
		process.exit(0, "", nil)
		return process, nil
	})
	signals := make(chan os.Signal, 1)
	env := testEnv(fakeVars{}, []string{"--dry-run"}, clock, logger, metrics)
	if err := run(context.Background(), env, testDeps(spawner, signals), registry.All); err != nil {
		t.Fatalf("dry-run run returned error: %v", err)
	}
	launches := spawner.launches()
	if len(launches) != len(registry.All) {
		t.Fatalf("spawn count = %d, want %d", len(launches), len(registry.All))
	}
	for i, def := range registry.All {
		launch := launches[i]
		if launch.command != "dimacron-test" {
			t.Errorf("worker %s: command = %q", def.Name, launch.command)
		}
		wantArgs := []string{"--worker=" + def.Name, "--dry-run"}
		if !reflect.DeepEqual(launch.args, wantArgs) {
			t.Errorf("worker %s: args = %v, want %v", def.Name, launch.args, wantArgs)
		}
		envMap := parseEnvMap(t, launch.env)
		if envMap["CRON_SUPERVISOR"] != "true" {
			t.Errorf("worker %s: CRON_SUPERVISOR = %q", def.Name, envMap["CRON_SUPERVISOR"])
		}
		if envMap["CRON_WORKER_NAME"] != def.Name {
			t.Errorf("worker %s: CRON_WORKER_NAME = %q", def.Name, envMap["CRON_WORKER_NAME"])
		}
	}
	if count := clock.requestCount(); count != 0 {
		t.Errorf("dry-run clock requests = %d, want 0", count)
	}
	if count := metricCount(metrics); count != 0 {
		t.Errorf("dry-run metrics = %d, want 0", count)
	}
}

func TestEnabledGateAndDisabledLog(t *testing.T) {
	defs := []registry.Worker{
		{Name: "enabled-default", Prefix: "enabled_default"},
		{Name: "enabled-false", Prefix: "enabled_false", EnabledEnv: "GATE_A"},
		{Name: "enabled-other", Prefix: "enabled_other", EnabledEnv: "GATE_B"},
	}
	t.Run("false disables only that worker", func(t *testing.T) {
		logger := newFakeLogger()
		metrics := newFakeMetrics()
		clock := newFakeClock()
		spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
			process := newFakeProcess(1)
			process.exit(0, "", nil)
			return process, nil
		})
		vars := fakeVars{values: map[string]string{"GATE_A": "false", "GATE_B": "0"}}
		env := testEnv(vars, []string{"--dry-run"}, clock, logger, metrics)
		if err := run(context.Background(), env, testDeps(spawner, make(chan os.Signal, 1)), defs); err != nil {
			t.Fatalf("run returned error: %v", err)
		}
		launches := spawner.launches()
		if len(launches) != 2 {
			t.Fatalf("spawn count = %d, want 2", len(launches))
		}
		if launches[0].args[0] != "--worker=enabled-default" || launches[1].args[0] != "--worker=enabled-other" {
			t.Fatalf("spawned workers = %q, %q", launches[0].args[0], launches[1].args[0])
		}
		entry := waitLog(t, logger, "Cron worker disabled; not starting", nil)
		if entry.fields["name"] != "enabled-false" || entry.fields["enabledEnv"] != "GATE_A" {
			t.Fatalf("disabled log fields = %#v", entry.fields)
		}
		if entry.worker != "cron_supervisor" || entry.opt.Destination != "console" {
			t.Fatalf("disabled log routing = %q / %#v", entry.worker, entry.opt)
		}
	})
	t.Run("case-sensitive non-false value enables worker", func(t *testing.T) {
		logger := newFakeLogger()
		metrics := newFakeMetrics()
		clock := newFakeClock()
		spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
			process := newFakeProcess(1)
			process.exit(0, "", nil)
			return process, nil
		})
		vars := fakeVars{values: map[string]string{"GATE_A": "FALSE", "GATE_B": "true"}}
		env := testEnv(vars, []string{"--dry-run"}, clock, logger, metrics)
		if err := run(context.Background(), env, testDeps(spawner, make(chan os.Signal, 1)), defs); err != nil {
			t.Fatalf("run returned error: %v", err)
		}
		if launches := spawner.launches(); len(launches) != 3 {
			t.Fatalf("spawn count = %d, want 3", len(launches))
		}
	})
}

func TestWaitModesAggregateFailuresAndNeverRestart(t *testing.T) {
	defs := []registry.Worker{
		{Name: "ok-job", Prefix: "ok_job"},
		{Name: "bad-job", Prefix: "bad_job"},
	}
	cases := []struct {
		name      string
		args      []string
		badCode   int
		wantError bool
	}{
		{"once all ok", []string{"--once"}, 0, false},
		{"once one failed", []string{"--once"}, 2, true},
		{"dry-run all ok", []string{"--dry-run"}, 0, false},
		{"dry-run one failed", []string{"--dry-run"}, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger := newFakeLogger()
			metrics := newFakeMetrics()
			clock := newFakeClock()
			spawner := newFakeSpawner(func(spec launchSpec) (childProcess, error) {
				process := newFakeProcess(1)
				if spec.args[0] == "--worker=bad-job" {
					process.exit(tc.badCode, "", nil)
				} else {
					process.exit(0, "", nil)
				}
				return process, nil
			})
			env := testEnv(fakeVars{}, tc.args, clock, logger, metrics)
			err := run(context.Background(), env, testDeps(spawner, make(chan os.Signal, 1)), defs)
			if (err != nil) != tc.wantError {
				t.Fatalf("run error = %v, wantError = %v", err, tc.wantError)
			}
			if launches := spawner.launches(); len(launches) != 2 {
				t.Fatalf("spawn count = %d, want 2", len(launches))
			}
			if count := clock.requestCount(); count != 0 {
				t.Fatalf("clock requests = %d, want 0 (no respawn)", count)
			}
			if count := metricCount(metrics); count != 0 {
				t.Fatalf("metrics = %d, want 0 (no respawn)", count)
			}
		})
	}
}

func TestSpawnErrorOnceEmitsErrorMetricAndFails(t *testing.T) {
	logger := newFakeLogger()
	metrics := newFakeMetrics()
	clock := newFakeClock()
	spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
		return nil, errors.New("boom")
	})
	env := testEnv(fakeVars{}, []string{"--once"}, clock, logger, metrics)
	defs := []registry.Worker{{Name: "spawn-fail", Prefix: "roulette-actions"}}
	err := run(context.Background(), env, testDeps(spawner, make(chan os.Signal, 1)), defs)
	if err == nil {
		t.Fatal("run returned nil, want failure")
	}
	call := waitMetric(t, metrics, "worker", "roulette-actions.errors")
	if call.value != 1 || call.outcome != "error" || call.channel != "" {
		t.Fatalf("error metric = %#v", call)
	}
	entry := waitLog(t, logger, "Cron worker process failed", nil)
	if entry.fields["name"] != "spawn-fail" || entry.fields["step"] != "spawn" || entry.fields["code"] != "CRON_WORKER_PROCESS" {
		t.Fatalf("error log fields = %#v", entry.fields)
	}
	if entry.opt.Destination != "console" || entry.worker != "cron_supervisor" {
		t.Fatalf("error log routing = %q / %#v", entry.worker, entry.opt)
	}
	if launches := spawner.launches(); len(launches) != 1 {
		t.Fatalf("spawn count = %d, want 1", len(launches))
	}
	if count := clock.requestCount(); count != 0 {
		t.Fatalf("clock requests = %d, want 0", count)
	}
}

func TestOnceInterruptedIsFailure(t *testing.T) {
	logger := newFakeLogger()
	metrics := newFakeMetrics()
	clock := newFakeClock()
	procCh := make(chan *fakeProcess, 1)
	spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
		process := newFakeProcess(1)
		process.onSignal = func(p *fakeProcess, sig os.Signal) {
			if sig == syscall.SIGTERM {
				p.exit(0, "", nil)
			}
		}
		procCh <- process
		return process, nil
	})
	signals := make(chan os.Signal, 1)
	env := testEnv(fakeVars{}, []string{"--once"}, clock, logger, metrics)
	defs := []registry.Worker{{Name: "slow-job", Prefix: "slow_job"}}
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(context.Background(), env, testDeps(spawner, signals), defs)
	}()
	waitSpawn(t, spawner)
	process := <-procCh
	signals <- syscall.SIGINT
	err := waitRun(t, errCh)
	if err == nil {
		t.Fatal("interrupted once run returned nil, want failure")
	}
	if !containsSignal(process.signalList(), syscall.SIGTERM) {
		t.Fatalf("child signals = %v, want SIGTERM", formatSignals(process.signalList()))
	}
	entry := waitLog(t, logger, "Shutting down cron supervisor", nil)
	if entry.fields["signal"] != "SIGINT" {
		t.Fatalf("shutdown signal field = %#v", entry.fields["signal"])
	}
}

func TestNormalModeRestartsExitedWorkerAndReturnsNilOnSignal(t *testing.T) {
	logger := newFakeLogger()
	metrics := newFakeMetrics()
	clock := newFakeClock()
	signals := make(chan os.Signal, 1)

	var mu sync.Mutex
	spawnCount := 0
	var processes []*fakeProcess
	spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
		mu.Lock()
		spawnCount++
		index := spawnCount
		mu.Unlock()
		process := newFakeProcess(index)
		if index == 1 {
			process.exit(7, "", nil)
		} else {
			process.onSignal = func(p *fakeProcess, sig os.Signal) {
				if sig == syscall.SIGTERM {
					p.exit(0, "", nil)
				}
			}
		}
		mu.Lock()
		processes = append(processes, process)
		mu.Unlock()
		return process, nil
	})
	env := testEnv(fakeVars{}, nil, clock, logger, metrics)
	defs := []registry.Worker{{Name: "restart-job", Prefix: "restart_job"}}
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(context.Background(), env, testDeps(spawner, signals), defs)
	}()

	waitSpawn(t, spawner)
	request := waitClockRequest(t, clock)
	if request.duration != 5*time.Second {
		t.Fatalf("restart delay = %v, want 5s", request.duration)
	}
	call := waitMetric(t, metrics, "worker", "restart_job.restarts")
	if call.value != 1 || call.outcome != "error" {
		t.Fatalf("restart metric = %#v", call)
	}
	exitEntry := waitLog(t, logger, "Cron worker process exited", nil)
	if exitEntry.fields["name"] != "restart-job" || exitEntry.fields["code"] != 7 || exitEntry.fields["restarting"] != true {
		t.Fatalf("exit log fields = %#v", exitEntry.fields)
	}
	if exitEntry.fields["signal"] != nil {
		t.Fatalf("exit log signal = %#v, want nil", exitEntry.fields["signal"])
	}

	request.ch <- time.Time{}
	waitSpawn(t, spawner)
	started := waitLog(t, logger, "Started cron worker process", func(entry logEntry) bool {
		count, ok := entry.fields["restartCount"].(int)
		return ok && count == 1
	})
	if started.fields["name"] != "restart-job" {
		t.Fatalf("second started log fields = %#v", started.fields)
	}
	signals <- syscall.SIGTERM
	if err := waitRun(t, errCh); err != nil {
		t.Fatalf("normal shutdown returned error: %v", err)
	}

	mu.Lock()
	count := spawnCount
	saved := append([]*fakeProcess(nil), processes...)
	mu.Unlock()
	if count != 2 {
		t.Fatalf("spawn count = %d, want 2", count)
	}
	if !containsSignal(saved[1].signalList(), syscall.SIGTERM) {
		t.Fatalf("second child signals = %v, want SIGTERM", formatSignals(saved[1].signalList()))
	}
}

func TestShutdownCancelsPendingRestart(t *testing.T) {
	logger := newFakeLogger()
	metrics := newFakeMetrics()
	clock := newFakeClock()
	signals := make(chan os.Signal, 1)
	first := newFakeProcess(1)
	spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
		first.exit(1, "", nil)
		return first, nil
	})
	env := testEnv(fakeVars{}, nil, clock, logger, metrics)
	defs := []registry.Worker{{Name: "cancel-job", Prefix: "cancel_job"}}
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(context.Background(), env, testDeps(spawner, signals), defs)
	}()

	waitSpawn(t, spawner)
	request := waitClockRequest(t, clock)
	if request.duration != 5*time.Second {
		t.Fatalf("restart delay = %v, want 5s", request.duration)
	}
	waitMetric(t, metrics, "worker", "cancel_job.restarts")
	waitLog(t, logger, "Cron worker process exited", nil)

	signals <- syscall.SIGINT
	if err := waitRun(t, errCh); err != nil {
		t.Fatalf("shutdown returned error: %v", err)
	}
	shutdownEntry := waitLog(t, logger, "Shutting down cron supervisor", nil)
	if shutdownEntry.fields["signal"] != "SIGINT" {
		t.Fatalf("shutdown signal field = %#v", shutdownEntry.fields["signal"])
	}
	request.ch <- time.Time{}
	if launches := spawner.launches(); len(launches) != 1 {
		t.Fatalf("spawn count = %d, want 1 after cancelled restart", len(launches))
	}
}

func TestNormalSpawnErrorLogsAndRestarts(t *testing.T) {
	logger := newFakeLogger()
	metrics := newFakeMetrics()
	clock := newFakeClock()
	signals := make(chan os.Signal, 1)

	var mu sync.Mutex
	spawnCount := 0
	var secondProcess *fakeProcess
	spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
		mu.Lock()
		spawnCount++
		index := spawnCount
		mu.Unlock()
		if index == 1 {
			return nil, &os.PathError{Op: "start", Path: "dimacron-test", Err: syscall.ENOENT}
		}
		process := newFakeProcess(index)
		process.onSignal = func(p *fakeProcess, sig os.Signal) {
			if sig == syscall.SIGTERM {
				p.exit(0, "", nil)
			}
		}
		mu.Lock()
		secondProcess = process
		mu.Unlock()
		return process, nil
	})
	env := testEnv(fakeVars{}, nil, clock, logger, metrics)
	defs := []registry.Worker{{Name: "spawn-job", Prefix: "roulette-actions"}}
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(context.Background(), env, testDeps(spawner, signals), defs)
	}()

	waitSpawn(t, spawner)
	request := waitClockRequest(t, clock)
	if request.duration != 5*time.Second {
		t.Fatalf("restart delay = %v, want 5s", request.duration)
	}
	errorCall := waitMetric(t, metrics, "worker", "roulette-actions.errors")
	if errorCall.value != 1 || errorCall.outcome != "error" {
		t.Fatalf("error metric = %#v", errorCall)
	}
	restartCall := waitMetric(t, metrics, "worker", "roulette-actions.restarts")
	if restartCall.value != 1 || restartCall.outcome != "error" {
		t.Fatalf("restart metric = %#v", restartCall)
	}
	errorEntry := waitLog(t, logger, "Cron worker process failed", nil)
	if errorEntry.fields["step"] != "spawn" || errorEntry.fields["code"] != "ENOENT" {
		t.Fatalf("spawn error log fields = %#v", errorEntry.fields)
	}

	request.ch <- time.Time{}
	waitSpawn(t, spawner)
	signals <- syscall.SIGTERM
	if err := waitRun(t, errCh); err != nil {
		t.Fatalf("normal shutdown returned error: %v", err)
	}
	mu.Lock()
	count := spawnCount
	second := secondProcess
	mu.Unlock()
	if count != 2 {
		t.Fatalf("spawn count = %d, want 2", count)
	}
	if second == nil || !containsSignal(second.signalList(), syscall.SIGTERM) {
		t.Fatalf("second child did not receive SIGTERM")
	}
}

func TestShutdownSendsTermThenKillAfterTimeout(t *testing.T) {
	logger := newFakeLogger()
	metrics := newFakeMetrics()
	clock := newFakeClock()
	signals := make(chan os.Signal, 1)

	var process *fakeProcess
	spawner := newFakeSpawner(func(launchSpec) (childProcess, error) {
		p := newFakeProcess(42)
		process = p
		return p, nil
	})
	env := testEnv(fakeVars{}, nil, clock, logger, metrics)
	defs := []registry.Worker{{Name: "stuck-job", Prefix: "stuck_job"}}
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(context.Background(), env, testDeps(spawner, signals), defs)
	}()

	waitSpawn(t, spawner)
	signals <- syscall.SIGINT
	shutdownEntry := waitLog(t, logger, "Shutting down cron supervisor", nil)
	if shutdownEntry.fields["signal"] != "SIGINT" {
		t.Fatalf("shutdown signal field = %#v", shutdownEntry.fields["signal"])
	}
	workers, ok := shutdownEntry.fields["workers"].([]map[string]any)
	if !ok || len(workers) != 1 {
		t.Fatalf("shutdown workers field = %#v", shutdownEntry.fields["workers"])
	}
	if workers[0]["name"] != "stuck-job" {
		t.Fatalf("shutdown worker name = %#v", workers[0]["name"])
	}
	if got := waitSignal(t, process.signalCh); got != syscall.SIGTERM {
		t.Fatalf("first child signal = %v, want SIGTERM", got)
	}
	request := waitClockRequest(t, clock)
	if request.duration != shutdownTimeout {
		t.Fatalf("shutdown timeout = %v, want %v", request.duration, shutdownTimeout)
	}
	request.ch <- time.Time{}
	if err := waitRun(t, errCh); err != nil {
		t.Fatalf("shutdown returned error: %v", err)
	}
	signalList := process.signalList()
	if len(signalList) < 2 || signalList[0] != syscall.SIGTERM || signalList[1] != syscall.SIGKILL {
		t.Fatalf("child signals = %v, want [SIGTERM SIGKILL]", formatSignals(signalList))
	}
	process.exit(1, "SIGKILL", nil)
	exitEntry := waitLog(t, logger, "Cron worker process exited", nil)
	if exitEntry.fields["restarting"] != false {
		t.Fatalf("exit log restarting = %#v, want false", exitEntry.fields["restarting"])
	}
}
