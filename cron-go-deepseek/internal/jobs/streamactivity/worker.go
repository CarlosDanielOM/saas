package streamactivity

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the stream-activity worker entry point. A failed batch keeps its
// checkpoint and exits so the supervisor restarts the worker, which replays
// the same persisted batch sequence.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig()
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Exit,
		Watchdog:    cfg.Watchdog,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			store := newStore(env, db)
			service := NewService(store, env.Clock, cfg)
			idle := platform.IdleBackoff()
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					result, err := service.Pass(ctx)
					if err != nil {
						return platform.Outcome{}, err
					}
					return platform.Outcome{Events: result.Events}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					if err != nil {
						return idle(false)
					}
					return idle(outcome.Events > 0)
				},
				Health: service.Health,
			}, nil
		},
	})
}
