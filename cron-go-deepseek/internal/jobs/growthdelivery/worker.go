package growthdelivery

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the growth-delivery worker entry point. It drains leased runtime
// outbox rows to the private growth engine; onFailure retry keeps the process
// alive across transient engine/database failures.
func Run(ctx context.Context, env *platform.Env) error {
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Retry,
		Watchdog:    watchdogDelay,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			cfg, err := loadConfig(env.Vars)
			if err != nil {
				return nil, err
			}
			if cfg.Inert {
				return &platform.Runtime{
					Pass: func(ctx context.Context) (platform.Outcome, error) {
						return platform.Outcome{}, nil
					},
					Delay: func(platform.Outcome, error) time.Duration {
						return inertDelay
					},
				}, nil
			}
			store := newGrowthStore(env)
			if err := store.Initialize(ctx); err != nil {
				return nil, err
			}
			store.IdentifyCron()
			service := newService(store, store.Warn)
			return &platform.Runtime{
				Pass:   service.Pass,
				Delay:  service.Delay,
				Health: service.Health,
			}, nil
		},
	})
}
