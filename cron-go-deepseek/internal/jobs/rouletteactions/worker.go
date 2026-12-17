package rouletteactions

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the roulette-actions worker entry point. Each pass snapshots clashes,
// claims up to four due winner actions with a revision CAS before executing
// their frozen AST, and records done/failed without automatic replay.
func Run(ctx context.Context, env *platform.Env) error {
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Exit,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			store, executor, owners, err := openDependencies(ctx, env)
			if err != nil {
				return nil, err
			}
			svc := NewService(store, executor, owners, env.Clock, actionLog(env))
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
