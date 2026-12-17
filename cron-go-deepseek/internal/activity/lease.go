package activity

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// LeaseHeartbeatInterval matches lease_heartbeat.ts's default 10 s renewal.
const LeaseHeartbeatInterval = 10 * time.Second

// LeaseHeartbeat renews a projection lease every interval, one renewal at a
// time. Stop waits for an in-flight renewal, matching lease_heartbeat.ts.
type LeaseHeartbeat struct {
	lost     atomic.Bool
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once
}

// StartLeaseHeartbeat starts one bounded renewal goroutine. Renew returns false
// or an error when the lease is no longer ours; no further renewal is scheduled.
func StartLeaseHeartbeat(ctx context.Context, clock Clock, every time.Duration, renew func(context.Context) (bool, error)) *LeaseHeartbeat {
	if every <= 0 {
		every = LeaseHeartbeatInterval
	}
	h := &LeaseHeartbeat{
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	go func() {
		defer close(h.doneCh)
		for {
			timer := After(clock, every)
			select {
			case <-h.stopCh:
				return
			case <-ctx.Done():
				return
			case <-timer:
			}
			renewed, err := renew(ctx)
			if err != nil || !renewed {
				h.lost.Store(true)
				return
			}
			select {
			case <-h.stopCh:
				return
			case <-ctx.Done():
				return
			default:
			}
		}
	}()
	return h
}

// Lost reports whether a renewal failed or returned false.
func (h *LeaseHeartbeat) Lost() bool {
	if h == nil {
		return false
	}
	return h.lost.Load()
}

// Stop stops scheduling and waits for any renewal already in flight.
func (h *LeaseHeartbeat) Stop() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() { close(h.stopCh) })
	<-h.doneCh
}
