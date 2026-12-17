package platform

import (
	"context"
	"time"
)

// CleanupContext returns a bounded context for durable state transitions and
// lock cleanup after caller cancellation: committed work and locks must still
// be recorded, but cleanup must not block shutdown indefinitely.
func CleanupContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, timeout)
}

// MergedPassContext returns a pass context canceled when either the parent
// pass context or runCtx ends. A nil runCtx only follows the parent.
func MergedPassContext(ctx, runCtx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	merged, cancel := context.WithCancel(ctx)
	if runCtx == nil {
		return merged, cancel
	}
	stop := context.AfterFunc(runCtx, cancel)
	if runCtx.Err() != nil {
		cancel()
	}
	return merged, func() {
		stop()
		cancel()
	}
}
