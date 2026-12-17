package chatlogretention

import (
	"context"
	"fmt"
	"os"
	"time"

	"dimacron/internal/integrations/qdrant"
	"dimacron/internal/platform"
)

const disabledText = `{"worker":"chat_log_retention","message":"Chat log retention worker disabled","enabled":false}`

// Run is the chat-log-retention worker entry point. It deletes chat logs older
// than each channel's tier retention once a day at 00:00 UTC, one channel per
// bounded pass, catching up on a missing today's run at startup when fewer
// than three starts were already recorded.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig(env)
	if !cfg.Enabled {
		_, _ = fmt.Fprintln(os.Stdout, disabledText)
		return nil
	}
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(cfg.RunOnStart),
		OnFailure:   platform.Retry,
		Watchdog:    cfg.Watchdog,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			if _, err := env.Mongo.Database(ctx, mongoCaller); err != nil {
				return nil, err
			}
			client, err := qdrant.NewClient(env.Vars, env.HTTP)
			if err != nil {
				return nil, err
			}
			collections, err := client.CollectionNames(ctx)
			if err != nil {
				return nil, err
			}
			if env.Log != nil {
				_ = env.Log.Log(ctx, platform.LogLevelInfo, prefix,
					"Connected to Qdrant from "+qdrantCaller, map[string]any{},
					platform.LogOptions{Destination: platform.LogDestinationConsole})
				_ = env.Log.Log(ctx, platform.LogLevelInfo, prefix,
					fmt.Sprintf("%d collections found", len(collections)), map[string]any{},
					platform.LogOptions{Destination: platform.LogDestinationConsole})
			}
			cache, err := env.Cache.Client(ctx, cacheCaller)
			if err != nil {
				return nil, err
			}
			st := newStore(env, cache, client)
			svc := NewService(st, cfg)
			svc.Initialize(ctx, cfg.RunOnStart)
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					result, err := svc.Pass(ctx)
					if err != nil {
						return platform.Outcome{}, err
					}
					return platform.Outcome{Events: result.Events, Failed: result.Failed}, nil
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return svc.Delay(PassResult{Events: outcome.Events, Failed: outcome.Failed}, err)
				},
				Health: svc.Health,
			}, nil
		},
	})
}
