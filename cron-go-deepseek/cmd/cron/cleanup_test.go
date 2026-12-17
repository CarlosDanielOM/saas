package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type closerFunc func(context.Context) error

func (f closerFunc) Close(ctx context.Context) error { return f(ctx) }

func TestCleanupClosesInReverseOrderAndContinuesAfterError(t *testing.T) {
	stack := &cleanupStack{}
	var order []string
	stack.add(closerFunc(func(context.Context) error {
		order = append(order, "cache")
		return errors.New("cache close failure")
	}))
	stack.add(closerFunc(func(context.Context) error {
		order = append(order, "mongo")
		return errors.New("mongo close failure")
	}))
	stack.add(closerFunc(func(context.Context) error {
		order = append(order, "metrics")
		return nil
	}))
	// A value without Close is ignored rather than blocking cleanup.
	stack.add(struct{}{})

	stack.close()
	want := []string{"metrics", "mongo", "cache"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("close order = %#v, want %#v", order, want)
	}
}

func TestCleanupWithFreshBoundedContext(t *testing.T) {
	stack := &cleanupStack{}
	var gotDeadline, gotCanceled bool
	var remaining time.Duration
	stack.add(closerFunc(func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		gotDeadline = ok
		if ok {
			remaining = time.Until(deadline)
		}
		gotCanceled = ctx.Err() != nil
		return nil
	}))

	stack.closeWith(context.Background(), 2*time.Second)
	if !gotDeadline {
		t.Fatal("cleanup context has no deadline")
	}
	if gotCanceled {
		t.Fatal("cleanup context was already cancelled")
	}
	if remaining <= 0 || remaining > 2*time.Second {
		t.Fatalf("remaining deadline = %v, want within (0, 2s]", remaining)
	}
}

func TestCleanupIsIdempotentUnderConcurrency(t *testing.T) {
	stack := &cleanupStack{}
	var closes atomic.Int32
	stack.add(closerFunc(func(context.Context) error {
		closes.Add(1)
		return nil
	}))

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			stack.close()
		}()
	}
	close(start)
	wg.Wait()

	if got := closes.Load(); got != 1 {
		t.Fatalf("close calls = %d, want 1", got)
	}
}

func TestCleanupClosesEnvironmentRestoreLoopBeforeClients(t *testing.T) {
	env := &platform.Env{}
	started := make(chan struct{})
	looped := make(chan struct{})
	if !env.StartRestoreLoop(func(ctx context.Context) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
		close(looped)
		return ctx.Err()
	}, time.Second) {
		t.Fatal("StartRestoreLoop returned false")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("restore loop did not start")
	}

	stack := &cleanupStack{}
	var order []string
	stack.add(closerFunc(func(context.Context) error {
		order = append(order, "cache")
		return nil
	}))
	// Env implements contextCloser through platform.Env.Close, so registering it
	// last closes and joins the restore loop before the cache client.
	stack.add(env)
	stack.close()

	select {
	case <-looped:
	default:
		t.Fatal("cleanup returned before the restore loop joined")
	}
	if len(order) != 1 || order[0] != "cache" {
		t.Fatalf("client close order = %#v", order)
	}
}

func TestNewEnvironmentRegistersEnvCleanupAfterMetrics(t *testing.T) {
	t.Setenv("OBSERVABILITY_DISABLED", "true")
	env, stack := newEnvironment("timer", "timer", nil)
	if len(stack.closers) != 4 {
		t.Fatalf("registered closers = %d, want 4 (cache, mongo, metrics, env)", len(stack.closers))
	}
	if got, ok := stack.closers[3].(*platform.Env); !ok || got != env {
		t.Fatalf("last closer = %T, want env", stack.closers[3])
	}
	if stack.closers[2] != contextCloser(env.Metrics) {
		t.Fatal("metrics was not registered immediately before env")
	}

	started := make(chan struct{})
	looped := make(chan struct{})
	if !env.StartRestoreLoop(func(ctx context.Context) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
		close(looped)
		return ctx.Err()
	}, time.Second) {
		t.Fatal("StartRestoreLoop returned false")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("restore loop did not start")
	}

	stack.close()
	select {
	case <-looped:
	default:
		t.Fatal("cleanup returned before the restore loop joined")
	}
}

func TestNewEnvironmentDryRunCleanupStartsNoRestoreWork(t *testing.T) {
	env, stack := newEnvironment("timer", "timer", []string{"--dry-run"})
	if env.StartRestoreLoop(func(context.Context) error {
		t.Error("dry-run restore loop ran")
		return nil
	}, time.Second) {
		t.Fatal("dry-run StartRestoreLoop returned true")
	}
	stack.close()
}

func TestCleanupIgnoresAddAfterClosing(t *testing.T) {
	stack := &cleanupStack{}
	var closes atomic.Int32
	stack.add(closerFunc(func(context.Context) error {
		closes.Add(1)
		return nil
	}))
	stack.closeWith(context.Background(), time.Second)
	stack.add(closerFunc(func(context.Context) error {
		closes.Add(1)
		return nil
	}))
	stack.closeWith(context.Background(), time.Second)
	if got := closes.Load(); got != 1 {
		t.Fatalf("close calls = %d, want 1", got)
	}
}
