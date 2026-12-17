package platform

import (
	"context"
	"sync"
	"time"
)

const defaultRestoreInterval = 2 * time.Second

// restoreState is the per-env lifecycle slot for the lazy restore-moderator
// background loop. Its zero value is ready to use; Env carries one value so
// the lifecycle is shared by every engine built for the same environment
// without package-level mutable state.
type restoreState struct {
	mu      sync.Mutex
	started bool
	closed  bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// StartRestoreLoop lazily starts the single background loop for env. run
// performs one bounded pass and must honor ctx. The first call that succeeds
// owns the lifecycle; later calls, dry-run environments, and environments
// after Close return false without starting any work.
func (e *Env) StartRestoreLoop(run func(context.Context) error, interval time.Duration) bool {
	if e == nil || run == nil || HasArg(e.Args, "--dry-run") {
		return false
	}
	if interval <= 0 {
		interval = defaultRestoreInterval
	}

	state := &e.restore
	state.mu.Lock()
	if state.started || state.closed {
		state.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	state.started = true
	state.cancel = cancel
	state.done = done
	state.mu.Unlock()

	clock := ClockOf(e)
	go func() {
		defer close(done)
		for {
			if ctx.Err() != nil {
				return
			}
			_ = run(ctx)
			if ctx.Err() != nil {
				return
			}
			if err := clock.Sleep(ctx, interval); err != nil {
				return
			}
		}
	}()
	return true
}

// CloseRestore cancels the env's restore loop, if one was started, and waits
// for it to exit or for ctx to expire. It is idempotent and safe to call
// concurrently, and a closed env never starts the loop later.
func (e *Env) CloseRestore(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state := &e.restore
	state.mu.Lock()
	state.closed = true
	cancel := state.cancel
	done := state.done
	state.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close lets cleanupStack stop and join env background work before closing
// its cache, Mongo and telemetry clients.
func (e *Env) Close(ctx context.Context) error {
	restoreErr := e.CloseRestore(ctx)
	aiErr := e.CloseAI(ctx)
	if restoreErr != nil {
		return restoreErr
	}
	return aiErr
}
