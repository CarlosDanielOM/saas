package platform

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type restoreTestClock struct {
	sleeps chan time.Duration
}

func newRestoreTestClock() *restoreTestClock {
	return &restoreTestClock{sleeps: make(chan time.Duration, 4)}
}

func (c *restoreTestClock) Now() time.Time { return time.Unix(1700000000, 0).UTC() }

func (c *restoreTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

func (c *restoreTestClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case c.sleeps <- d:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestRestoreLoopStartsLazilyOnceAndJoinsOnClose(t *testing.T) {
	clock := newRestoreTestClock()
	env := &Env{Clock: clock}
	started := make(chan struct{}, 1)
	var passes atomic.Int32
	run := func(ctx context.Context) error {
		passes.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		return nil
	}
	if !env.StartRestoreLoop(run, time.Second) {
		t.Fatal("first StartRestoreLoop returned false")
	}
	if env.StartRestoreLoop(run, time.Second) {
		t.Fatal("second StartRestoreLoop started another lifecycle")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("restore loop did not run its bootstrap pass")
	}
	select {
	case d := <-clock.sleeps:
		if d != time.Second {
			t.Fatalf("sleep interval = %s, want 1s", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("restore loop did not sleep after bootstrap")
	}
	if got := passes.Load(); got != 1 {
		t.Fatalf("passes before close = %d, want 1", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := env.CloseRestore(ctx); err != nil {
		t.Fatalf("CloseRestore error = %v", err)
	}
	if err := env.CloseRestore(context.Background()); err != nil {
		t.Fatalf("second CloseRestore error = %v", err)
	}
	if env.StartRestoreLoop(run, time.Second) {
		t.Fatal("StartRestoreLoop restarted a closed environment")
	}
	if got := passes.Load(); got != 1 {
		t.Fatalf("passes after close = %d, want 1", got)
	}
}

func TestRestoreLoopDryRunAndNilDoNothing(t *testing.T) {
	var runs atomic.Int32
	run := func(context.Context) error {
		runs.Add(1)
		return nil
	}
	dryRun := &Env{Args: []string{"--dry-run"}}
	if dryRun.StartRestoreLoop(run, time.Second) {
		t.Fatal("dry-run StartRestoreLoop returned true")
	}
	if err := dryRun.CloseRestore(nil); err != nil {
		t.Fatalf("dry-run CloseRestore error = %v", err)
	}
	var nilEnv *Env
	if nilEnv.StartRestoreLoop(run, time.Second) {
		t.Fatal("nil env StartRestoreLoop returned true")
	}
	if err := nilEnv.CloseRestore(context.Background()); err != nil {
		t.Fatalf("nil CloseRestore error = %v", err)
	}
	if runs.Load() != 0 {
		t.Fatalf("run calls = %d, want 0", runs.Load())
	}
}

func TestRestoreLoopCloseBoundsBlockedPassAndJoinsLater(t *testing.T) {
	env := &Env{}
	started := make(chan struct{})
	release := make(chan struct{})
	run := func(context.Context) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return nil
	}
	if !env.StartRestoreLoop(run, time.Second) {
		t.Fatal("StartRestoreLoop returned false")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("restore loop did not start")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := env.CloseRestore(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("CloseRestore canceled error = %v, want context.Canceled", err)
	}
	close(release)
	ctx, cancelTimeout := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelTimeout()
	if err := env.CloseRestore(ctx); err != nil {
		t.Fatalf("final CloseRestore error = %v", err)
	}
}
