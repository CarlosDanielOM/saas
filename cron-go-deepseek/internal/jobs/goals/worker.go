package goals

import (
	"context"

	"dimacron/internal/platform"
)

// Run is the goals worker entry point. Every pass settles due fixed deadlines,
// rolling failures and monthly rollover actions, then sleeps five seconds.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig()
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Exit,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			return setupRuntime(ctx, env, cfg)
		},
	})
}
