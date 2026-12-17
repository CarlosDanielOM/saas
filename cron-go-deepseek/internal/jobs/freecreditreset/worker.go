package freecreditreset

import (
	"context"
	"fmt"
	"time"

	"dimacron/internal/platform"
)

// Run is the free-credit-reset worker entry point.
func Run(ctx context.Context, env *platform.Env) error {
	vars := platform.VarsOf(env)
	if vars.Get("FREE_CREDIT_RESET_ENABLED") == "false" {
		fmt.Println(disabledJSON())
		return nil
	}
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunJSON(cfg),
		OnFailure:   platform.Exit,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			cache, err := env.Cache.Client(ctx, cacheCaller)
			if err != nil {
				return nil, err
			}
			st := newStore(env, cfg, db, cache)
			svc := NewService(Dependencies{
				Users:   st,
				Usage:   st,
				Credits: st,
				Cache:   st,
				Lease:   st,
				Clock:   st,
				Logger:  st,
			}, cfg)
			runOnStart := cfg.RunOnStart || cfg.RunOnce
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					if !runOnStart {
						runOnStart = true
						return platform.Outcome{}, nil
					}
					counters, err := svc.Pass(ctx)
					if err != nil {
						return platform.Outcome{}, err
					}
					return platform.Outcome{Events: counters.Examined, Failed: false}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return cfg.Interval
				},
			}, nil
		},
	})
}
