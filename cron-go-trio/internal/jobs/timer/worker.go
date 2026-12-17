// Package timer schedules recurring chat timers independently of offline
// availability recovery. Neither loop is the bot's deferred AST timer queue.
package timer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/growth"
	"dimacron/internal/timers"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
)

type cache interface {
	Do(context.Context, ...any) *redis.Cmd
}

type worker struct {
	env *core.Env
	settings
	cache cache
	owner string
	tick  func(context.Context) error
}

func Run(ctx context.Context, env *core.Env) (err error) {
	cfg := readSettings(env)
	if env.HasArg("--dry-run") {
		return cfg.dryRun(env)
	}
	owner := fmt.Sprintf("%d-%d", os.Getpid(), env.Clock.Now().UnixMilli())
	cache, err := env.Redis.Client(ctx, "TimerWorker")
	if err != nil {
		return err
	}
	if _, err = env.Mongo.Database(ctx, "TimerWorker"); err != nil {
		return err
	}
	client, err := commands.New(env)
	if err != nil {
		return err
	}
	events := growth.New(env)
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, client.Close(closing), events.Close(closing))
	}()
	tw := twitch.New(env).WithCaller("timer")
	restore := timers.NewAvailability(env, tw)
	recoverDue := func(ctx context.Context) {
		if err := restore.Recover(ctx); err != nil && ctx.Err() == nil {
			env.Log.Error("Availability recovery will retry", nil)
		}
	}
	recoverDue(ctx)
	if !cfg.once {
		stop := startRecovery(ctx, env.Clock, recoverDue)
		defer stop()
	}
	// SyncAccountsFromDB already logs a failed hydration. Individual account
	// reads still get to use the fenced cache and lazy Mongo hydration.
	_, _ = tw.SyncAccountsFromDB(ctx)
	timersTick := tick{env: env, cache: cache, account: tw.Account, render: client.RenderSpecial, delivery: client.Delivery,
		activity: client.Activity, delivered: events.RecordTimerDelivered}
	w := worker{env: env, settings: cfg, cache: cache, owner: owner, tick: timersTick.run}
	err = w.schedule(ctx)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

func startRecovery(parent context.Context, clock core.Clock, recoverDue func(context.Context)) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	const period = 2 * time.Second
	next := clock.Now().Add(period)
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if clock.Sleep(ctx, max(0, next.Sub(clock.Now()))) != nil || ctx.Err() != nil {
				return
			}
			recoverDue(ctx)
			// Keep the original interval phase and skip firings during recovery.
			next = next.Add((max(0, clock.Now().Sub(next))/period + 1) * period)
		}
	}()
	return func() { cancel(); <-done }
}

const refreshScript = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("EXPIRE", KEYS[1], ARGV[2]) end return 0`
const releaseScript = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end return 0`

func (w *worker) refresh(ctx context.Context) (bool, error) {
	n, err := w.cache.Do(ctx, "EVAL", refreshScript, 1, w.lock, w.owner, doc.FormatNumber(w.ttl)).Int64()
	return n == 1, err
}

func (w *worker) runLocked(ctx context.Context) error {
	valid, err := w.refresh(ctx)
	if err != nil {
		return err
	}
	if !valid {
		return errors.New("Worker lock lost; another timer worker appears active")
	}
	return w.tick(ctx)
}

func (w *worker) schedule(ctx context.Context) (err error) {
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reply, err := w.cache.Do(ctx, "SET", w.lock, w.owner, "NX", "EX", doc.FormatNumber(w.ttl)).Text()
		if err == nil && reply == "OK" {
			break
		}
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		if attempt == 0 {
			w.env.Log.Warn("Another timer worker is active. Waiting for lock.", core.Fields{"lockKey": w.lock, "retryInMs": w.retry})
		}
		if err = w.env.Clock.Sleep(ctx, delay(w.retry)); err != nil {
			return err
		}
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		releaseErr := w.cache.Do(closeCtx, "EVAL", releaseScript, 1, w.lock, w.owner).Err()
		err = errors.Join(err, releaseErr)
	}()
	if w.once || w.start {
		if err = w.runLocked(ctx); err != nil || w.once {
			return err
		}
	}
	for ctx.Err() == nil {
		if err = w.env.Clock.Sleep(ctx, delay(w.interval)); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = w.runLocked(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.env.Log.Error("Error during timer tick", nil)
			valid, checkErr := w.refresh(ctx)
			if checkErr != nil {
				return checkErr
			}
			if !valid {
				w.env.Log.Warn("Worker lock is no longer valid. Exiting process to avoid duplicate workers.", core.Fields{"lockKey": w.lock})
				return nil
			}
		}
	}
	return nil
}
