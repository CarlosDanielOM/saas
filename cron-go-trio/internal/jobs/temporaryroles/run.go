// Package temporaryroles runs a single-owner temporary grant expiry loop.
package temporaryroles

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/queue"
	"dimacron/internal/roles"
)

const worker = "temporary_roles"
const caller = "TemporaryRolesWorker"

func announcements(sender ast.ChatSender) roles.Send {
	return func(ctx context.Context, id, text string) error {
		result, err := sender.Send(ctx, id, text, ast.ChatDelivery{Origin: "system"})
		if err != nil {
			return err
		}
		if result.Error {
			fallback := "Failed sending role removal message"
			if text != "" && text[0] >= '0' && text[0] <= '9' {
				fallback = "Failed sending compressed role removal message"
			}
			return errors.New(cmp.Or(result.Message, fallback))
		}
		return nil
	}
}

func Run(ctx context.Context, env *core.Env) error {
	cfg := configure(env)
	if env.HasArg("--dry-run") {
		return cfg.dryRun(env)
	}
	cache, err := env.Redis.Client(ctx, caller)
	if err != nil {
		return err
	}
	db, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return err
	}
	chat, err := commands.New(env)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 7*time.Second)
		defer stop()
		_ = chat.Close(cleanup)
	}()
	client := roles.New(env, db, cache, announcements(chat))
	owner := fmt.Sprintf("%d-%d", os.Getpid(), env.Clock.Now().UnixMilli())
	lock := queue.FromEnv(env, caller).Lock(cfg.key, owner, cfg.ttl)
	return cfg.run(ctx, env, lock, client.Tick)
}

type tick func(context.Context, int, string) error

func (c config) run(ctx context.Context, env *core.Env, lock *queue.Lock, process tick) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		ok, err := lock.Acquire(ctx)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		env.Log.Warn("Another temporary roles worker is active. Waiting for lock.", core.Fields{"worker": worker, "lockKey": c.key, "retryInMs": c.retry.Milliseconds()})
		if err := env.Clock.Sleep(ctx, c.retry); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		if _, err := lock.Release(cleanup); err != nil {
			env.Log.Warn("Failed releasing temporary roles worker lock", core.Fields{"worker": worker})
		}
	}()
	env.Log.Info("Temporary roles worker initialized", core.Fields{"worker": worker, "intervalMs": c.interval.Milliseconds(), "batchSize": c.batch, "runOnStart": c.start, "runOnce": c.once, "lockKey": c.key, "lockTtlSeconds": c.ttl.Seconds()})
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	renewal := queue.StartRenewal(run, env.Clock, c.ttl/3, func(ctx context.Context) (bool, error) {
		ok, err := lock.Extend(ctx)
		if !ok || err != nil {
			cancel()
		}
		return ok, err
	})
	defer renewal.Stop()
	reason := "interval"
	if c.once {
		reason = "run_once"
	} else if c.start {
		reason = "startup"
	}
	for run.Err() == nil {
		if reason == "interval" {
			if err := env.Clock.Sleep(run, c.interval); err != nil {
				if run.Err() != nil {
					break
				}
				return err
			}
		}
		ok, err := lock.Extend(run)
		if err != nil {
			return err
		}
		if !ok {
			return queue.ErrLeaseLost
		}
		err = process(run, c.batch, reason)
		if run.Err() != nil {
			break
		}
		if c.once || err != nil && reason == "startup" {
			return err
		}
		if err != nil {
			env.Log.Error("Error during temporary roles worker tick", core.Fields{"worker": worker})
			if ok, err := lock.Extend(run); err != nil {
				return err
			} else if !ok {
				return queue.ErrLeaseLost
			}
		}
		reason = "interval"
	}
	if ctx.Err() == nil {
		env.Log.Warn("Worker lock is no longer valid. Exiting process to avoid duplicate workers.", core.Fields{"worker": worker, "lockKey": c.key})
		return queue.ErrLeaseLost
	}
	return nil
}
