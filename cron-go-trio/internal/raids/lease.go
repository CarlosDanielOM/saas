package raids

import (
	"context"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
)

type projection struct {
	*Analytics
	now       time.Time
	id, owner string
	phases    core.Phases
	lost      atomic.Bool
}

func (p *projection) ownerFilter() M {
	return M{"_id": p.id, "owner": p.owner, "leaseUntil": activeAt(p.clock.Now())}
}

func (p *projection) publishFilter(state M) M {
	filter := p.ownerFilter()
	filter["dirtyAt"] = state["dirtyAt"]
	return filter
}

func (p *projection) assertOwner(ctx context.Context) error {
	if p.lost.Load() {
		return errLost
	}
	ok, err := exists(ctx, p.summary, p.ownerFilter())
	if err != nil {
		return err
	}
	if !ok || p.lost.Load() {
		return errLost
	}
	return nil
}

func (p *projection) heartbeat(ctx context.Context) func() {
	return p.startRenewal(ctx, func() bool {
		r, err := p.summary.UpdateOne(ctx, p.ownerFilter(), M{"$set": M{"leaseUntil": p.clock.Now().Add(lease)}})
		return err == nil && r.MatchedCount != 0
	})
}

func (p *projection) startRenewal(ctx context.Context, renew func() bool) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-p.clock.After(10 * time.Second):
				if !renew() {
					p.lost.Store(true)
					return
				}
			}
		}
	}()
	// Join an in-flight renewal before resetting the lease.
	return func() { close(stop); <-done }
}
