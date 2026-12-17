package roulettecompletion

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the roulette-completion worker entry point. Each pass drains up to 100
// due deadlines by compare-and-set; storage failures exit so the supervisor
// restarts the worker and the next due document is settled on retry.
func Run(ctx context.Context, env *platform.Env) error {
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Exit,
		Watchdog:    watchdog,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			store, err := openStore(ctx, env)
			if err != nil {
				return nil, err
			}
			svc := NewService(store, env.Clock)
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					return svc.Pass(ctx)
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return svc.Delay(outcome, err)
				},
			}, nil
		},
	})
}
