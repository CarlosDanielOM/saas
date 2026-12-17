package ast

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type testLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *testLog) add(level, msg string) {
	l.mu.Lock()
	l.lines = append(l.lines, level+": "+msg)
	l.mu.Unlock()
}
func (l *testLog) Info(m string, _ map[string]any)  { l.add("info", m) }
func (l *testLog) Warn(m string, _ map[string]any)  { l.add("warn", m) }
func (l *testLog) Error(m string, _ map[string]any) { l.add("error", m) }
func (l *testLog) has(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, substr) {
			return true
		}
	}
	return false
}

type fixedClock struct{ t time.Time }

func (c *fixedClock) Now() time.Time                                   { return c.t }
func (c *fixedClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }
func (c *fixedClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.t
	return ch
}

type recordingTimers struct {
	seconds []float64
	bodies  []*Node
	ctxs    []*ExecutionContext
	err     error
}

func (r *recordingTimers) ScheduleTimer(_ context.Context, seconds float64, body *Node, ec *ExecutionContext) error {
	if r.err != nil {
		return r.err
	}
	r.seconds = append(r.seconds, seconds)
	r.bodies = append(r.bodies, body)
	r.ctxs = append(r.ctxs, ec)
	return nil
}

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	reg := NewRegistry()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(reg.Register("say", func(c *Call) (Value, error) { return c.Joined(" "), nil }, nil))
	must(reg.Register("noop", func(*Call) (Value, error) { return "", nil }, nil))
	must(reg.Register("break", func(c *Call) (Value, error) { c.Exec.LoopExit = LoopBreak; return "", nil }, nil))
	must(reg.Register("continue", func(c *Call) (Value, error) { c.Exec.LoopExit = LoopContinue; return "", nil }, nil))
	must(reg.Register("count", func(c *Call) (Value, error) {
		inc := c.Arg(0)
		if inc == "" {
			inc = c.Exec.Argument
		}
		n, _ := parseIntPrefix(strings.ReplaceAll(inc, "+", ""))
		c.Exec.Count += float64(n)
		c.Exec.CountModified = true
		return FormatNumber(c.Exec.Count), nil
	}, nil))
	return reg
}

type testEngine struct {
	*Engine
	cache  *MemoryCache
	timers *recordingTimers
	log    *testLog
}

func newTestEngine(t *testing.T, opts Options) testEngine {
	t.Helper()
	if opts.Functions == nil {
		opts.Functions = testRegistry(t)
	}
	cache := NewMemoryCache(nil)
	if opts.Cache == nil {
		opts.Cache = cache
	}
	timers := &recordingTimers{}
	if opts.Timers == nil {
		opts.Timers = timers
	}
	log := &testLog{}
	if opts.Log == nil {
		opts.Log = log
	}
	if opts.Rand == nil {
		opts.Rand = func(int) int { return 0 }
	}
	eng, err := NewEngine(nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	return testEngine{Engine: eng, cache: cache, timers: timers, log: log}
}

func (te testEngine) run(t *testing.T, input string, ec *ExecutionContext) string {
	t.Helper()
	res := te.Parse(input)
	if res.Error != "" {
		t.Fatalf("parse %q: %s", input, res.Error)
	}
	out, err := te.Evaluate(context.Background(), res.AST, ec)
	if err != nil {
		t.Fatalf("evaluate %q: %v", input, err)
	}
	return JSString(out.Value)
}

// mapStore is an in-memory VariableStore keyed "<name>:<userID>".
type mapStore struct {
	mu     sync.Mutex
	values map[string]string
	reads  []string
	accept bool
	err    error
}

func newMapStore(accept bool) *mapStore {
	return &mapStore{values: map[string]string{}, accept: accept}
}

func (s *mapStore) Load(_ context.Context, name, userID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, name+":"+userID)
	if s.err != nil {
		return "", s.err
	}
	return s.values[name+":"+userID], nil
}

func (s *mapStore) Save(_ context.Context, name, value, userID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return false, s.err
	}
	if !s.accept {
		return false, nil
	}
	if value == "" {
		delete(s.values, name+":"+userID)
	} else {
		s.values[name+":"+userID] = value
	}
	return true, nil
}

type fakeViewers struct {
	mu      sync.Mutex
	lookups []string
	ids     map[string]string
}

func (f *fakeViewers) LookupViewer(ctx context.Context, login string) (Viewer, bool, error) {
	f.mu.Lock()
	f.lookups = append(f.lookups, login)
	f.mu.Unlock()
	if _, ok := ctx.Deadline(); !ok {
		return Viewer{}, false, errors.New("lookup without deadline")
	}
	switch login {
	case "mismatch":
		return Viewer{ID: "101", Login: "alice"}, true, nil
	case "missing":
		return Viewer{}, false, nil
	case "offline":
		return Viewer{}, false, errors.New("offline")
	}
	if id, ok := f.ids[login]; ok {
		return Viewer{ID: id, Login: login}, true, nil
	}
	return Viewer{ID: "999", Login: login}, true, nil
}
