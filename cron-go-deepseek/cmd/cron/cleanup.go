package main

import (
	"context"
	"sync"
	"time"
)

const cleanupTimeout = 10 * time.Second

type contextCloser interface {
	Close(context.Context) error
}

// cleanupStack closes process-wide clients once, in reverse registration
// order, with a fresh bounded context so a cancelled worker run never turns
// cleanup into a no-op. It is safe to call close concurrently or repeatedly.
type cleanupStack struct {
	mu      sync.Mutex
	once    sync.Once
	closed  bool
	closers []contextCloser
}

func (s *cleanupStack) add(value any) {
	if s == nil || value == nil {
		return
	}
	closer, ok := value.(contextCloser)
	if !ok {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closers = append(s.closers, closer)
}

func (s *cleanupStack) close() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		s.closeWith(context.Background(), cleanupTimeout)
	})
}

func (s *cleanupStack) closeWith(parent context.Context, timeout time.Duration) {
	if s == nil {
		return
	}
	if parent == nil {
		parent = context.Background()
	}

	s.mu.Lock()
	s.closed = true
	closers := append([]contextCloser(nil), s.closers...)
	s.closers = nil
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	for i := len(closers) - 1; i >= 0; i-- {
		_ = closers[i].Close(ctx)
	}
}
