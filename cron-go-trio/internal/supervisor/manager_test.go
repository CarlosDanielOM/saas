package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/registry"
)

func workerName(c Command) string { return strings.TrimPrefix(c.Args[0], workerFlag) }

func TestRegistryLaunchesEveryEnabledWorkerOnce(t *testing.T) {
	h, d := newHarness(registry.All(), core.MapVars{"EVENTSUB_RECONCILIATION_ENABLED": "false"})
	h.launcher.prepare = func(p *fakeProc) { p.exitOnTerm = true }
	h.run(Config{RestartDelay: 5 * time.Second}, d)
	for range 31 {
		h.launcher.next(t)
	}
	h.rec.waitLogs(t, "Cron worker disabled; not starting", 1)
	commands := h.launcher.commands()
	if len(commands) != 31 {
		t.Fatalf("launches = %d", len(commands))
	}
	for i, c := range commands {
		name := workerName(c)
		if name == "eventsub-reconciliation" || c.Path != "/app/cron" || len(c.Args) != 1 {
			t.Errorf("launch %d: %+v", i, c)
		}
		if got, _ := lookupEnv(c.Env, "CRON_WORKER_NAME"); got != name {
			t.Errorf("launch %d: CRON_WORKER_NAME = %q", i, got)
		}
	}
	start := h.rec.find("Starting cron supervisor")[0].fields
	if names := start["workers"].([]string); len(names) != 31 || slices.Contains(names, "eventsub-reconciliation") ||
		start["mode"] != "normal" || start["restartDelayMs"] != int64(5000) {
		t.Fatalf("start log = %v", start)
	}
	h.cancel()
	if err := h.result(t); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyTheExactFalseValueDisablesAWorker(t *testing.T) {
	gated := testWorkers("a", "b")
	for i := range gated {
		gated[i].EnabledEnv = fmt.Sprintf("W%d_ENABLED", i)
	}
	for _, value := range []*string{nil, ptr("true"), ptr("False"), ptr("0"), ptr(""), ptr("false "), ptr("false")} {
		vars := core.MapVars{}
		if value != nil {
			vars["W0_ENABLED"], vars["W1_ENABLED"] = *value, *value
		}
		h, d := newHarness(gated, vars)
		h.run(Config{Once: true, RestartDelay: 5 * time.Second}, d)
		want := 2
		if value != nil && *value == "false" {
			want = 0
		}
		for range want {
			h.launcher.next(t).finish(ExitStatus{})
		}
		if err := h.result(t); err != nil || h.launcher.count() != want {
			t.Errorf("%v: launches %d, err %v", value, h.launcher.count(), err)
		}
	}
}

func ptr(s string) *string { return &s }

func TestAFailedChildRestartsAloneAfterTheDelay(t *testing.T) {
	h, d := newHarness(testWorkers("first", "sibling"), core.MapVars{})
	h.launcher.prepare = func(p *fakeProc) { p.exitOnTerm = true }
	h.run(Config{RestartDelay: 5 * time.Second}, d)
	first, sibling := h.launcher.next(t), h.launcher.next(t)
	first.finish(ExitStatus{Code: 1, Err: errors.New("wait failed")})
	h.clock.expectTimer(t, 5*time.Second)
	h.clock.Advance(4999 * time.Millisecond)
	if n := h.launcher.count(); n != 2 {
		t.Fatalf("restarted early: %d launches", n)
	}
	h.clock.Advance(time.Millisecond)
	again := h.launcher.next(t)
	if name := workerName(h.launcher.commands()[2]); name != "first" {
		t.Fatalf("restarted %q", name)
	}
	want := []metricRow{{"worker", "p_first.errors", 1, "error"}, {"cron_worker", "first.process_errors", 1, "error"},
		{"worker", "p_first.restarts", 1, "error"}, {"cron_worker", "first.restarts", 1, "error"}}
	if got := h.rec.metrics(); !slices.Equal(got, want) {
		t.Fatalf("metrics = %v", got)
	}
	exited := h.rec.find("Cron worker process exited")[0].fields
	if exited["code"] != 1 || exited["restarting"] != true || exited["name"] != "first" {
		t.Fatalf("exit log = %v", exited)
	}
	failed := h.rec.find("Cron worker process failed")[0].fields
	if failed["step"] != "process" || failed["code"] != "CRON_WORKER_PROCESS" {
		t.Fatalf("failure log = %v", failed)
	}
	if started := h.rec.waitLogs(t, "Started cron worker process", 3); started[2].fields["restartCount"] != 1 {
		t.Fatalf("restart log = %v", started[2].fields)
	}
	h.cancel()
	if err := h.result(t); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sibling.seen(), []os.Signal{syscall.SIGTERM}) || !slices.Equal(again.seen(), []os.Signal{syscall.SIGTERM}) ||
		len(first.seen()) != 0 {
		t.Fatalf("signals: first %v sibling %v again %v", first.seen(), sibling.seen(), again.seen())
	}
}

func TestStaleExitEventsAreFenced(t *testing.T) {
	current := &fakeProc{pid: 2, done: make(chan struct{})}
	rec := newRecorder()
	m := &manager{d: deps{log: rec, metrics: rec}, children: []*child{{worker: core.Worker{Name: "w"}, enabled: true, proc: current, gen: 2}}}
	m.onExit(exitEvent{idx: 0, gen: 1, status: ExitStatus{Code: 1}})
	if m.children[0].proc != current || len(rec.metrics()) != 0 || len(rec.find("Cron worker process exited")) != 0 {
		t.Fatal("an event from an earlier process changed the current one")
	}
}

func TestOnceAggregatesLaunchAndProcessFailuresWithoutRetry(t *testing.T) {
	h, d := newHarness(testWorkers("missing", "crashes", "fine"), core.MapVars{})
	h.launcher.fail = func(attempt int) error {
		if attempt == 1 {
			return &exec.Error{Name: "/app/cron", Err: &os.PathError{Op: "fork/exec", Path: "/app/cron", Err: syscall.ENOENT}}
		}
		return nil
	}
	h.run(Config{Once: true, RestartDelay: 5 * time.Second}, d)
	h.launcher.next(t).finish(ExitStatus{Code: 1, Err: errors.New("wait failed")})
	h.launcher.next(t).finish(ExitStatus{})
	err := h.result(t)
	if err == nil || !strings.Contains(err.Error(), "missing, crashes") || strings.Contains(err.Error(), "fine") {
		t.Fatalf("err = %v", err)
	}
	h.clock.Advance(50 * time.Second)
	if n := h.launcher.count(); n != 3 {
		t.Fatalf("launch attempts = %d", n)
	}
	for _, row := range h.rec.metrics() {
		if strings.HasSuffix(row.name, ".restarts") {
			t.Fatalf("once mode restarted: %v", row)
		}
	}
	codes := []any{}
	for _, row := range h.rec.find("Cron worker process failed") {
		codes = append(codes, row.fields["step"], row.fields["code"])
	}
	if !slices.Equal(codes, []any{"spawn", "ENOENT", "process", "CRON_WORKER_PROCESS"}) {
		t.Fatalf("failures = %v", codes)
	}
}

func TestLaunchFailureSelfHealsAtTheDelayInNormalMode(t *testing.T) {
	h, d := newHarness(testWorkers("a", "b"), core.MapVars{})
	h.launcher.prepare = func(p *fakeProc) { p.exitOnTerm = true }
	h.launcher.fail = func(attempt int) error {
		if attempt == 1 {
			return syscall.EAGAIN
		}
		return nil
	}
	h.run(Config{RestartDelay: 2 * time.Second}, d)
	h.launcher.next(t)
	h.clock.expectTimer(t, 2*time.Second)
	h.clock.Advance(1999 * time.Millisecond)
	if n := h.launcher.count(); n != 2 {
		t.Fatalf("attempts = %d", n)
	}
	h.clock.Advance(time.Millisecond)
	h.launcher.next(t)
	if name := workerName(h.launcher.commands()[2]); name != "a" {
		t.Fatalf("retried %q", name)
	}
	h.cancel()
	if err := h.result(t); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownCancelsRestartsAndSharesOneGraceBeforeSIGKILL(t *testing.T) {
	if ShutdownGrace != 25*time.Second {
		t.Fatalf("shared shutdown grace = %v", ShutdownGrace)
	}
	h, d := newHarness(testWorkers("a", "b", "c"), core.MapVars{})
	h.run(Config{RestartDelay: 5 * time.Second}, d)
	a, b, c := h.launcher.next(t), h.launcher.next(t), h.launcher.next(t)
	c.exitOnTerm = true
	a.finish(ExitStatus{Code: 1})
	h.clock.expectTimer(t, 5*time.Second)
	h.cancel()
	h.clock.expectTimer(t, ShutdownGrace)
	h.clock.Advance(ShutdownGrace - time.Millisecond)
	h.running(t)
	if !slices.Equal(b.seen(), []os.Signal{syscall.SIGTERM}) || !slices.Equal(c.seen(), []os.Signal{syscall.SIGTERM}) {
		t.Fatalf("signals before the deadline: b %v c %v", b.seen(), c.seen())
	}
	h.clock.Advance(time.Millisecond)
	if err := h.result(t); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.seen(), []os.Signal{syscall.SIGTERM, syscall.SIGKILL}) || len(c.seen()) != 1 || len(a.seen()) != 0 {
		t.Fatalf("signals: a %v b %v c %v", a.seen(), b.seen(), c.seen())
	}
	h.clock.Advance(time.Minute)
	if n := h.launcher.count(); n != 3 {
		t.Fatalf("a restart survived shutdown: %d launches", n)
	}
	if killed := h.rec.find("Cron workers did not stop in time; killing")[0].fields; !slices.Equal(killed["workers"].([]string), []string{"b"}) {
		t.Fatalf("kill log = %v", killed)
	}
}

func TestShutdownObservesCompletedProcessesBeforeWatcherDelivery(t *testing.T) {
	// Withhold watcher events and fire both deadlines immediately. Done still
	// records exactly which children have exited at each shutdown boundary.
	h, d := newHarness(testWorkers("finished", "graceful", "slow"), core.MapVars{})
	d.grace, d.killWait = 0, 0
	m := &manager{d: d, stop: make(chan struct{})}
	finished := &fakeProc{done: make(chan struct{})}
	graceful := &fakeProc{done: make(chan struct{}), exitOnTerm: true}
	slow := &fakeProc{done: make(chan struct{})}
	for i, p := range []*fakeProc{finished, graceful, slow} {
		m.children = append(m.children, &child{worker: d.workers[i], enabled: true, proc: p})
	}
	finished.finish(ExitStatus{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.shutdown(ctx)
	if len(finished.seen()) != 0 || !slices.Equal(graceful.seen(), []os.Signal{syscall.SIGTERM}) ||
		!slices.Equal(slow.seen(), []os.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
		t.Fatalf("signals: finished %v graceful %v slow %v", finished.seen(), graceful.seen(), slow.seen())
	}
	if !m.idle() || len(h.rec.find("Cron worker process exited")) != 3 || len(h.rec.metrics()) != 0 {
		t.Fatal("shutdown must account for each exit exactly once without restarting")
	}
}

func TestShutdownIsBoundedWhenAChildSurvivesSIGKILL(t *testing.T) {
	h, d := newHarness(testWorkers("stuck"), core.MapVars{})
	h.launcher.prepare = func(p *fakeProc) { p.ignoreKill = true }
	h.run(Config{Once: true, RestartDelay: 5 * time.Second}, d)
	stuck := h.launcher.next(t)
	h.cancel()
	h.clock.expectTimer(t, ShutdownGrace)
	h.clock.Advance(ShutdownGrace)
	h.clock.expectTimer(t, KillWait)
	h.clock.Advance(KillWait)
	if err := h.result(t); err == nil || !strings.Contains(err.Error(), "stuck") {
		t.Fatalf("an interrupted once run reported %v", err)
	}
	if len(h.rec.find("Cron workers did not exit after SIGKILL")) != 1 ||
		!slices.Equal(stuck.seen(), []os.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
		t.Fatalf("signals %v", stuck.seen())
	}
}

func TestInterruptedOnceRunFailsOnlyForWorkersThatDidNotFinish(t *testing.T) {
	h, d := newHarness(testWorkers("graceful", "slow"), core.MapVars{})
	h.run(Config{Once: true, RestartDelay: 5 * time.Second}, d)
	graceful, _ := h.launcher.next(t), h.launcher.next(t)
	graceful.exitOnTerm = true
	h.cancel()
	h.clock.expectTimer(t, ShutdownGrace)
	h.clock.Advance(ShutdownGrace)
	err := h.result(t)
	if err == nil || !strings.HasSuffix(err.Error(), ": slow") {
		t.Fatalf("err = %v", err)
	}
}

func TestDryRunEndsAfterOneRoundAndNeverSpins(t *testing.T) {
	h, d := newHarness(testWorkers("a", "b"), core.MapVars{})
	h.run(Config{DryRun: true, RestartDelay: time.Second}, d)
	h.launcher.next(t).finish(ExitStatus{})
	h.launcher.next(t).finish(ExitStatus{})
	if err := h.result(t); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.launcher.commands() {
		if !slices.Equal(c.Args[1:], []string{"--dry-run"}) {
			t.Fatalf("args = %v", c.Args)
		}
	}
	if len(h.rec.metrics()) != 0 || len(h.clock.armed) != 0 {
		t.Fatal("a dry run armed a restart")
	}

	failing, d := newHarness(testWorkers("bad"), core.MapVars{})
	failing.run(Config{DryRun: true, RestartDelay: time.Second}, d)
	failing.launcher.next(t).finish(ExitStatus{Code: 3})
	if err := failing.result(t); err == nil {
		t.Fatal("a failed dry run reported success")
	}
}

func TestNothingStartsWhenAlreadyCancelled(t *testing.T) {
	_, d := newHarness(testWorkers("a"), core.MapVars{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	launcher := d.launch
	d.launch = func(c Command) (Process, error) { t.Fatal("launched after cancel"); return launcher(c) }
	if err := supervise(ctx, Config{RestartDelay: time.Second}, d); err != nil {
		t.Fatalf("normal mode: %v", err)
	}
	if err := supervise(ctx, Config{Once: true, RestartDelay: time.Second}, d); err == nil {
		t.Fatal("an interrupted once run reported success")
	}
}
