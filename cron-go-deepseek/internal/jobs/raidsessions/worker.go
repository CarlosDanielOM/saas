package raidsessions

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the raid-sessions worker entry point. The whole tick finishes inside
// the 60 s moderation request lease; failures are logged and retried.
func Run(ctx context.Context, env *platform.Env) error {
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Retry,
		Watchdog:    watchdog,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			store, cache, err := openDependencies(ctx, env)
			if err != nil {
				return nil, err
			}
			probe := !platform.HasArg(env.Args, "--once")
			svc := NewService(store, cache, env.Clock)
			if env.Log != nil {
				_ = env.Log.Log(ctx, platform.LogLevelInfo, workerName, readyLog, nil, platform.LogOptions{
					Destination: platform.LogDestinationConsole,
				})
			}
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					return svc.Pass(ctx, probe)
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return svc.Delay(outcome, err)
				},
			}, nil
		},
	})
}
