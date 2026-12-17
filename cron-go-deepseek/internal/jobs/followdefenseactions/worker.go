package followdefenseactions

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the follow-defense-actions worker entry point.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig()
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Retry,
		Watchdog:    cfg.Watchdog,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			if env.Log != nil {
				_ = env.Log.Log(ctx, platform.LogLevelInfo, workerName, "Follow defense action worker ready",
					map[string]any{}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			}
			svc := NewService(newStore(env, db))
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					result, err := svc.Pass(ctx)
					if err != nil {
						if ctx != nil && ctx.Err() != nil {
							return platform.Outcome{}, err
						}
						if env.Log != nil {
							_ = env.Log.Log(ctx, platform.LogLevelError, workerName,
								"Follow defense action tick failed:",
								map[string]any{"error": err.Error()},
								platform.LogOptions{Destination: platform.LogDestinationConsole})
						}
						events := 0
						if result.Busy {
							events = 1
						}
						return platform.Outcome{Events: events, Failed: true}, nil
					}
					events := 0
					if result.Busy {
						events = 1
					}
					return platform.Outcome{Events: events}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					if err != nil {
						return svc.PollDelay()
					}
					if outcome.Failed && outcome.Events == 0 {
						return svc.PollDelay()
					}
					if outcome.Events > 0 {
						return busyDelay
					}
					return svc.PollDelay()
				},
			}, nil
		},
	})
}
