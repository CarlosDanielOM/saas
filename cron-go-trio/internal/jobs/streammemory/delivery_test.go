package streammemory

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/queue"
)

type expiringLock struct {
	fakeLock
	mu    sync.Mutex
	ttl   time.Duration
	until time.Time
}

func (l *expiringLock) Extend(ctx context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !time.Now().Before(l.until) {
		return false, nil
	}
	l.until = time.Now().Add(l.ttl)
	return true, ctx.Err()
}

type monitoredIntents struct {
	*fakeIntents
	renew      func() (bool, error)
	receiptErr error
}

func (i *monitoredIntents) Renew(context.Context, queue.Claim) (bool, error) {
	return i.renew()
}

func (i *monitoredIntents) Uncertain(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil || claim.Token != "token" || claim.Owner != "worker" {
		return false, errors.New("missing or expired receipt fence")
	}
	ok, _ := i.fakeIntents.Uncertain(ctx, claim, reason)
	return ok, i.receiptErr
}

func TestLongWorkflowRenewsAllFences(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, i, l, _ := harness()
		c.config.lockTTL, c.config.channelTTL = 120*time.Second, time.Minute
		c.lease = &expiringLock{ttl: c.config.lockTTL, until: time.Now().Add(c.config.lockTTL)}
		c.channelLock = func(_, _ string, ttl time.Duration) lock {
			return &expiringLock{ttl: ttl, until: time.Now().Add(ttl)}
		}
		renewed := 0
		c.intents = &monitoredIntents{fakeIntents: i, renew: func() (bool, error) {
			renewed++
			return true, nil
		}}
		c.workflow = func(ctx context.Context, in memory.Input) (memory.Result, error) {
			time.Sleep(6*time.Minute + time.Second)
			return memory.Result{Status: "applied"}, in.Active(ctx)
		}
		if err := c.pass(t.Context(), t.Context()); err != nil || renewed < 6 || i.complete != 1 || i.uncertain != 0 || len(l.processing) != 0 {
			t.Fatal(err, renewed, i, l)
		}
	})
}

func TestJoinLateRenewalBeforeTransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, i, l, _ := harness()
		entered := make(chan struct{})
		c.intents = &monitoredIntents{fakeIntents: i, renew: func() (bool, error) {
			close(entered)
			time.Sleep(time.Second)
			return false, nil
		}}
		c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
			<-entered
			return memory.Result{Status: "applied"}, nil
		}
		if err := c.pass(t.Context(), t.Context()); err != nil || i.uncertain != 1 || i.complete+i.retry+i.dead != 0 || len(l.processing) != 0 {
			t.Fatal("late failure was ignored", err, i, l)
		}
	})
}

func TestAbortedWorkflowRequiresConfirmedUncertain(t *testing.T) {
	for _, writeErr := range []error{nil, errors.New("lost receipt reply")} {
		c, i, l, _ := harness()
		c.intents = &monitoredIntents{fakeIntents: i, receiptErr: writeErr}
		work, abort := context.WithCancel(t.Context())
		calls := 0
		c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
			calls++
			abort()
			// A provider may translate cancellation into a retryable result.
			return memory.Result{Failed: true}, nil
		}
		err := c.pass(t.Context(), work)
		abort()
		if !errors.Is(err, writeErr) || i.uncertain != 1 || i.complete+i.dead+i.retry != 0 || (len(l.processing) == 1) != (writeErr != nil) {
			t.Fatal(err, i, l)
		}
		l.ready = append(l.ready, queue.Serialize(i.job))
		if err := c.pass(t.Context(), t.Context()); err != nil || calls != 1 {
			t.Fatal("replayed uncertain effect", calls, err)
		}
	}
}

func TestWorkerLossForbidsTransitionAndAck(t *testing.T) {
	c, i, l, _ := harness()
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		c.lease.(*fakeLock).lost = true
		return memory.Result{Status: "applied"}, nil
	}
	if err := c.pass(t.Context(), t.Context()); !errors.Is(err, queue.ErrLeaseLost) || i.complete+i.dead+i.uncertain+i.retry != 0 || len(l.processing) != 1 {
		t.Fatal(err, i, l)
	}
}
