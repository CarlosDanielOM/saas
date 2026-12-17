package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
