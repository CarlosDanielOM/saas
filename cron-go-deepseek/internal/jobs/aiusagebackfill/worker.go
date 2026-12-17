package aiusagebackfill

import (
	"context"

	"dimacron/internal/platform"
)

// Run is the ai-usage-backfill worker entry point. It keeps the daily sweep,
// consumer lease and sequential Polar backfill queue; a failed pass exits so
// the supervisor restarts the worker and interrupted processing is reclaimed.
func Run(ctx context.Context, env *platform.Env) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if platform.VarsOf(env).Get("AI_USAGE_BACKFILL_ENABLED") == "false" {
		logDisabled(ctx, env)
		return nil
	}
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	state := &runState{}
	runErr := platform.Run(runCtx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(cfg),
		OnFailure:   platform.Exit,
		Setup: func(setupCtx context.Context, setupEnv *platform.Env) (*platform.Runtime, error) {
			return setupRuntime(setupCtx, setupEnv, cfg, cancel, state, openStore)
		},
	})
	cancel()
	return finishRun(ctx, state, runErr)
}
