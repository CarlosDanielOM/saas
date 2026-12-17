package growthcommercial

import (
	"context"

	"dimacron/internal/platform"
)

// Run is the growth-commercial worker entry point. It projects the local
// Polar billing journal and fresh AI credit receipts to the private growth
// engine in bounded, durable, read-only passes.
func Run(ctx context.Context, env *platform.Env) error {
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Retry,
		Watchdog:    watchdog,
		Setup:       setup,
	})
}
