package domainevents

import (
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeChild struct {
	mu        sync.Mutex
	signals   []string
	onMessage func(ChildMessage)
	onError   func(error)
	onExit    func(ChildExit)
	callbacks []func(error)
	sendPanic bool
}

func newFakeChild() *fakeChild { return &fakeChild{} }

func (c *fakeChild) SendWake(callback func(error)) bool {
	c.mu.Lock()
	sendPanic := c.sendPanic
	if !sendPanic {
		c.callbacks = append(c.callbacks, callback)
	}
	c.mu.Unlock()
	if sendPanic {
		panic("IPC disconnected")
	}
	return false
}

func (c *fakeChild) Kill(signal string) bool {
	c.mu.Lock()
	c.signals = append(c.signals, signal)
	c.mu.Unlock()
	return true
}

func (c *fakeChild) OnMessage(handler func(ChildMessage)) {
	c.mu.Lock()
	c.onMessage = handler
	c.mu.Unlock()
}

func (c *fakeChild) OnError(handler func(error)) {
	c.mu.Lock()
	c.onError = handler
	c.mu.Unlock()
}

func (c *fakeChild) OnExit(handler func(ChildExit)) {
	c.mu.Lock()
	c.onExit = handler
	c.mu.Unlock()
}

func (c *fakeChild) message(message ChildMessage) {
	c.mu.Lock()
	handler := c.onMessage
	c.mu.Unlock()
	if handler != nil {
		handler(message)
	}
}

func (c *fakeChild) emitError(err error) {
	c.mu.Lock()
	handler := c.onError
	c.mu.Unlock()
	if handler != nil {
		handler(err)
	}
}

func (c *fakeChild) exit(exit ChildExit) {
	c.mu.Lock()
	handler := c.onExit
	c.mu.Unlock()
	if handler != nil {
		handler(exit)
	}
}

func (c *fakeChild) signalList() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.signals...)
}

func (c *fakeChild) callbackList() []func(error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]func(error){}, c.callbacks...)
}

type reportRecord struct {
	consumer string
	reason   string
	details  ExecutionReport
}

type supervisorHarness struct {
	supervisor *ExecutionSupervisor
	children   map[string][]*fakeChild
	now        int64
	reports    []reportRecord
}

func testExecutionConfig() ExecutionConfig {
	return ExecutionConfig{
		ExecutionTimeout: 1000 * time.Millisecond,
		OperationTimeout: 5000 * time.Millisecond,
		LeaseSafety:      100 * time.Millisecond,
		ShutdownGrace:    200 * time.Millisecond,
		RestartDelay:     100 * time.Millisecond,
	}
}

func newSupervisorHarness(t *testing.T, ids []string, once bool) *supervisorHarness {
	t.Helper()
	harness := &supervisorHarness{children: map[string][]*fakeChild{}}
	spawn := func(consumer string) (DomainEventChild, error) {
		child := newFakeChild()
		harness.children[consumer] = append(harness.children[consumer], child)
		return child, nil
	}
	supervisor, err := NewExecutionSupervisor(ids, testExecutionConfig(), spawn, once,
		func() int64 { return harness.now },
		func(consumer, reason string, details ExecutionReport) {
			harness.reports = append(harness.reports, reportRecord{consumer: consumer, reason: reason, details: details})
		})
	if err != nil {
		t.Fatalf("NewExecutionSupervisor error: %v", err)
	}
	harness.supervisor = supervisor
	supervisor.Tick()
	return harness
}

func (h *supervisorHarness) child(consumer string) *fakeChild {
	children := h.children[consumer]
	if len(children) == 0 {
		return nil
	}
	return children[len(children)-1]
}

func (h *supervisorHarness) at(ms int64) {
	h.now = ms
	h.supervisor.Tick()
}

func int64Pointer(value int64) *int64 { return &value }

func TestSupervisorStuckHandlerKilledIndependentlyAndRestartDelayed(t *testing.T) {
	h := newSupervisorHarness(t, []string{"blocked", "healthy"}, false)
	blocked := h.child("blocked")
	healthy := h.child("healthy")
	lease := ExecutionLease{EventKey: "event", LeaseToken: "token", LockedUntil: int64Pointer(5000)}
	blocked.message(ChildMessage{Type: "claimed", Lease: &lease})
	healthy.message(ChildMessage{Type: "claimed", Lease: &lease})
	h.at(900)
	renewed := lease
	renewed.LockedUntil = int64Pointer(9000)
	blocked.message(ChildMessage{Type: "renewed", Lease: &renewed})
	healthy.message(ChildMessage{Type: "finished"})
	h.at(1000)
	if got := strings.Join(blocked.signalList(), ","); got != "SIGKILL" {
		t.Fatalf("blocked signals = %q", got)
	}
	if got := healthy.signalList(); len(got) != 0 {
		t.Fatalf("healthy signals = %v", got)
	}
	h.at(2000)
	if len(h.children["blocked"]) != 1 {
		t.Fatalf("blocked replaced before exit: %d", len(h.children["blocked"]))
	}
	blocked.exit(ChildExit{Code: -1, Signal: "SIGKILL"})
	h.at(2099)
	if len(h.children["blocked"]) != 1 {
		t.Fatal("blocked replaced before restart delay")
	}
	h.at(2100)
	if len(h.children["blocked"]) != 2 {
		t.Fatalf("blocked not restarted: %d", len(h.children["blocked"]))
	}
	if len(h.children["healthy"]) != 1 {
		t.Fatal("healthy process was replaced")
	}
	blocked.exit(ChildExit{Code: -1})
	blocked.emitError(assertError("late child error"))
	blocked.message(ChildMessage{Type: "finished"})
	if got := h.child("blocked").signalList(); len(got) != 0 {
		t.Fatalf("old lifecycle affected replacement: %v", got)
	}
}

type assertError string

func (e assertError) Error() string { return string(e) }

func TestSupervisorRenewalDeadlineAndLateLifecycle(t *testing.T) {
	h := newSupervisorHarness(t, []string{"consumer"}, false)
	child := h.child("consumer")
	child.message(ChildMessage{Type: "claimed", Lease: &ExecutionLease{
		EventKey: "event", LeaseToken: "token", LockedUntil: int64Pointer(500),
	}})
	h.at(399)
	if len(child.signalList()) != 0 {
		t.Fatal("killed before lease safety deadline")
	}
	h.at(400)
	if got := strings.Join(child.signalList(), ","); got != "SIGKILL" {
		t.Fatalf("hang renewal signals = %q", got)
	}

	h = newSupervisorHarness(t, []string{"consumer2"}, false)
	child = h.child("consumer2")
	lease := ExecutionLease{EventKey: "event", LeaseToken: "token", LockedUntil: int64Pointer(500)}
	child.message(ChildMessage{Type: "claimed", Lease: &lease})
	h.now = 450
	renewed := ExecutionLease{EventKey: "event", LeaseToken: "token", LockedUntil: int64Pointer(5000)}
	child.message(ChildMessage{Type: "renewed", Lease: &renewed})
	if got := strings.Join(child.signalList(), ","); got != "SIGKILL" {
		t.Fatalf("late renewal signals = %q", got)
	}
}

func TestSupervisorWatchdogReportAndInvalidLease(t *testing.T) {
	h := newSupervisorHarness(t, []string{"consumer"}, false)
	child := h.child("consumer")
	lease := ExecutionLease{EventKey: "event", LeaseToken: "secret-token", LockedUntil: int64Pointer(500)}
	child.message(ChildMessage{Type: "claimed", Lease: &lease})
	h.now = 200
	renewed := lease
	renewed.LockedUntil = int64Pointer(700)
	child.message(ChildMessage{Type: "renewed", Lease: &renewed})
	h.at(600)
	if len(h.reports) != 1 {
		t.Fatalf("reports = %#v", h.reports)
	}
	report := h.reports[0]
	if report.consumer != "consumer" || report.reason != "Execution, lease, or shutdown watchdog expired" ||
		report.details.EventKey != "event" || report.details.LeaseExpiresAt == nil || *report.details.LeaseExpiresAt != 700 ||
		report.details.DurationMs == nil || *report.details.DurationMs != 600 {
		t.Fatalf("report = %#v", report)
	}
	if strings.Contains(report.details.EventKey, "secret-token") {
		t.Fatal("report leaked lease token")
	}
	if got := strings.Join(child.signalList(), ","); got != "SIGKILL" {
		t.Fatalf("signals = %q", got)
	}

	h = newSupervisorHarness(t, []string{"invalid"}, false)
	child = h.child("invalid")
	child.message(ChildMessage{Type: "claimed"})
	if got := strings.Join(child.signalList(), ","); got != "SIGKILL" {
		t.Fatalf("invalid claimed signals = %q", got)
	}
	if h.reports[0].reason != "Invalid or overlapping execution lease" {
		t.Fatalf("invalid reason = %q", h.reports[0].reason)
	}
}

func TestSupervisorStartupWatchdogAndShutdownEscalation(t *testing.T) {
	h := newSupervisorHarness(t, []string{"consumer"}, false)
	h.at(5000)
	if got := strings.Join(h.child("consumer").signalList(), ","); got != "SIGKILL" {
		t.Fatalf("startup watchdog signals = %q", got)
	}

	h = newSupervisorHarness(t, []string{"blocked", "healthy"}, false)
	blocked := h.child("blocked")
	healthy := h.child("healthy")
	stopped := h.supervisor.Stop()
	if got := strings.Join(blocked.signalList(), ","); got != "SIGTERM" {
		t.Fatalf("blocked stop signals = %q", got)
	}
	if got := strings.Join(healthy.signalList(), ","); got != "SIGTERM" {
		t.Fatalf("healthy stop signals = %q", got)
	}
	healthy.exit(ChildExit{Code: 0})
	select {
	case <-stopped:
		t.Fatal("stopped resolved before blocked exit")
	default:
	}
	h.at(200)
	if got := strings.Join(blocked.signalList(), ","); got != "SIGTERM,SIGKILL" {
		t.Fatalf("blocked escalation signals = %q", got)
	}
	select {
	case <-stopped:
		t.Fatal("stopped resolved before blocked SIGKILL exit")
	default:
	}
	blocked.exit(ChildExit{Code: -1, Signal: "SIGKILL"})
	select {
	case <-stopped:
	default:
		t.Fatal("stopped did not resolve after all exits")
	}
	h.at(10000)
	if len(h.children["blocked"]) != 1 {
		t.Fatal("child restarted after shutdown")
	}
}

func TestSupervisorOnceSuccessFailureAndSpawnErrors(t *testing.T) {
	h := newSupervisorHarness(t, []string{"blocked", "healthy"}, true)
	drained := h.supervisor.WaitForDrain()
	healthy := h.child("healthy")
	blocked := h.child("blocked")
	healthy.message(ChildMessage{Type: "drained"})
	healthy.exit(ChildExit{Code: 0})
	select {
	case <-drained:
		t.Fatal("drained before every child exited")
	default:
	}
	blocked.message(ChildMessage{Type: "drained"})
	blocked.exit(ChildExit{Code: 0})
	if success := <-drained; !success {
		t.Fatal("once drain reported failure")
	}

	h = newSupervisorHarness(t, []string{"consumer"}, true)
	child := h.child("consumer")
	child.exit(ChildExit{Code: 1})
	if success := <-h.supervisor.WaitForDrain(); success {
		t.Fatal("crashed consumer reported once success")
	}
	h.at(10000)
	if len(h.children["consumer"]) != 1 {
		t.Fatal("once child restarted after exit")
	}

	if _, err := NewExecutionSupervisor([]string{"duplicate", "duplicate"}, testExecutionConfig(), nil, false, nil, nil); err == nil || !strings.Contains(err.Error(), "Duplicate") {
		t.Fatalf("duplicate IDs err = %v", err)
	}
	broken, err := NewExecutionSupervisor([]string{"consumer"}, testExecutionConfig(),
		func(string) (DomainEventChild, error) { return nil, assertError("spawn failed") }, true,
		func() int64 { return 0 },
		func(consumer, reason string, _ ExecutionReport) {
			if consumer != "consumer" || reason != "Unable to fork consumer" {
				t.Fatalf("fork report = %s %s", consumer, reason)
			}
		})
	if err != nil {
		t.Fatalf("broken supervisor error: %v", err)
	}
	broken.Tick()
	if success := <-broken.WaitForDrain(); success {
		t.Fatal("spawn failure reported success")
	}
}

func TestSupervisorWakeCoalescesAndSpawningErrorsAreBounded(t *testing.T) {
	h := newSupervisorHarness(t, []string{"consumer"}, false)
	child := h.child("consumer")
	for i := 0; i < 10_000; i++ {
		h.supervisor.Wake()
	}
	callbacks := child.callbackList()
	if len(callbacks) != 1 {
		t.Fatalf("callbacks = %d, want 1", len(callbacks))
	}
	callbacks[0](nil)
	callbacks = child.callbackList()
	if len(callbacks) != 2 {
		t.Fatalf("coalesced follow-up callbacks = %d, want 2", len(callbacks))
	}
	callbacks[1](assertError("IPC disconnected"))
	h.supervisor.Wake()
	callbacks = child.callbackList()
	if len(callbacks) != 3 {
		t.Fatalf("post-error callback count = %d, want 3", len(callbacks))
	}
	h.supervisor.KillAll()
	if got := strings.Join(child.signalList(), ","); got != "SIGKILL" {
		t.Fatalf("killAll signals = %q", got)
	}
	h.supervisor.Wake()
	if len(child.callbackList()) != 3 {
		t.Fatal("stopping supervisor sent another wake")
	}

	h = newSupervisorHarness(t, []string{"panics"}, false)
	panicking := h.child("panics")
	panicking.mu.Lock()
	panicking.sendPanic = true
	panicking.mu.Unlock()
	h.supervisor.Wake()
	h.at(4999)
	if got := panicking.signalList(); len(got) != 0 {
		t.Fatalf("panic wake killed early: %v", got)
	}
	h.at(5000)
	if got := strings.Join(panicking.signalList(), ","); got != "SIGKILL" {
		t.Fatalf("watchdog signals after failed wake = %q", got)
	}
}
