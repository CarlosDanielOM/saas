package raidsessions

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/raids"
)

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "raid-sessions", Prefix: "raid_sessions", BatchMetric: "batch_items",
		DryRun:    `{"worker":"raid-sessions","batchSize":200}`,
		OnFailure: core.Retry, Watchdog: 20 * time.Second,
		Setup: func(stop context.Context) (core.Runtime, error) {
			db, err := env.Mongo.Database(stop, "raid-sessions")
			if err != nil {
				return core.Runtime{}, err
			}
			env.Log.Info("Raid session worker ready", nil)
			worker := raids.NewSessions(db, env)
			probe := !env.HasArg("--once")
			return core.Runtime{
				Pass: func(ctx context.Context) (core.Outcome, error) { return worker.Tick(ctx, stop, probe) },
				Delay: func(o *core.Outcome) time.Duration {
					if o != nil && o.Ready {
						return 0
					}
					return time.Second
				},
			}, nil
		},
	})
}
