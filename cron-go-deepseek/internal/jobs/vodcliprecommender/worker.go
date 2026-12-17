package vodcliprecommender

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the vod-clip-recommender worker entry point. It owns the worker lock
// for the process lifetime, consumes durable clip queue jobs, reconciles
// recoverable recommendations, and releases the lock on shutdown.
func Run(ctx context.Context, env *platform.Env) error {
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	return platform.Run(runCtx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      cfg.DryRunJSON(),
		OnFailure:   platform.Exit,
		Setup: func(setupCtx context.Context, setupEnv *platform.Env) (*platform.Runtime, error) {
			db, err := setupEnv.Mongo.Database(setupCtx, mongoCaller)
			if err != nil {
				return nil, err
			}
			cache, err := setupEnv.Cache.Client(setupCtx, cacheCaller)
			if err != nil {
				return nil, err
			}
			st := newStore(setupEnv, cfg, db, cache)
			svc := NewService(st.serviceDependencies(cancel), cfg)
			if err := svc.AcquireLock(setupCtx); err != nil {
				return nil, err
			}
			svc.StartHeartbeat()
			if err := svc.Initialize(setupCtx); err != nil {
				_ = svc.Shutdown()
				return nil, err
			}
			return &platform.Runtime{
				Pass: func(passCtx context.Context) (platform.Outcome, error) {
					return svc.Pass(passCtx)
				},
				Delay: func(platform.Outcome, error) time.Duration {
					return 0
				},
			}, nil
		},
	})
}
