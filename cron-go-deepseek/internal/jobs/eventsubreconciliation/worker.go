package eventsubreconciliation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/eventsub"
	"dimacron/internal/platform"
)

// Run is the eventsub-reconciliation worker entry point. It reconciles the
// channel's Twitch EventSub subscriptions under a Redis lock on the configured
// interval, with circuit-breaker protection and missing-subscription grace.
func Run(ctx context.Context, env *platform.Env) error {
	if !isEnabled(env) {
		_, _ = fmt.Fprintln(os.Stdout, disabledText())
		return nil
	}
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(cfg),
		OnFailure:   platform.Retry,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			if env.Mongo == nil {
				return nil, errors.New("eventsub reconciliation: mongo is not configured")
			}
			if env.Cache == nil {
				return nil, errors.New("eventsub reconciliation: cache is not configured")
			}
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			if directory, ok := env.Twitch.(eventsub.AccountDirectory); ok && directory != nil {
				_, _ = directory.GetTwitchAccountsFromDB(ctx)
			}
			cache, err := env.Cache.Client(ctx, cacheCaller)
			if err != nil {
				return nil, err
			}
			st := newStore(env, db, cache)
			client := eventsub.NewClient(env, st)
			service := NewService(cfg, st, client, env.Log, env.Clock)
			service.Initialize()
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					return service.Pass(ctx)
				},
				Delay: func(outcome platform.Outcome, passErr error) time.Duration {
					return service.Delay(outcome, passErr)
				},
			}, nil
		},
	})
}
