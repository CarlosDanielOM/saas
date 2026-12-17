package temporaryroles

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the temporary-roles worker entry point. It holds the distributed
// worker lock for the process lifetime, removes expired temporary VIPs and
// moderators, enqueues removal announcements and flushes them for live channels.
func Run(ctx context.Context, env *platform.Env) error {
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	var svc *Service
	runErr := platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(env, cfg),
		OnFailure:   platform.Exit,
		Watchdog:    0,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			cache, err := env.Cache.Client(ctx, cacheCaller)
			if err != nil {
				return nil, err
			}
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			st := newStore(env, cache, db, cfg)
			svc = NewService(st, cfg)
			if err := svc.Initialize(ctx); err != nil {
				return nil, err
			}
			svc.LogInitialized(ctx)
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					result, err := svc.Pass(ctx)
					if err != nil {
						return platform.Outcome{}, err
					}
					return platform.Outcome{Events: result.Events}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return svc.Delay(outcome, err)
				},
			}, nil
		},
	})
	if svc != nil && svc.HasLock() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), releaseLockTimeout)
		releaseErr := svc.Release(releaseCtx)
		cancel()
		if releaseErr != nil && runErr == nil {
			runErr = releaseErr
		}
	}
	return runErr
}
