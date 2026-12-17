package growthcommercial

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/growth"
)

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "growth-commercial", Prefix: "growth_commercial", BatchMetric: "batch_events",
		DryRun:    "Growth commercial: Polar billing journal and AI credit receipts to the private growth engine (read only)",
		OnFailure: core.Retry, Watchdog: 90 * time.Second,
		Setup: func(stopping context.Context) (core.Runtime, error) { return growth.Commercial(stopping, env) },
	})
}
