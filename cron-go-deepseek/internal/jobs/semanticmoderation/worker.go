package semanticmoderation

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the semantic-moderation worker entry point. Per-task errors are
// logged and the loop stays alive; startup failures exit nonzero.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig(env)
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Retry,
		Watchdog:    cfg.Watchdog,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			st, err := openStore(ctx, env, cfg)
			if err != nil {
				return nil, err
			}
			if env != nil && env.Log != nil {
				_ = env.Log.Log(ctx, platform.LogLevelInfo, workerName, "semantic-moderation: ready", nil, platform.LogOptions{
					Destination: platform.LogDestinationConsole,
				})
			}
			svc := NewService(st, env.Clock, cfg)
			once := false
			if env != nil {
				once = hasArg(env.Args, "--once")
			}
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					return runLoop(ctx, env, svc, cfg, once), nil
				},
				Delay: func(platform.Outcome, error) time.Duration {
					return 0
				},
			}, nil
		},
	})
}
