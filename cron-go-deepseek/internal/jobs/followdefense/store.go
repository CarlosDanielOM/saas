package followdefense

import (
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/defense"
	"dimacron/internal/platform"
)

// newService is the thin job adapter to the shared production service.
func newService(env *platform.Env, db *mongo.Database, config defense.ProcessingConfig) (*defense.Service, error) {
	return defense.NewPlatformService(env, db, config)
}
