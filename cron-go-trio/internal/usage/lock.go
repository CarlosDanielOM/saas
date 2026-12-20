package usage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"dimacron/internal/core"
)

// Lock timings of withAiUsageLock.
const (
	lockTTLSeconds  = "120"
	lockWait        = 10 * time.Second
	lockRetry       = 50 * time.Millisecond
	lockHeartbeat   = 30 * time.Second
	lockReleaseWait = 5 * time.Second
)

// Lock errors keep the TypeScript messages.
var (
	ErrLedgerBusy = errors.New("AI usage ledger busy; retry later")
	ErrLeaseLost  = errors.New("AI usage ledger lease lost; retry required")
)

// LockKey is the per channel and customer write lock.
func LockKey(channelID, customerID string) string {
	sum := sha256.Sum256([]byte(StringifyJSON([]any{channelID, customerID})))
	return "locks:ai-usage-write:" + hex.EncodeToString(sum[:])
}

// WithLock runs fn while holding the ledger write lease for one channel and
// customer (120 s TTL, extended every 30 s). Acquisition waits at most 10 s.
// A lease lost during fn fails the call even when fn succeeded.
func WithLock[T any](ctx context.Context, cache Cache, clock core.Clock, channelID, customerID string, fn func(context.Context) (T, error)) (result T, err error) {
	return withLedgerLock(ctx, cache, clock, channelID, customerID, lockWait, fn)
}

// Maintenance passes zero wait so one busy customer cannot stall the scan.
func withLedgerLock[T any](ctx context.Context, cache Cache, clock core.Clock, channelID, customerID string, wait time.Duration, fn func(context.Context) (T, error)) (result T, err error) {
	key, owner := LockKey(channelID, customerID), NewUUID()
	deadline := clock.Now().Add(wait)
	for {
		acquired, setErr := setNX(ctx, cache, key, owner, lockTTLSeconds)
		if setErr != nil {
			return result, setErr
		}
		if acquired {
			break
		}
		if !clock.Now().Before(deadline) {
			return result, ErrLedgerBusy
		}
		if sleepErr := clock.Sleep(ctx, lockRetry); sleepErr != nil {
			return result, sleepErr
		}
	}
	work, cancelWork := context.WithCancelCause(ctx)
	beat, stop := context.WithCancel(context.WithoutCancel(ctx))
	var heartbeat sync.WaitGroup
	heartbeat.Go(func() {
		for {
			select {
			case <-beat.Done():
				return
			case <-clock.After(lockHeartbeat):
				renew, cancel := context.WithTimeout(beat, lockHeartbeat)
				ok, extendErr := RenewLease(renew, cache, key, owner)
				cancel()
				if beat.Err() != nil && errors.Is(extendErr, context.Canceled) {
					return
				}
				if extendErr != nil || !ok {
					cancelWork(ErrLeaseLost)
					return
				}
			}
		}
	})
	defer func() {
		stop()
		heartbeat.Wait()
		cancelWork(nil)
		if errors.Is(context.Cause(work), ErrLeaseLost) {
			err = ErrLeaseLost
		}
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseWait)
		defer cancel()
		if released, releaseErr := cache.Eval(releaseCtx, scriptLockRelease, []string{key}, owner).Int64(); releaseErr != nil {
			// As in a JavaScript finally block, a failed release replaces the outcome.
			err = releaseErr
		} else if released != 1 && err == nil {
			err = ErrLeaseLost
		}
	}()
	return fn(work)
}
