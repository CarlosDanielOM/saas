package activity

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
)

// Lease renews a lease every interval, one renewal at a time, like
// leaseHeartbeat. renew reports false when the lease is no longer ours; an
// error also counts as lost. Stop waits for a renewal in flight so a late
// renewal can never re-arm a lease after its release.
type Lease struct {
	lost atomic.Bool
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

func NewLease(ctx context.Context, env *core.Env, every time.Duration, renew func(context.Context) (bool, error)) *Lease {
	l := &Lease{stop: make(chan struct{}), done: make(chan struct{})}
	renewCtx := context.WithoutCancel(ctx)
	go func() {
		defer close(l.done)
		for {
			select {
			case <-l.stop:
				return
			case <-env.Clock.After(every):
			}
			// The renewal itself is bounded so Stop cannot hang on a stalled store.
			attempt, cancel := context.WithTimeout(renewCtx, every)
			ok, err := renew(attempt)
			cancel()
			if err != nil || !ok {
				l.lost.Store(true)
				return
			}
		}
	}()
	return l
}

// Lost reports whether a renewal failed or found the lease taken.
func (l *Lease) Lost() bool { return l.lost.Load() }

// Stop ends renewals and waits for one in flight.
func (l *Lease) Stop() {
	l.once.Do(func() { close(l.stop) })
	<-l.done
}
