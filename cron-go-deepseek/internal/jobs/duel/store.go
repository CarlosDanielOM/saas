package duel

import (
	"context"
	"errors"

	"dimacron/internal/duels"
	"dimacron/internal/platform"
	"dimacron/internal/widgetfeed"
)

// openDependencies connects lazily through the platform adapters and builds
// the shared duel completion adapters.
func openDependencies(ctx context.Context, env *platform.Env) (*duels.MongoStore, *duels.EnvTwitch, *widgetfeed.Publisher, error) {
	if env == nil || env.Mongo == nil {
		return nil, nil, nil, errors.New("duel: Mongo client is unavailable")
	}
	db, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, nil, nil, err
	}
	if db == nil {
		return nil, nil, nil, errors.New("duel: Mongo database is unavailable")
	}
	store := duels.NewMongoStore(db)
	twitch := duels.NewEnvTwitch(env)
	publisher := widgetfeed.NewEnvPublisher(env)
	return store, twitch, publisher, nil
}
