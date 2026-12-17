package duel

import (
	"context"

	"dimacron/internal/duels"
	"dimacron/internal/platform"
)

// Run is the duel worker entry point. It settles durable battle deadlines,
// announcements, timeouts and moderator restorations every 500 ms and flushes
// pending widget publishes on a clean exit.
func Run(ctx context.Context, env *platform.Env) error {
	var service *Service
	runErr := platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Exit,
		Watchdog:    0,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			store, twitch, publisher, err := openDependencies(ctx, env)
			if err != nil {
				return nil, err
			}
			completion := duels.NewCompletionService(store, twitch, twitch, twitch, publisher, env.Clock, env.Log)
			service = NewService(completion, publisher)
			return &platform.Runtime{
				Pass:  service.Pass,
				Delay: service.Delay,
			}, nil
		},
	})
	if runErr != nil {
		return runErr
	}
	if env != nil && hasArg(env.Args, "--dry-run") {
		return nil
	}
	if service != nil {
		service.Flush()
	}
	return nil
}
