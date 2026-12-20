package streamactivity

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/core"
)

func TestWakerEndsTheIdleWaitOnce(t *testing.T) {
	clock := fakes.NewClock(time.UnixMilli(1800000000000))
	w := &waker{signal: make(chan struct{}, 1)}
	w.post()
	w.post() // coalesced
	if got := w.wait(t.Context(), clock, 5*time.Second); got != 0 {
		t.Fatalf("hinted wait returned %v", got)
	}
	// A hint consumed by the start of a pass does not end the next wait.
	w.post()
	w.begin()
	stop, cancel := context.WithCancel(t.Context())
	done := make(chan time.Duration)
	go func() { done <- w.wait(stop, clock, 5*time.Second) }()
	select {
	case <-done:
		t.Fatal("wait ended without a hint")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	if got := <-done; got != 0 {
		t.Fatalf("stopped wait returned %v", got)
	}
	// Deadlines and catch-up passes never wait for hints.
	if got := w.wait(t.Context(), clock, 0); got != 0 {
		t.Fatalf("zero delay returned %v", got)
	}
	var none *waker
	none.begin()
	if got := none.wait(t.Context(), clock, time.Second); got != time.Second {
		t.Fatalf("no listener returned %v", got)
	}
	if err := none.close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestNoListenerWithoutACache(t *testing.T) {
	env := fakes.Env(core.MapVars{}, fakes.NewClock(time.UnixMilli(0)), nil, &fakes.Log{}, nil)
	if listen(t.Context(), env) != nil {
		t.Fatal("listener without DRAGONFLY_HOST")
	}
}

func TestNoListenerWhenWakeupsDisabled(t *testing.T) {
	vars := core.MapVars{"DRAGONFLY_HOST": "cache", "DOMAIN_EVENTS_WAKEUPS_ENABLED": "False"}
	env := fakes.Env(vars, fakes.NewClock(time.UnixMilli(0)), nil, &fakes.Log{}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // Never dial a cache even on a regression.
	if listen(ctx, env) != nil {
		t.Fatal("listener started with wakeups disabled")
	}
}
