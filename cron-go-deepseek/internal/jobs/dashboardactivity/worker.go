package dashboardactivity

import (
	"context"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/platform"
)

// Run is the dashboard-activity worker entry point. Projection and both summary
// refreshes share one retry-on-failure loop with a 40 s watchdog so no stalled
// operation can outlive its 60 s lease.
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
			store := newStore(env, db)
			var cache activity.EmoteCache
			if env.Cache != nil {
				cache = &emoteCacheAdapter{env: env}
			}
			catalog := activity.NewCatalogLoader(cache, env.Twitch, env.Clock)
			service := NewService(store, catalog, env.Clock, cfg)
			once := platform.HasArg(env.Args, "--once")
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					result, err := service.Pass(ctx, once)
					if err != nil {
						return platform.Outcome{}, err
					}
					return platform.Outcome{Events: result.Events, Ready: result.Ready}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					if err == nil && outcome.Ready {
						return 0
					}
					return cfg.IdleDelay
				},
			}, nil
		},
	})
}
