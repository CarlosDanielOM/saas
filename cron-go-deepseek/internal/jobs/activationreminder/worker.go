package activationreminder

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the activation-reminder worker entry point. It sweeps eligible
// unactivated users once per UTC day at 00:00 (and immediately on startup unless
// ACTIVATION_REMINDER_RUN_ON_START is exactly "false"); --once always sweeps.
func Run(ctx context.Context, env *platform.Env) error {
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(env, cfg),
		OnFailure:   platform.Exit,
		Watchdog:    watchdog,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			cache, err := env.Cache.Client(ctx, cacheCaller)
			if err != nil {
				return nil, err
			}
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			st := newStore(env, cache, db, cfg.LockKey)
			svc := NewService(st, cfg)
			mode := "scheduler"
			if cfg.RunOnce {
				mode = "once"
			}
			st.Log(ctx, "info", "Activation reminder worker initialized", map[string]any{
				"mode":         mode,
				"runOnStart":   cfg.RunOnStart,
				"reminderDays": cfg.ReminderDays,
				"batchSize":    cfg.BatchSize,
			})
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					result, err := svc.Pass(ctx)
					if err != nil {
						return platform.Outcome{}, err
					}
					return platform.Outcome{Events: result.Events}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return svc.Delay()
				},
			}, nil
		},
	})
}
