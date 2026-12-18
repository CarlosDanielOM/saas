// Package creditgifts runs the credit-gifts worker: one bounded gift stage per
// pass, a durable lease per gift and a one second pause between passes.
package creditgifts

import (
	"context"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/billing"
	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/gifts"
	"dimacron/internal/polar"
)

// Watchdog is shorter than the durable lease: a hung stage dies before
// another process may claim the gift.
const Watchdog = 90 * time.Second

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "credit-gifts", Prefix: "credit_gifts", BatchMetric: "batch_items",
		DryRun:    `{"worker":"credit-gifts"}`,
		OnFailure: core.Retry, Watchdog: Watchdog,
		Setup: func(stop context.Context) (core.Runtime, error) {
			db := gifts.Database(env, "credit-gifts")
			if _, err := db(stop); err != nil {
				return core.Runtime{}, err
			}
			client, err := commands.New(env)
			if err != nil {
				return core.Runtime{}, err
			}
			proc := newProcessor(env, gifts.NewStore(db, env.Clock.Now), client.Activity)
			env.Log.Info("Credit gift worker ready", nil)
			return core.Runtime{
				Pass:  func(ctx context.Context) (core.Outcome, error) { return Pass(ctx, proc) },
				Delay: Delay, Close: client.Close,
			}, nil
		},
	})
}

func newProcessor(env *core.Env, store gifts.Store, activity ast.ActivityRecorder) *gifts.Processor {
	return &gifts.Processor{
		Env:      env,
		Store:    store,
		Provider: gifts.NewProvider(env),
		Now:      env.Clock.Now,
		Token:    gifts.NewUUID,
		SendChat: giftChat(env, activity),
		Refresh:  gifts.NewRefresh(store, polar.NewCache(env, "credit-gift-delivery"), gifts.BillingReader(billing.New(env))),
		Log:      env.Log,
	}
}

// Pass processes at most one gift.
func Pass(ctx context.Context, proc *gifts.Processor) (core.Outcome, error) {
	r, err := proc.ProcessOne(ctx)
	out := core.Outcome{Failed: r.Failed}
	if r.Processed {
		out.Events = 1
	}
	return out, err
}

// Delay is the source's fixed one second wait after every pass, including
// failed ones; per-gift pacing lives in nextAttemptAt.
func Delay(*core.Outcome) time.Duration { return time.Second }
