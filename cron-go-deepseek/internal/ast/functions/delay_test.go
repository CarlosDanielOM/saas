package functions

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type delayTestClock struct {
	now      time.Time
	slept    []time.Duration
	sleepErr error
}

func (c *delayTestClock) Now() time.Time {
	return c.now
}

func (c *delayTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}

func (c *delayTestClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.sleepErr != nil {
		return c.sleepErr
	}
	c.slept = append(c.slept, d)
	return nil
}

func delayTestEnv(clock platform.Clock) *platform.Env {
	return &platform.Env{Clock: clock}
}

func TestDelayHandler(t *testing.T) {
	ctx := context.Background()
	clock := &delayTestClock{now: time.UnixMilli(0)}
	call := &ast.Call{Env: delayTestEnv(clock), Context: ast.NewContext()}

	value, err := delayHandler(ctx, call, nil)
	if err != nil || value != "delay: missing argument (seconds)" {
		t.Fatalf("delay missing = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"nope"})
	if err != nil || value != `delay: "nope" is not a valid number` {
		t.Fatalf("delay nope = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"Infinity"})
	if err != nil || value != `delay: "Infinity" is not a valid number` {
		t.Fatalf("delay Infinity = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"-1"})
	if err != nil || value != "delay: must be between 0 and 60 seconds" {
		t.Fatalf("delay -1 = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"60.1"})
	if err != nil || value != "delay: must be between 0 and 60 seconds" {
		t.Fatalf("delay 60.1 = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"0.0005"})
	if err != nil || value != "" {
		t.Fatalf("delay 0.0005 = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"3"})
	if err != nil || value != "" {
		t.Fatalf("delay 3 = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"0"})
	if err != nil || value != "" {
		t.Fatalf("delay 0 = %#v, %v", value, err)
	}
	value, err = delayHandler(ctx, call, []ast.Value{"60"})
	if err != nil || value != "" {
		t.Fatalf("delay 60 = %#v, %v", value, err)
	}
	want := []time.Duration{time.Millisecond, 3 * time.Second, 0, 60 * time.Second}
	if len(clock.slept) != len(want) {
		t.Fatalf("slept = %#v, want %#v", clock.slept, want)
	}
	for i := range want {
		if clock.slept[i] != want[i] {
			t.Fatalf("slept[%d] = %v, want %v", i, clock.slept[i], want[i])
		}
	}

	clock.sleepErr = errors.New("clock unavailable")
	if _, err := delayHandler(ctx, call, []ast.Value{"1"}); err == nil {
		t.Fatal("delay did not propagate clock error")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := delayHandler(canceled, call, []ast.Value{"1"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("delay canceled error = %v, want context.Canceled", err)
	}
}

func TestBreakContinueHandlers(t *testing.T) {
	ctx := context.Background()
	c := ast.NewContext()
	call := &ast.Call{Context: c}
	if value, err := breakHandler(ctx, call, nil); err != nil || value != "" {
		t.Fatalf("break = %#v, %v", value, err)
	}
	if c.LoopExit != ast.LoopExitBreak {
		t.Fatalf("LoopExit = %q, want break", c.LoopExit)
	}
	if value, err := continueHandler(ctx, call, nil); err != nil || value != "" {
		t.Fatalf("continue = %#v, %v", value, err)
	}
	if c.LoopExit != ast.LoopExitContinue {
		t.Fatalf("LoopExit = %q, want continue", c.LoopExit)
	}
}

func TestFlowRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerDelayFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerDelayFunctions: %v", err)
	}
	if err := registerRandomFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerRandomFunctions: %v", err)
	}
	for _, name := range []string{"timer", "delay", "break", "continue"} {
		meta, ok := registry.GetMetadata(name)
		if !ok {
			t.Fatalf("missing metadata for %s", name)
		}
		if meta.Category != "flow" {
			t.Fatalf("%s category = %q", name, meta.Category)
		}
	}
	meta, ok := registry.GetMetadata("random")
	if !ok || meta.Category != "random" {
		t.Fatalf("random metadata = %+v, %v", meta, ok)
	}
	handler, _, found := registry.Lookup("timer")
	if !found || handler == nil {
		t.Fatal("timer handler not registered")
	}
	value, err := handler(context.Background(), &ast.Call{Context: ast.NewContext()}, nil)
	if err != nil || value != "" {
		t.Fatalf("lazy timer placeholder direct call = %#v, %v", value, err)
	}
}
