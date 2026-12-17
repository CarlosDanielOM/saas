package followdefensebaseline

import (
	"context"
	"testing"

	wt "dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/description"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
)

// Three concurrent aggregates must each get a private reply queue. No
// historical samples means the worker publishes a disabled attack threshold.
type noHistory struct{ *drivertest.MockDeployment }

func (noHistory) SelectServer(context.Context, description.ServerSelector) (driver.Server, error) {
	return drivertest.NewMockDeployment(bson.D{{Key: "ok", Value: 1}, {Key: "cursor", Value: bson.M{
		"id": int64(0), "ns": "offline.history", "firstBatch": bson.A{},
	}}}), nil
}

func stores(t *testing.T, r *wt.Rig, hook func(redis.Cmder) error) {
	t.Helper()
	r.Cache(t, hook)
	opts := options.Client()
	opts.Deployment = noHistory{drivertest.NewMockDeployment()}
	mongoClient, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mongoClient.Disconnect(context.Background()) })
	db := mongoClient.Database("offline")
	r.Env.Mongo = wt.DatabaseFunc(func(context.Context, string) (*mongo.Database, error) { return db, nil })
}
