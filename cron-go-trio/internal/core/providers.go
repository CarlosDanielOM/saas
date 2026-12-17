package core

import (
	"context"
	"errors"
	"sync"
)

// One concurrent attempt per process, as in the cached connection promise.
// A failed attempt wakes its waiters but the next caller can retry.
type attempt[T any] struct {
	done  chan struct{}
	value T
	err   error
}

type lazy[T any] struct {
	mu      sync.Mutex
	current *attempt[T]
	closed  bool
}

func (l *lazy[T]) get(ctx context.Context, open func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return zero, errors.New("provider closed")
	}
	if a := l.current; a != nil {
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-a.done:
			return a.value, a.err
		}
	}
	a := &attempt[T]{done: make(chan struct{})}
	l.current = a
	l.mu.Unlock()

	a.value, a.err = open()
	l.mu.Lock()
	if a.err != nil {
		l.current = nil
	}
	close(a.done)
	l.mu.Unlock()
	return a.value, a.err
}

func (l *lazy[T]) shutdown(ctx context.Context, closeValue func(T) error) error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	a := l.current
	l.mu.Unlock()
	if a == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		// Still close a client that finishes connecting after the deadline.
		go func() {
			<-a.done
			if a.err == nil {
				_ = closeValue(a.value)
			}
		}()
		return ctx.Err()
	case <-a.done:
		if a.err != nil {
			return nil
		}
		return closeValue(a.value)
	}
}
