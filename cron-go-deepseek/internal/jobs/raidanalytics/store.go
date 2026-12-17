package raidanalytics

import (
	"context"

	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

// openStore connects lazily through the platform Mongo adapter and returns the
// thin raids analytics store over the caller-labelled database.
func openStore(ctx context.Context, env *platform.Env) (raids.AnalyticsStore, error) {
	db, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	return raids.NewMongoAnalyticsStore(db), nil
}
