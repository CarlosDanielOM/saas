package platform

import (
	"context"
	"sync"
)

// maxAIPendingWork bounds concurrent AI side effects and background warm-up
// work per environment. Billing queue writes, growth milestones and catalog
// warm-up all share this small lifecycle so shutdown is bounded and no caller
// can spawn an unbounded number of goroutines.
const maxAIPendingWork = 64

// aiLifecycle is the per-env lifecycle for command AI background work. Its
// zero value is ready to use; Env carries one value so every service built for
// the same environment shares it without package-level mutable state.
type aiLifecycle struct {
	mu         sync.Mutex
	closed     bool
	pending    int
	drained    chan struct{}
	bgCtx      context.Context
	bgCancel   context.CancelFunc
	hardCtx    context.Context
	hardCancel context.CancelFunc
	shared     map[string]any
}

func (s *aiLifecycle) ensureLocked() {
	if s.bgCtx == nil {
		s.bgCtx, s.bgCancel = context.WithCancel(context.Background())
	}
	if s.hardCtx == nil {
		s.hardCtx, s.hardCancel = context.WithCancel(context.Background())
	}
}

func (s *aiLifecycle) finishTask() {
	s.mu.Lock()
	if s.pending > 0 {
		s.pending--
	}
	if s.pending == 0 && s.drained != nil {
		close(s.drained)
		s.drained = nil
	}
	s.mu.Unlock()
}

// StartAIBackground starts bounded background work tied to env and returns
// whether it was accepted. Its context is cancelled as soon as Env.Close
// begins, so warm-up work cannot outlive the environment's clients. Later
// calls after Close or while the per-env bound is full return false.
func (e *Env) StartAIBackground(run func(context.Context)) bool {
	if e == nil || run == nil {
		return false
	}
	s := &e.ai
	s.mu.Lock()
	if s.closed || s.pending >= maxAIPendingWork {
		s.mu.Unlock()
		return false
	}
	s.ensureLocked()
	ctx := s.bgCtx
	s.pending++
	s.mu.Unlock()

	go func() {
		defer s.finishTask()
		defer func() { _ = recover() }()
		run(ctx)
	}()
	return true
}

// RunAIDetached starts bounded best-effort work off the request path and
// returns whether it was accepted. The work context keeps the caller's values
// but not its cancellation or deadline: a paid provider response must still
// reach the durable queue even when the command request is cancelled. Pending
// work is drained by Env.Close before its integration clients are closed; only
// a cleanup deadline cancels the lifecycle context.
func (e *Env) RunAIDetached(parent context.Context, run func(context.Context)) bool {
	if e == nil || run == nil {
		return false
	}
	s := &e.ai
	s.mu.Lock()
	if s.closed || s.pending >= maxAIPendingWork {
		s.mu.Unlock()
		return false
	}
	s.ensureLocked()
	hardCtx := s.hardCtx
	s.pending++
	s.mu.Unlock()

	base := context.Background()
	if parent != nil {
		base = context.WithoutCancel(parent)
	}
	ctx, cancel := context.WithCancel(base)
	if hardCtx.Err() != nil {
		cancel()
	}
	stop := context.AfterFunc(hardCtx, cancel)
	go func() {
		defer s.finishTask()
		defer func() {
			stop()
			cancel()
		}()
		defer func() { _ = recover() }()
		run(ctx)
	}()
	return true
}

// AIShared returns the value attached to env for key, creating it once with
// create. The map belongs to env (never a package global), so independent
// environments and tests cannot leak state into one another.
func (e *Env) AIShared(key string, create func() any) any {
	if e == nil || key == "" || create == nil {
		return nil
	}
	s := &e.ai
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shared == nil {
		s.shared = make(map[string]any)
	}
	if value, ok := s.shared[key]; ok {
		return value
	}
	value := create()
	if value == nil {
		return nil
	}
	s.shared[key] = value
	return value
}

// CloseAI stops accepting AI work, cancels background warm-up immediately and
// waits for detached work to drain or for ctx to expire. When ctx expires the
// remaining work context is cancelled and ctx.Err() is returned; CloseAI is
// idempotent and safe to call concurrently.
func (e *Env) CloseAI(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s := &e.ai
	s.mu.Lock()
	s.closed = true
	if s.bgCancel != nil {
		s.bgCancel()
	}
	if s.pending == 0 {
		hardCancel := s.hardCancel
		s.mu.Unlock()
		if hardCancel != nil {
			hardCancel()
		}
		return nil
	}
	drained := s.drained
	if drained == nil {
		drained = make(chan struct{})
		s.drained = drained
	}
	s.mu.Unlock()

	select {
	case <-drained:
		s.mu.Lock()
		hardCancel := s.hardCancel
		s.mu.Unlock()
		if hardCancel != nil {
			hardCancel()
		}
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		hardCancel := s.hardCancel
		s.mu.Unlock()
		if hardCancel != nil {
			hardCancel()
		}
		return ctx.Err()
	}
}
