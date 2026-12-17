package widgets

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the widgets worker entry point: durable draws and Twitch poll AST;
// indexed deadlines. Errors stop the process so the supervisor restarts it.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig()
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Exit,
		Setup: func(setupCtx context.Context, env *platform.Env) (*platform.Runtime, error) {
			client, err := openClient(setupCtx, env)
			if err != nil {
				return nil, err
			}
			svc := NewService(client, cfg)
			return &platform.Runtime{
				Pass:  svc.Pass,
				Delay: func(outcome platform.Outcome, err error) time.Duration { return svc.Delay(outcome, err) },
			}, nil
		},
	})
}
