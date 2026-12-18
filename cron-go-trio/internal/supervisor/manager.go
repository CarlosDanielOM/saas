package supervisor

import (
	"context"
	"strings"
	"syscall"
	"time"

	"dimacron/internal/core"
)

// deps are the supervisor's injected services; tests replace every one.
type deps struct {
	workers    []core.Worker
	vars       core.Vars
	launch     Launcher
	executable string
	environ    []string
	clock      core.Clock
	log        core.Logger
	metrics    core.Metrics
	grace      time.Duration
	killWait   time.Duration
}

type child struct {
	worker   core.Worker
	enabled  bool
	proc     Process
	gen      int  // fences events from a previous process of this worker
	restarts int  // TS restartCount
	pending  bool // a restart timer is armed
	exit     *int // last exit code; nil while running or before the first run
}

type exitEvent struct {
	idx, gen int
	status   ExitStatus
}

// manager is owned by the single goroutine running supervise; watcher and
// timer goroutines only send events to it.
type manager struct {
	cfg      Config
	d        deps
	children []*child
	exits    chan exitEvent
	restarts chan int
	stop     chan struct{} // closed on shutdown: disarms restart timers
	quit     chan struct{} // closed when supervise returns: releases senders
	stopping bool
}

func supervise(ctx context.Context, cfg Config, d deps) error {
	m := &manager{cfg: cfg, d: d, exits: make(chan exitEvent), restarts: make(chan int),
		stop: make(chan struct{}), quit: make(chan struct{})}
	defer close(m.quit)
	var enabled []string
	for _, w := range d.workers {
		c := &child{worker: w, enabled: isEnabled(d.vars, w)}
		m.children = append(m.children, c)
		if c.enabled {
			enabled = append(enabled, w.Name)
		}
	}
	mode := "normal"
	if cfg.Once {
		mode = "once"
	}
	d.log.Info("Starting cron supervisor", core.Fields{"worker": "cron_supervisor",
		"restartDelayMs": cfg.RestartDelay.Milliseconds(), "workers": enabled, "mode": mode, "dryRun": cfg.DryRun})
	if ctx.Err() != nil {
		m.stopping = true
		return m.result()
	}
	for i, c := range m.children {
		if c.enabled {
			m.start(i)
		} else {
			d.log.Info("Cron worker disabled; not starting", core.Fields{"worker": "cron_supervisor",
				"name": c.worker.Name, "enabledEnv": c.worker.EnabledEnv})
		}
	}
	for {
		if cfg.singleRun() && m.idle() {
			return m.result()
		}
		select {
		case <-ctx.Done():
			m.shutdown(ctx)
			return m.result()
		case e := <-m.exits:
			m.onExit(e)
		case i := <-m.restarts:
			m.children[i].pending = false
			// Cancellation and an expired restart can both be ready.
			if ctx.Err() == nil {
				m.start(i)
			}
		}
	}
}

// isEnabled disables a gated worker only for the exact value "false".
func isEnabled(vars core.Vars, w core.Worker) bool {
	if w.EnabledEnv == "" {
		return true
	}
	v, ok := vars.Lookup(w.EnabledEnv)
	return !ok || v != "false"
}

func (m *manager) start(i int) {
	c := m.children[i]
	if m.stopping || c.proc != nil {
		return
	}
	p, err := m.d.launch(buildCommand(m.d.executable, m.d.environ, c.worker, m.cfg))
	if err != nil {
		code := 1
		c.exit = &code
		m.workerError(c, "spawn", err)
		m.scheduleRestart(i)
		return
	}
	c.gen++
	c.proc, c.exit = p, nil
	m.d.log.Info("Started cron worker process", core.Fields{"worker": "cron_supervisor", "name": c.worker.Name,
		"pid": p.Pid(), "restartCount": c.restarts})
	go func(gen int) {
		select {
		case <-p.Done():
			select {
			case m.exits <- exitEvent{idx: i, gen: gen, status: p.Exit()}:
			case <-m.quit:
			}
		case <-m.quit:
		}
	}(c.gen)
}

func (m *manager) onExit(e exitEvent) {
	c := m.children[e.idx]
	if e.gen != c.gen || c.proc == nil {
		return
	}
	c.proc = nil
	code := e.status.Code
	if e.status.Err != nil {
		m.workerError(c, "process", e.status.Err)
		code = 1
	}
	c.exit = &code
	fields := core.Fields{"worker": "cron_supervisor", "name": c.worker.Name, "code": code,
		"restarting": !m.stopping && !m.cfg.singleRun()}
	if e.status.Signal != "" {
		fields["signal"] = e.status.Signal
	}
	m.d.log.Warn("Cron worker process exited", fields)
	m.scheduleRestart(e.idx)
}

// scheduleRestart arms one timer per child at the fixed restart delay; a
// child already waiting keeps its timer, and siblings are never touched.
func (m *manager) scheduleRestart(i int) {
	c := m.children[i]
	if m.stopping || m.cfg.singleRun() || c.pending {
		return
	}
	c.restarts++
	c.pending = true
	m.d.metrics.Observe("worker", c.worker.Prefix+".restarts", 1, "error")
	m.d.metrics.Observe("cron_worker", c.worker.Name+".restarts", 1, "error")
	after := m.d.clock.After(m.cfg.RestartDelay)
	go func() {
		select {
		case <-after:
			select {
			case m.restarts <- i:
			case <-m.quit:
			}
		case <-m.stop:
		}
	}()
}

func (m *manager) workerError(c *child, step string, err error) {
	m.d.metrics.Observe("worker", c.worker.Prefix+".errors", 1, "error")
	m.d.metrics.Observe("cron_worker", c.worker.Name+".process_errors", 1, "error")
	m.d.log.Error("Cron worker process failed", core.Fields{"worker": "cron_supervisor", "name": c.worker.Name,
		"step": step, "code": errorCode(err)})
}

// shutdown cancels pending restarts, sends SIGTERM to every child, shares one
// grace period across them, then SIGKILLs whatever is left and waits a bounded
// time for it to be reaped, so a stalled child can never hold the supervisor.
func (m *manager) shutdown(ctx context.Context) {
	m.stopping = true
	close(m.stop)
	m.collectExited()
	m.d.log.Info("Shutting down cron supervisor", core.Fields{"worker": "cron_supervisor",
		"reason": context.Cause(ctx).Error(), "workers": m.running()})
	m.signalAll(syscall.SIGTERM)
	if m.drain(m.d.clock.After(m.d.grace)) {
		return
	}
	m.d.log.Warn("Cron workers did not stop in time; killing", core.Fields{"worker": "cron_supervisor",
		"workers": m.running(), "graceMs": m.d.grace.Milliseconds()})
	m.signalAll(syscall.SIGKILL)
	if !m.drain(m.d.clock.After(m.d.killWait)) {
		m.d.log.Error("Cron workers did not exit after SIGKILL", core.Fields{"worker": "cron_supervisor",
			"workers": m.running()})
	}
}

// A process can be reaped before its watcher delivers the exit event. Check
// Done at shutdown boundaries so only live children count toward escalation.
// onExit ignores a later duplicate from the watcher.
func (m *manager) collectExited() {
	for i, c := range m.children {
		if c.proc == nil {
			continue
		}
		select {
		case <-c.proc.Done():
			m.onExit(exitEvent{idx: i, gen: c.gen, status: c.proc.Exit()})
		default:
		}
	}
}

func (m *manager) signalAll(sig syscall.Signal) {
	for _, c := range m.children {
		if c.proc != nil {
			_ = c.proc.Signal(sig) // a child that already ended reports ErrProcessDone
		}
	}
}

// drain handles exits until no child runs (true) or the deadline passes.
func (m *manager) drain(deadline <-chan time.Time) bool {
	for len(m.running()) > 0 {
		select {
		case e := <-m.exits:
			m.onExit(e)
		case <-deadline:
			m.collectExited()
			return len(m.running()) == 0
		}
	}
	return true
}

func (m *manager) running() []string {
	var names []string
	for _, c := range m.children {
		if c.proc != nil {
			names = append(names, c.worker.Name)
		}
	}
	return names
}

func (m *manager) idle() bool {
	for _, c := range m.children {
		if c.proc != nil || c.pending {
			return false
		}
	}
	return true
}

// result aggregates a single run: every enabled worker must have ended with 0.
// A long-running supervisor that was asked to stop returns nil.
func (m *manager) result() error {
	if !m.cfg.singleRun() {
		return nil
	}
	var failed []string
	for _, c := range m.children {
		if c.enabled && (c.exit == nil || *c.exit != 0) {
			failed = append(failed, c.worker.Name)
		}
	}
	if len(failed) > 0 {
		return errorf("workers did not finish cleanly: %s", strings.Join(failed, ", "))
	}
	return nil
}
