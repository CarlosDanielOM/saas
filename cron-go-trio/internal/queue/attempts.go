package queue

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// Attempt is Number(job.data?.attempt || 1) floored, or 1 when it is not a
// finite positive number.
func Attempt(job Job) int64 {
	value := doc.Get(job.Data, "attempt")
	attempt := 1.0
	if doc.Truthy(value) {
		attempt = doc.Number(value)
	}
	if !doc.IsFinite(attempt) || attempt <= 0 {
		return 1
	}
	return int64(math.Min(math.Floor(attempt), math.MaxInt32))
}

// WithNextAttempt returns a copy with data.attempt = Attempt(job)+1.
func WithNextAttempt(job Job) Job {
	return job.WithData("attempt", doc.NumberValue(float64(Attempt(job)+1)))
}

// Disposition is what to do with a failed job.
type Disposition struct {
	Requeue bool  // false means dead-letter
	Attempt int64 // the attempt the next run would be (requeue) or the failed one
	Job     Job   // payload to requeue, with the next attempt, or the original
}

// FailureDisposition is getClipJobFailureDisposition: requeue with the
// next attempt until maxAttempts (at least 1) is reached.
func FailureDisposition(job Job, maxAttempts int64) Disposition {
	attempt := Attempt(job)
	if attempt >= max(1, maxAttempts) {
		return Disposition{Attempt: attempt, Job: job}
	}
	next := WithNextAttempt(job)
	return Disposition{Requeue: true, Attempt: attempt + 1, Job: next}
}

// WorkflowFailureDisposition is getClipWorkflowFailureDisposition: an
// explicit non-retryable failure dead-letters at once.
func WorkflowFailureDisposition(job Job, maxAttempts int64, retryable *bool) Disposition {
	if retryable != nil && !*retryable {
		return Disposition{Attempt: Attempt(job), Job: job}
	}
	return FailureDisposition(job, maxAttempts)
}

// HeartbeatLimitReached is shouldStopAfterHeartbeatFailure (limit >= 2).
func HeartbeatLimitReached(consecutiveFailures, limit int) bool {
	return max(0, consecutiveFailures) >= max(2, limit)
}

// Renewal renews a lease in the background (the workers' 60-second
// setInterval). A false result or an error marks it lost; renewal keeps
// running until Stop so the caller decides when to abandon work.
type Renewal struct {
	lost atomic.Bool
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// StartRenewal calls renew every interval on clock until Stop or ctx ends.
func StartRenewal(ctx context.Context, clock core.Clock, interval time.Duration, renew func(context.Context) (bool, error)) *Renewal {
	r := &Renewal{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.stop:
				return
			case <-clock.After(interval):
			}
			select {
			case <-r.stop:
				return
			default:
			}
			if ok, err := renew(ctx); err != nil || !ok {
				r.lost.Store(true)
			}
		}
	}()
	return r
}

// Lost reports whether any renewal failed.
func (r *Renewal) Lost() bool {
	return r.lost.Load()
}

// Stop ends renewal and waits for an in-flight call to return.
func (r *Renewal) Stop() {
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

// RenewClaim adapts Renew for StartRenewal.
func (q *Queue) RenewClaim(claim Claim) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) { return q.Renew(ctx, claim) }
}
