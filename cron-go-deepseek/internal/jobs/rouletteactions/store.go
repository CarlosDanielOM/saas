package rouletteactions

import (
	"context"

	"dimacron/internal/commands"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/roulette"
)

func openDependencies(ctx context.Context, env *platform.Env) (roulette.Store, roulette.Executor, roulette.OwnerLookup, error) {
	store, err := roulette.OpenMongoStore(ctx, env, mongoCaller)
	if err != nil {
		return nil, nil, nil, err
	}
	engine, err := commands.New(env)
	if err != nil {
		return nil, nil, nil, err
	}
	return store, engine, ownerLookup{client: twitch.New(env)}, nil
}

type ownerLookup struct {
	client *twitch.Client
}

func (l ownerLookup) GetOwner(ctx context.Context, channelID string) (*roulette.OwnerAccount, error) {
	if l.client == nil {
		return nil, nil
	}
	account, err := l.client.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, nil
	}
	return &roulette.OwnerAccount{
		ID:       account.ID,
		Name:     account.Name,
		PlanTier: account.PlanTier,
	}, nil
}

func actionLog(env *platform.Env) roulette.LogFunc {
	if env == nil || env.Log == nil {
		return nil
	}
	return func(ctx context.Context, level, message string, fields map[string]any) {
		_ = env.Log.Log(ctx, level, workerName, message, fields, platform.LogOptions{
			Destination: platform.LogDestinationConsole,
		})
	}
}
