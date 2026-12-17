package raidsessions

import (
	"context"

	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

// openDependencies connects lazily through the platform adapters.
func openDependencies(ctx context.Context, env *platform.Env) (raids.SessionStore, raids.DefenseCache, error) {
	db, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, nil, err
	}
	client, err := env.Cache.Client(ctx, mongoCaller)
	if err != nil {
		return nil, nil, err
	}
	return raids.NewMongoSessionStore(db), raids.NewRedisDefenseCache(client), nil
}
