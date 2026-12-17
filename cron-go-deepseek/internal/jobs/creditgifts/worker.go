package creditgifts

import (
	"context"

	"dimacron/internal/platform"
)

// Run is the credit-gifts worker entry point. It connects MongoDB at startup,
// logs "Credit gift worker ready", and lets platform.Run own the 1 second tick,
// 90 second pass watchdog, --once and --dry-run behavior. A failed tick is
// logged and retried after 1 second by the service.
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
			processor, err := newProcessor(ctx, env)
			if err != nil {
				return nil, err
			}
			svc := NewService(processor, processor)
			return &platform.Runtime{
				Pass:  svc.Pass,
				Delay: svc.Delay,
			}, nil
		},
	})
}
