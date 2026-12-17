package raidanalytics

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/raids"
)

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "raid-analytics", Prefix: "raid_analytics", BatchMetric: "batch_channels",
		DryRun:    "Raid analytics: one channel per pass, bounded follow-count refresh",
		OnFailure: core.Exit,
		Setup: func(stop context.Context) (core.Runtime, error) {
			db, err := env.Mongo.Database(stop, "raid-analytics")
			if err != nil {
				return core.Runtime{}, err
			}
			worker := raids.NewAnalytics(db, env.Clock)
			idle := core.IdleBackoff()
			return core.Runtime{
				Pass:   func(ctx context.Context) (core.Outcome, error) { return worker.Project(ctx, env.Clock.Now()) },
				Delay:  func(o *core.Outcome) time.Duration { return idle(o != nil && o.Ready) },
				Health: worker.Health,
			}, nil
		},
	})
}
