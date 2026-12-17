package queue

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
)

type stopOnMove struct {
	Redis
	stop context.CancelFunc
}

func (r stopOnMove) BLMove(ctx context.Context, src, dst string, from, to Side, timeout time.Duration) (string, bool, error) {
	raw, ok, err := r.Redis.BLMove(ctx, src, dst, from, to, timeout)
	r.stop()
	return raw, ok, err
}

func TestStopDuringMovePreservesUnclaimedPayload(t *testing.T) {
	for _, from := range []Side{Left, Right} {
		h := newHarness(t)
		stop, cancel := context.WithCancel(t.Context())
		defer cancel()
		h.queue.deps.Redis = func(context.Context) (Redis, error) { return stopOnMove{h.redis, cancel}, nil }
		work := t.Context()
		lease := h.queue.Lock("lock", "owner", time.Minute)
		if ok, err := lease.Acquire(work); !ok || err != nil {
			t.Fatal(ok, err)
		}
		tr := h.queue.Transport("q", "processing", "dead", lease)
		const raw = "  🚦 legacy  "
		if err := h.redis.LPush(work, "q", raw); err != nil {
			t.Fatal(err)
		}
		to := Right
		if from == Right {
			to = Left
		}
		if got, ok, err := tr.TakeWhileRunning(stop, work, from, to, time.Second); ok || got != "" || err != nil {
			t.Fatal("admitted a delivery during shutdown", got, ok, err)
		}
		if !slices.Equal(h.redis.list("q"), []string{raw}) || len(h.redis.list("processing")) != 0 {
			t.Fatal("stranded or changed payload", h.redis.lists)
		}
	}
}

func TestReceiptSharesOneDeadlineAndHonorsLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		tr := h.queue.Transport("q", "processing", "dead", h.queue.Lock("lock", "owner", time.Minute))
		for _, cause := range []error{ErrLeaseLost, ErrClaimLost} {
			work, abort := context.WithCancelCause(t.Context())
			abort(cause)
			err := tr.Finish(work, "raw", func(context.Context) error {
				t.Fatal("attempted write after loss")
				return nil
			})
			if !errors.Is(err, cause) {
				t.Fatal(err)
			}
		}
		stop, cancel := context.WithCancel(t.Context())
		work, abort := context.WithCancelCause(t.Context())
		defer abort(nil)
		start := time.Now()
		go AbortAfterGrace(stop, work, abort, core.RealClock{}, 19*time.Second)
		cancel()
		<-work.Done()
		err := tr.Finish(work, "raw", func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Fatal("receipt inherited cancellation")
			}
			<-ctx.Done()
			return nil // Even an apparent success after the budget cannot start an ACK.
		})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 21*time.Second || len(h.redis.calls) != 0 {
			t.Fatal(err, time.Since(start), h.redis.calls)
		}
	})
}
