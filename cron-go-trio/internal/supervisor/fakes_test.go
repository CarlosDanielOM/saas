package supervisor

import (
	"context"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"dimacron/internal/core"
)

const realWait = 5 * time.Second

// fakeClock fires timers only when the test advances it. Every After call is
// also reported on armed so a test can wait until the code has armed a timer.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
	armed  chan time.Duration
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(1_800_000_000, 0), armed: make(chan time.Duration, 4096)}
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, fakeTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	c.armed <- d
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-c.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	keep := c.timers[:0]
	for _, t := range c.timers {
		if t.at.After(c.now) {
			keep = append(keep, t)
		} else {
			t.ch <- c.now
		}
	}
	c.timers = keep
}

// expectTimer waits until the code arms a timer of exactly d.
func (c *fakeClock) expectTimer(t *testing.T, d time.Duration) {
	t.Helper()
	deadline := time.After(realWait)
	for {
		select {
		case got := <-c.armed:
			if got == d {
				return
			}
		case <-deadline:
			t.Fatalf("no %v timer was armed", d)
		}
	}
}

type fakeProc struct {
	pid        int
	mu         sync.Mutex
	signals    []os.Signal
	done       chan struct{}
	once       sync.Once
	status     ExitStatus
	exitOnTerm bool
	ignoreKill bool
}

func (p *fakeProc) Pid() int              { return p.pid }
func (p *fakeProc) Done() <-chan struct{} { return p.done }
func (p *fakeProc) Exit() ExitStatus      { <-p.done; return p.status }

func (p *fakeProc) Signal(sig os.Signal) error {
	p.mu.Lock()
	p.signals = append(p.signals, sig)
	term, kill := p.exitOnTerm, !p.ignoreKill
	p.mu.Unlock()
	select {
	case <-p.done:
		return os.ErrProcessDone
	default:
	}
	switch {
	case sig == syscall.SIGKILL && kill:
		p.finish(ExitStatus{Code: 1, Signal: "SIGKILL"})
	case sig == syscall.SIGTERM && term:
		p.finish(ExitStatus{})
	}
	return nil
}

func (p *fakeProc) finish(s ExitStatus) { p.once.Do(func() { p.status = s; close(p.done) }) }

func (p *fakeProc) seen() []os.Signal {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.signals)
}

type fakeLauncher struct {
	mu       sync.Mutex
	attempts []Command
	procs    []*fakeProc
	fail     func(attempt int) error
	prepare  func(*fakeProc)
	launched chan *fakeProc
}

func newFakeLauncher() *fakeLauncher { return &fakeLauncher{launched: make(chan *fakeProc, 4096)} }

func (l *fakeLauncher) launch(c Command) (Process, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts = append(l.attempts, c)
	if l.fail != nil {
		if err := l.fail(len(l.attempts)); err != nil {
			return nil, err
		}
	}
	p := &fakeProc{pid: 1000 + len(l.procs), done: make(chan struct{})}
	if l.prepare != nil {
		l.prepare(p)
	}
	l.procs = append(l.procs, p)
	l.launched <- p
	return p, nil
}

func (l *fakeLauncher) count() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.attempts) }

func (l *fakeLauncher) commands() []Command {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.attempts)
}

// next waits for the next started process.
func (l *fakeLauncher) next(t *testing.T) *fakeProc {
	t.Helper()
	select {
	case p := <-l.launched:
		return p
	case <-time.After(realWait):
		t.Fatal("no process was started")
		return nil
	}
}

type logRow struct {
	level, message string
	fields         core.Fields
}

type metricRow struct {
	kind, name string
	value      float64
	outcome    string
}

// recorder is the fake logger and metrics sink.
type recorder struct {
	mu       sync.Mutex
	logs     []logRow
	observed []metricRow
}

func newRecorder() *recorder { return &recorder{} }

func (r *recorder) add(level, message string, fields core.Fields) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, logRow{level, message, fields})
}

func (r *recorder) Info(m string, f core.Fields)  { r.add("info", m, f) }
func (r *recorder) Warn(m string, f core.Fields)  { r.add("warn", m, f) }
func (r *recorder) Error(m string, f core.Fields) { r.add("error", m, f) }
func (r *recorder) Observe(kind, name string, value float64, outcome string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observed = append(r.observed, metricRow{kind, name, value, outcome})
}
func (r *recorder) Flush(context.Context) error { return nil }

func (r *recorder) metrics() []metricRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.observed)
}

func (r *recorder) find(message string) []logRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []logRow
	for _, row := range r.logs {
		if row.message == message {
			out = append(out, row)
		}
	}
	return out
}

// waitLogs waits until message has been logged at least n times.
func (r *recorder) waitLogs(t *testing.T, message string, n int) []logRow {
	t.Helper()
	deadline := time.Now().Add(realWait)
	for {
		if rows := r.find(message); len(rows) >= n {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q was logged fewer than %d times", message, n)
		}
		time.Sleep(time.Millisecond)
	}
}

type harness struct {
	clock    *fakeClock
	launcher *fakeLauncher
	rec      *recorder
	cancel   context.CancelFunc
	done     chan error
}

func testWorkers(names ...string) []core.Worker {
	var out []core.Worker
	for _, name := range names {
		out = append(out, core.Worker{Name: name, Prefix: "p_" + name, Run: func(context.Context, *core.Env) error { return nil }})
	}
	return out
}

func newHarness(workers []core.Worker, vars core.MapVars) (*harness, deps) {
	h := &harness{clock: newFakeClock(), launcher: newFakeLauncher(), rec: newRecorder(), done: make(chan error, 1)}
	return h, deps{workers: workers, vars: vars, launch: h.launcher.launch, executable: "/app/cron",
		environ: []string{"PATH=/bin", "GROWTH_HMAC_KEY=producer"}, clock: h.clock, log: h.rec, metrics: h.rec,
		grace: ShutdownGrace, killWait: KillWait}
}

func (h *harness) run(cfg Config, d deps) {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- supervise(ctx, cfg, d) }()
}

func (h *harness) result(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.done:
		h.cancel()
		return err
	case <-time.After(realWait):
		t.Fatal("supervisor did not return")
		return nil
	}
}

func (h *harness) running(t *testing.T) {
	t.Helper()
	select {
	case err := <-h.done:
		t.Fatalf("supervisor returned early: %v", err)
	default:
	}
}
