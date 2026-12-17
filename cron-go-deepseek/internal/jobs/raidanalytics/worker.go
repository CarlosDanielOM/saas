package raidanalytics

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the raid-analytics worker entry point. A failed projection exits the
// process so the channel stays queued with its error state and a fresh
// process retries it.
func Run(ctx context.Context, env *platform.Env) error {
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Exit,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			store, err := openStore(ctx, env)
			if err != nil {
				return nil, err
			}
			svc := NewService(store, env.Clock)
			idle := platform.IdleBackoff()
			return &platform.Runtime{
				Pass: svc.Pass,
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return svc.Delay(idle, outcome, err)
				},
				Health: svc.Health,
			}, nil
		},
	})
}
