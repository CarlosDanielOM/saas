package roulettecompletion

import (
	"context"

	"dimacron/internal/platform"
	"dimacron/internal/roulette"
)

// openStore connects lazily through the platform Mongo adapter and ensures the
// roulette_channel deadline indexes.
func openStore(ctx context.Context, env *platform.Env) (roulette.Store, error) {
	return roulette.OpenMongoStore(ctx, env, mongoCaller)
}
