package eventsubreconciliation

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/eventsub"
	"github.com/redis/go-redis/v9"
)

type lock interface {
	acquire(context.Context) (bool, error)
	owned(context.Context) (bool, error)
	extend(context.Context) (bool, error)
	release(context.Context) error
}

type redisLock struct {
	client     *redis.Client
	key, owner string
	ttl        int64
}

func (l redisLock) acquire(ctx context.Context) (bool, error) {
	return l.client.SetNX(ctx, l.key, l.owner, time.Duration(l.ttl)*time.Second).Result()
}
func (l redisLock) owned(ctx context.Context) (bool, error) {
	owner, err := l.client.Get(ctx, l.key).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return owner == l.owner, err
}
func (l redisLock) extend(ctx context.Context) (bool, error) {
	const lua = `if redis.call('GET',KEYS[1]) == ARGV[1] then return redis.call('EXPIRE',KEYS[1],ARGV[2]) end return 0`
	n, err := l.client.Eval(ctx, lua, []string{l.key}, l.owner, l.ttl).Int()
	return n == 1, err
}
func (l redisLock) release(ctx context.Context) error {
	const lua = `if redis.call('GET',KEYS[1]) == ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0`
	return l.client.Eval(ctx, lua, []string{l.key}, l.owner).Err()
}

type reconcile func(context.Context, *core.Env, eventsub.Options) (eventsub.Result, error)

func runLocked(ctx context.Context, env *core.Env, cfg config, l lock, run reconcile) (err error) {
	ok, err := l.acquire(ctx)
	if err != nil || !ok {
		return err
	}
	beat, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	var lost atomic.Bool
	every := max(5000, cfg.TTL*1000/3)
	go func() {
		defer close(done)
		for beat.Err() == nil {
			select {
			case <-beat.Done():
				return
			case <-env.Clock.After(time.Duration(every) * time.Millisecond):
				valid, err := l.extend(beat)
				if err != nil || !valid {
					lost.Store(true)
					return
				}
			}
		}
	}()
	defer func() {
		stop()
		<-done
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		err = l.release(cleanup)
	}()
	result, err := run(ctx, env, eventsub.Options{
		RequestDelay: time.Duration(cfg.Delay) * time.Millisecond, MissingGrace: time.Duration(cfg.Grace) * time.Millisecond,
		UnhealthyRatio: cfg.Ratio, UnhealthyMinCount: cfg.Minimum,
		ShouldContinue: func(pass context.Context) (bool, error) {
			if ctx.Err() != nil || lost.Load() {
				return false, nil
			}
			return l.owned(pass)
		},
	})
	if err != nil {
		// Like the source, a reconciliation error is logged and the next scheduled
		// pass still runs. Startup, acquisition and release failures escape the loop.
		if ctx.Err() == nil && !lost.Load() {
			fields := core.Fields{"worker": worker, "errorCode": fmt.Sprintf("%T", err)}
			var circuit *eventsub.CircuitError
			if errors.As(err, &circuit) {
				fields["errorCode"] = "unhealthy_circuit_breaker"
				fields["unhealthyManaged"] = circuit.Unhealthy
				fields["totalManaged"] = circuit.Total
			}
			env.Log.Error("EventSub reconciliation failed", fields)
		}
		return nil
	}
	env.Log.Info("EventSub reconciliation completed", core.Fields{
		"worker": worker, "activeChannels": result.ActiveChannels, "remoteSubscriptions": result.RemoteSubscriptions,
		"staleLocalRemoved": result.StaleLocalRemoved, "remoteSubscriptionsRemoved": result.RemoteSubscriptionsRemoved,
		"localSubscriptionsSynced": result.LocalSubscriptionsSynced, "subscriptionsCreated": result.SubscriptionsCreated,
		"errors": result.Errors, "errorCount": len(result.Errors)})
	return nil
}
