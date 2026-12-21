// Package domainevents runs the durable dispatcher and its isolated consumers.
package domainevents

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/widgetfeed"
)

// A one-time run finishes all healthy work, but still fails when a receipt
// contradicts its event: nothing but an operator can resolve that.
var errAttention = errors.New("domain event receipts need attention")

func Run(ctx context.Context, env *core.Env) error {
	c, err := parse(env)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, d := range definitions {
		if seen[d.ID] || d.Handler == nil {
			return fmt.Errorf("invalid domain consumer registration: %s", d.ID)
		}
		seen[d.ID] = true
	}
	if c.dry {
		return c.describe(env.Stdout)
	}
	if ctx.Err() != nil {
		return nil
	}
	wake := make(signal, 1)
	if c.consumer != "" {
		ipc, err := connectChild(wake)
		if err != nil {
			return err
		}
		defer ipc.close()
		store, err := open(ctx, env, c, c.consumer)
		if err != nil {
			return err
		}
		return consume(ctx, env, c, store, wake, ipc)
	}
	store, err := open(ctx, env, c, "dispatcher")
	if err != nil {
		return err
	}
	if err = store.EnsureIndexes(ctx); err != nil {
		return errors.New("domain event index initialization failed")
	}
	env.Log.Info("Domain event queue ready", core.Fields{"backend": "valkey", "consumers": len(definitions)})
	err = dispatch(ctx, env, c, store, wake)
	if c.once && err != nil && !errors.Is(err, errAttention) {
		return err
	}
	// dispatch waits for all supervised children before this final projection.
	flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), core.CloseTimeout)
	defer cancel()
	if flushErr := store.FlushQueued(flush, definitions); domain.Isolated(flushErr) {
		if c.once {
			err = errAttention
		}
	} else if flushErr != nil {
		if ctx.Err() == nil {
			return errors.New("domain event archive flush failed")
		}
		env.Log.Warn("Domain event archive deferred until restart", nil)
	}
	return err
}
func open(ctx context.Context, env *core.Env, c config, id string) (*domain.Store, error) {
	db, err := env.Mongo.Database(ctx, "DomainEventsWorker:"+id)
	if err != nil {
		return nil, errors.New("domain event database unavailable")
	}
	client, err := env.Redis.Client(ctx, "DomainEventsQueue:"+id)
	if err != nil {
		return nil, errors.New("domain event queue unavailable")
	}
	return domain.OpenQueued(db, client, env, c.batch, c.attempts, c.lease), nil
}

type dispatcher interface {
	DispatchPass(context.Context, []domain.Definition) (domain.DispatchResult, error)
}

func dispatch(ctx context.Context, env *core.Env, c config, store dispatcher, wake signal) error {
	var sup *supervisor
	var completed signal
	if !c.once {
		if c.wakeups {
			completed = make(signal, 1)
		}
		sup = supervise(ctx, env, c, completed)
		defer sup.stop()
		if c.wakeups {
			hints, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { defer close(done); listen(hints, env, wake) }()
			defer func() { cancel(); <-done }()
		}
	}
	env.Log.Info("Domain event dispatcher ready", core.Fields{"consumers": len(definitions), "runOnce": c.once})
	var attention error
	var warned time.Time
	for ctx.Err() == nil {
		endPass := core.BeginWorkerPass(env)
		pass, err := store.DispatchPass(ctx, definitions)
		if domain.Isolated(err) {
			// The pass did the rest of its work, so it counts as any other.
			attention, err = errAttention, nil
			if now := env.Clock.Now(); now.Sub(warned) >= time.Minute {
				warned = now
				env.Log.Warn("Domain event receipts need attention", nil)
			}
		}
		if err == nil && pass.Acknowledged == 0 && pass.Worked {
			endPass(-1, nil) // it admitted or archived, but completed no event
		} else {
			endPass(pass.Acknowledged, err)
		}
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			if c.once {
				return errors.New("domain event dispatch failed")
			}
			env.Log.Warn("Domain event dispatch failed", nil)
			pass.More = false // but still announce what it did admit
		}
		if c.once {
			// Once mode starts readers only after admission to Valkey.
			if err = supervise(ctx, env, c, nil).wait(); err != nil {
				return err
			}
			return attention
		}
		if pass.Wake && c.wakeups {
			sup.wake()
		}
		if !pass.More {
			wait := c.poll
			if pass.Again > 0 {
				wait = min(wait, pass.Again)
			}
			wake.waitOr(ctx, env.Clock, wait, completed)
		}
	}
	return nil
}

type drainer interface {
	Drain(context.Context, domain.Definition, domain.Runtime) (domain.DrainResult, error)
}

func consume(ctx context.Context, env *core.Env, c config, store drainer, wake signal, rt domain.Runtime) error {
	def := *lookup(c.consumer)
	switch c.consumer {
	case "channel-goals-v1", "goal-custom-contributions-v1", "overlay-interactions-v1":
		var flush func(context.Context) error
		ctx, flush = widgetfeed.WithPending(ctx)
		defer closeConsumer(ctx, env, c, flush)
	}
	if closeFn := consumerCloser(env, c.consumer); closeFn != nil {
		defer closeConsumer(ctx, env, c, closeFn)
	}
	for ctx.Err() == nil {
		rt.Report("draining", nil)
		r, err := store.Drain(ctx, def, rt)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			if c.once {
				return errors.New("domain event consumer drain failed")
			}
			env.Log.Warn("Domain event consumer failed", core.Fields{"consumer": def.ID})
		} else {
			if r.Ready+r.Scanned > 0 {
				env.Log.Info("Domain event drain completed", core.Fields{"worker": def.ID, "ready": r.Ready, "scanned": r.Scanned, "succeeded": r.Succeeded, "skipped": r.Skipped, "alreadyComplete": r.AlreadyComplete, "retried": r.Retried, "dead": r.Dead, "deferred": r.Deferred})
				if !c.once {
					rt.Report("completed", nil)
				}
			}
			if r.Ready >= c.batch || r.Scanned >= c.batch {
				continue
			}
			if c.once {
				rt.Report("drained", nil)
				return nil
			}
		}
		rt.Report("polling", nil)
		wake.wait(ctx, env.Clock, c.poll)
	}
	return nil
}
