package domainevents

import (
	"errors"
	"sync"
	"time"
)

// leaseGuard owns the per-attempt lease deadline and the single lease-loss
// notification. The callback runs outside the lock and at most once.
type leaseGuard struct {
	mu      sync.Mutex
	clock   Clock
	expiry  time.Time
	lostErr error
	onLost  func(error)
}

func newLeaseGuard(clock Clock, lockedUntil time.Time, onLost func(error)) *leaseGuard {
	return &leaseGuard{clock: clockOf(clock), expiry: lockedUntil, onLost: onLost}
}

func (g *leaseGuard) notify(err error) {
	if g != nil && g.onLost != nil {
		g.onLost(err)
	}
}

func (g *leaseGuard) assert() error {
	if g == nil {
		return nil
	}
	now := g.clock.Now()
	g.mu.Lock()
	if g.lostErr != nil {
		err := g.lostErr
		g.mu.Unlock()
		return err
	}
	if !now.Before(g.expiry) {
		g.lostErr = errors.New("Domain event execution lease expired")
		err := g.lostErr
		g.mu.Unlock()
		g.notify(err)
		return err
	}
	g.mu.Unlock()
	return nil
}

func (g *leaseGuard) lose(err error) {
	if g == nil {
		return
	}
	if err == nil {
		err = errors.New("Domain event execution lease lost ownership")
	}
	g.mu.Lock()
	notify := false
	if g.lostErr == nil {
		g.lostErr = err
		notify = true
	}
	g.mu.Unlock()
	if notify {
		g.notify(err)
	}
}

func (g *leaseGuard) lost() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lostErr
}

func (g *leaseGuard) setLockedUntil(expiry time.Time) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.expiry = expiry
	g.mu.Unlock()
}

func (g *leaseGuard) lockedUntilTime() time.Time {
	if g == nil {
		return time.Time{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.expiry
}

func (g *leaseGuard) lease(eventKey, leaseToken string) ExecutionLease {
	millis := g.lockedUntilTime().UnixMilli()
	return ExecutionLease{
		EventKey:    eventKey,
		LeaseToken:  leaseToken,
		LockedUntil: &millis,
	}
}
