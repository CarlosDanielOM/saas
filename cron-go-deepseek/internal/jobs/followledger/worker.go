package followledger

import (
	"context"
	"errors"

	"dimacron/internal/platform"
)

// Run is the follow-ledger worker entry point: a daily UTC sweep and a
// cron:jobs:queue consumer sharing independent followers/following limiters.
// The baseline custom worker has no watchdog, so Watchdog stays zero.
func Run(ctx context.Context, env *platform.Env) error {
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(cfg, env),
		OnFailure:   platform.Exit,
		Watchdog:    0,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			if env == nil {
				return nil, errors.New("follow-ledger: environment is not configured")
			}
			if env.Cache == nil {
				return nil, errors.New("follow-ledger: cache client is not configured")
			}
			cache, err := env.Cache.Client(ctx, cacheCaller)
			if err != nil {
				return nil, err
			}
			if cache == nil {
				return nil, errors.New("follow-ledger: cache client is not configured")
			}
			if env.Mongo == nil {
				return nil, errors.New("follow-ledger: Mongo client is not configured")
			}
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			if db == nil {
				return nil, errors.New("follow-ledger: Mongo database is not configured")
			}
			st := newStore(env, cache, db)
			svc := NewService(st, cfg)
			svc.Initialize(ctx)
			return &platform.Runtime{
				Pass:  svc.Pass,
				Delay: svc.Delay,
			}, nil
		},
	})
}
