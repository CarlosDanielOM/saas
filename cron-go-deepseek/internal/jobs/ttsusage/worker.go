package ttsusage

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the tts-usage worker entry point. Every row stays in MongoDB until
// Polar has its event, so a failed pass is simply retried.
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
			st := newStore(env, db, cfg.LookupTimeout)
			svc := NewService(st, cfg.BatchSize)

			lastMore := false
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					result, err := svc.Pass(ctx)
					if err != nil {
						lastMore = false
						return platform.Outcome{}, err
					}
					lastMore = result.More
					return platform.Outcome{Events: result.Events, Failed: result.Failed}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					if err == nil && lastMore && !outcome.Failed {
						return 0
					}
					return cfg.Interval
				},
				Health: svc.Health,
			}, nil
		},
	})
}
