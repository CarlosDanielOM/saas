// Package streammemory runs the durable stream memory queue and its two
// independent UTC schedules. Unlike periodic workers, --once only schedules.
package streammemory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/memory"
	"dimacron/internal/queue"
	"dimacron/internal/twitch"
)

func release(l lock) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _ = l.Release(ctx)
}

func Run(ctx context.Context, env *core.Env) error {
	cfg := readConfig(env)
	if env.HasArg("--dry-run") {
		return cfg.dryRun(env)
	}
	const caller = "StreamMemoryWorker"
	if _, err := env.Redis.Client(ctx, caller); err != nil {
		return err
	}
	db, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return err
	}
	accounts := twitch.New(env)
	if _, err := accounts.SyncAccountsFromDB(ctx); err != nil {
		return err
	}
	q := queue.FromEnv(env, caller)
	owner := fmt.Sprintf("%d-%d", os.Getpid(), env.Clock.Now().UnixMilli())
	lease := q.Lock(cfg.lockKey, owner, cfg.lockTTL)
	for {
		held, err := lease.Acquire(ctx)
		if err != nil {
			return err
		}
		if held {
			break
		}
		if err = env.Clock.Sleep(ctx, cfg.lockRetry); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	defer release(lease)
	schedule := scheduler{env: env, channels: accounts.StreamerIDs, enqueue: q.EnqueueMemoryMaintenance}
	if cfg.start || cfg.once {
		now := env.Clock.Now()
		weekly := schedule.tick(ctx, queue.Weekly, cfg.weekly, now)
		monthly := schedule.tick(ctx, queue.Monthly, cfg.monthly, now)
		if cfg.once || weekly != nil || monthly != nil {
			return errors.Join(weekly, monthly)
		}
	}
	if err := memory.EnsureIndexes(ctx, db); err != nil {
		return err
	}
	worker := consumer{
		env: env, config: cfg, lease: lease, owner: owner, intents: q,
		transport:   q.Transport(queue.StreamMemoryQueueKey, queue.StreamMemoryProcessingKey, queue.StreamMemoryDeadLetterKey, lease),
		channelLock: func(key, owner string, ttl time.Duration) lock { return q.Lock(key, owner, ttl) },
		workflow:    memory.New(env, db).Run,
	}
	stop, cancel := context.WithCancel(ctx)
	work, abort := context.WithCancelCause(context.WithoutCancel(ctx))
	var timers sync.WaitGroup
	timers.Go(func() { schedule.run(stop, queue.Weekly, cfg.weekly) })
	timers.Go(func() { schedule.run(stop, queue.Monthly, cfg.monthly) })
	// Leave a bounded window for a workflow already in flight and its receipt.
	timers.Go(func() { queue.AbortAfterGrace(stop, work, abort, env.Clock, 19*time.Second) })
	defer func() { cancel(); abort(nil); timers.Wait() }()
	return worker.loop(stop, work)
}
