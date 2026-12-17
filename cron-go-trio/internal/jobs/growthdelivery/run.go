package growthdelivery

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/growth"
)

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "growth-delivery", Prefix: "growth_delivery", BatchMetric: "batch_events",
		DryRun:    "Growth delivery: leased runtime events to the private growth engine",
		OnFailure: core.Retry, Watchdog: 75 * time.Second,
		Setup: func(stopping context.Context) (core.Runtime, error) { return growth.Delivery(stopping, env) },
	})
}
