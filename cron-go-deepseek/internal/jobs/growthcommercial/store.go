package growthcommercial

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"
)

// commercialBackend is the bounded growth client surface this job needs.
type commercialBackend interface {
	Heartbeat(ctx context.Context) error
	SyncCommercial(ctx context.Context, startedAt time.Time, budget time.Duration) (platform.GrowthCommercial, error)
	CommercialHealth(ctx context.Context) (map[string]any, error)
}

// openDatabase establishes the worker's Mongo connection before the first pass,
// using the same caller name as the TS worker.
func openDatabase(ctx context.Context, env *platform.Env) error {
	if env == nil || env.Mongo == nil {
		return errors.New("growth database unavailable")
	}
	_, err := env.Mongo.Database(ctx, mongoCaller)
	return err
}

func newBackend(env *platform.Env) commercialBackend {
	return growth.New(env)
}
