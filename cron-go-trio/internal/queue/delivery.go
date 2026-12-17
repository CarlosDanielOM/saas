package queue

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
)

// AbortAfterGrace lets an existing delivery finish after admission stops.
// Run it in the worker's wait group and cancel work on every exit path.
func AbortAfterGrace(stop, work context.Context, abort context.CancelCauseFunc, clock core.Clock, grace time.Duration) {
	select {
	case <-work.Done():
		return
	case <-stop.Done():
	}
	if clock.Sleep(work, grace) == nil {
		abort(context.Canceled)
	}
}

// A single budget covers checking ownership, recording the outcome and ACK.
// After the longer 19s drain this leaves 4s for lock releases and process close.
const receiptTimeout = 2 * time.Second

// TakeWhileRunning lets BLMOVE return its reply during shutdown. If admission
// closed during the move, put the original bytes back before any adoption.
func (t *Transport) TakeWhileRunning(stop, work context.Context, from, to Side, timeout time.Duration) (string, bool, error) {
	if stop.Err() != nil || work.Err() != nil {
		return "", false, nil
	}
	raw, ok, err := t.Take(work, from, to, timeout)
	if err == nil && ok && (stop.Err() != nil || work.Err() != nil) {
		return "", false, t.ReturnUnclaimed(work, raw)
	}
	return raw, ok, err
}

// ReturnUnclaimed is only for deliveries that have started no effects.
// A lost adoption reply is resolved by Mongo on the next delivery.
func (t *Transport) ReturnUnclaimed(work context.Context, raw string) error {
	if err := ownershipLoss(work); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(work), receiptTimeout)
	defer cancel()
	_, err := t.Requeue(ctx, raw, raw)
	return err
}

// Finish runs a single fenced transition after work and renewal have stopped.
// A nil record means Mongo already owns this hint (busy or terminal).
// A shutdown timeout must not cancel the receipt, even mid-write. Explicit
// ownership loss still stops the delivery, and Redis fences the ACK itself.
func (t *Transport) Finish(work context.Context, raw string, record func(context.Context) error) error {
	if err := ownershipLoss(work); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(work), receiptTimeout)
	defer cancel()
	if record != nil {
		if err := record(ctx); err != nil {
			return err
		}
	}
	if err := ownershipLoss(work); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := t.Acknowledge(ctx, raw)
	return err
}

func ownershipLoss(work context.Context) error {
	cause := context.Cause(work)
	if errors.Is(cause, ErrLeaseLost) || errors.Is(cause, ErrClaimLost) {
		return cause
	}
	return nil
}

// RequireClaim converts a zero-match durable write or check into a lost claim.
func RequireClaim(ok bool, err error) error {
	if err == nil && !ok {
		return ErrClaimLost
	}
	return err
}

// RequireLease checks the owner-valued worker lock before a delivery or effect.
func RequireLease(ok bool, err error) error {
	if err == nil && !ok {
		return ErrLeaseLost
	}
	return err
}
