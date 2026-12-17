package followdefensebaseline

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the follow-defense-baseline worker entry point.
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
				_ = env.Log.Log(ctx, platform.LogLevelInfo, workerName, "Follow defense baseline worker ready",
					map[string]any{}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			}
			svc := NewService(newStore(env, db))
			backoff := platform.BurstBackoff(8)
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					phases := map[string]float64{}
					// A failed refresh keeps its retry receipt in the due set;
					// report the phases that did run.
					events, err := svc.Process(ctx, phases)
					if err != nil {
						if env.Log != nil {
							_ = env.Log.Log(ctx, platform.LogLevelError, workerName,
								"Follow defense baseline refresh failed:",
								map[string]any{"error": err.Error()},
								platform.LogOptions{Destination: platform.LogDestinationConsole})
						}
						return platform.Outcome{Events: 0, Phases: phases, Failed: true}, nil
					}
					return platform.Outcome{Events: events, Phases: phases}, nil
				},
				// Drain due channels back to back, but pause after every eighth
				// so a burst cannot monopolize the databases.
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					if err != nil {
						return backoff(nil)
					}
					copied := outcome
					return backoff(&copied)
				},
				Health: svc.Health,
			}, nil
		},
	})
}
