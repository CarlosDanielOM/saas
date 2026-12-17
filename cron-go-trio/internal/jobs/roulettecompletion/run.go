package roulettecompletion

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/roulette"
)

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{Name: "roulette-completion", Prefix: "roulette_completion", BatchMetric: "batch_channels",
		DryRun: "roulette-completion: durable Mongo deadlines, no external providers", OnFailure: core.Exit, Watchdog: 20 * time.Second,
		Setup: func(stop context.Context) (core.Runtime, error) {
			db, err := env.Mongo.Database(stop, "roulette-worker")
			if err != nil {
				return core.Runtime{}, err
			}
			service := roulette.New(db, env)
			return core.Runtime{
				Pass: func(pass context.Context) (core.Outcome, error) { return service.SettleDue(pass, stop) },
				Delay: func(o *core.Outcome) time.Duration {
					if o != nil && o.Ready {
						return 0
					}
					return time.Second
				},
			}, nil
		}})
}
