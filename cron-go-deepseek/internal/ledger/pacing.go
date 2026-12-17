package ledger

import (
	"context"
	"sync"
	"time"
)

// PacingClock is the clock and sleep surface used by RequestLimiter.
type PacingClock interface {
	Now() time.Time
	Sleep(context.Context, time.Duration) error
}

// RequestLimiter mirrors the worker's RequestLimiter. A turn waits until
// intervalMs has elapsed since the previous turn started, then marks the start
// time from the current clock. Requests are serialized per limiter.
type RequestLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	clock    PacingClock
	last     time.Time
	started  bool
}

// NewRequestLimiter creates one independent limiter.
func NewRequestLimiter(interval time.Duration, clock PacingClock) *RequestLimiter {
	return &RequestLimiter{interval: interval, clock: clock}
}

// WaitTurn waits for this limiter's next request slot or ctx cancellation.
func (l *RequestLimiter) WaitTurn(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock.Now()
	if l.started {
		target := l.last.Add(l.interval)
		if target.After(now) {
			if err := l.clock.Sleep(ctx, target.Sub(now)); err != nil {
				return err
			}
			now = l.clock.Now()
		}
	}
	l.last = now
	l.started = true
	return nil
}

// DelayToNextUTCMidnight mirrors getDelayToNextUtcMidnight: the next 00:00 UTC
// setUTCHours(24, 0, 0, 0) boundary, clamped to zero for past dates.
func DelayToNextUTCMidnight(now time.Time) time.Duration {
	utc := now.UTC()
	next := time.Date(utc.Year(), utc.Month(), utc.Day(), 24, 0, 0, 0, time.UTC)
	delay := next.Sub(utc)
	if delay < 0 {
		return 0
	}
	return delay
}

// NextUTCMidnight returns the instant at DelayToNextUTCMidnight(now).
func NextUTCMidnight(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 24, 0, 0, 0, time.UTC)
}
