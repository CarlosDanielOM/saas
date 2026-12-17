package followdefensebaseline

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/defense"
)

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{Name: "follow-defense-baseline", Prefix: "follow_defense_baseline", BatchMetric: "batch_channels",
		DryRun: `{"worker":"follow-defense-baseline"}`, OnFailure: core.Retry, Watchdog: 30 * time.Second,
		Setup: func(stop context.Context) (core.Runtime, error) { return defense.BaselineRuntime(stop, env) }})
}
