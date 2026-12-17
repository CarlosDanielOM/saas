package platform

import (
	"context"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Mongo returns process-wide lazy MongoDB databases. Connections use MONGO_URI
// and a failed attempt is forgotten so the next call can retry.
type Mongo interface {
	Database(ctx context.Context, caller string) (*mongo.Database, error)
}

// Cache returns the process-wide lazy Valkey/Redis client. Connections use the
// historical DRAGONFLY_* variables and a failed attempt is forgotten.
type Cache interface {
	Client(ctx context.Context, caller string) (redis.UniversalClient, error)
}
