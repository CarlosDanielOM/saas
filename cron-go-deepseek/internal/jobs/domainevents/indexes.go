package domainevents

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// deliveryIndexModels mirrors domain_event_delivery.schema.ts exactly:
// Mongoose's inline consumer/topic/status indexes, the unique delivery
// identity, ready/retry/locked/updated query indexes and the expiresAt TTL.
// Keys are ordered bson.D documents like Mongoose definitions.
func deliveryIndexModels() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "consumer", Value: 1}},
			Options: options.Index().SetName("consumer_1"),
		},
		{
			Keys:    bson.D{{Key: "topic", Value: 1}},
			Options: options.Index().SetName("topic_1"),
		},
		{
			Keys:    bson.D{{Key: "status", Value: 1}},
			Options: options.Index().SetName("status_1"),
		},
		{
			Keys:    bson.D{{Key: "consumer", Value: 1}, {Key: "eventKey", Value: 1}},
			Options: options.Index().SetName("consumer_1_eventKey_1").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "consumer", Value: 1}, {Key: "status", Value: 1}, {Key: "nextAttemptAt", Value: 1}},
			Options: options.Index().SetName("consumer_1_status_1_nextAttemptAt_1"),
		},
		{
			Keys:    bson.D{{Key: "consumer", Value: 1}, {Key: "status", Value: 1}, {Key: "lockedUntil", Value: 1}},
			Options: options.Index().SetName("consumer_1_status_1_lockedUntil_1"),
		},
		{
			Keys:    bson.D{{Key: "consumer", Value: 1}, {Key: "status", Value: 1}, {Key: "updatedAt", Value: 1}, {Key: "_id", Value: 1}},
			Options: options.Index().SetName("consumer_1_status_1_updatedAt_1__id_1"),
		},
		{
			Keys:    bson.D{{Key: "expiresAt", Value: 1}},
			Options: options.Index().SetName("expiresAt_1").SetExpireAfterSeconds(0),
		},
	}
}

// checkpointIndexModels mirrors domain_event_checkpoint.schema.ts.
func checkpointIndexModels() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "consumer", Value: 1}, {Key: "topic", Value: 1}},
			Options: options.Index().SetName("consumer_1_topic_1").SetUnique(true),
		},
	}
}

type indexCreator interface {
	CreateMany(ctx context.Context, models []mongo.IndexModel, opts ...options.Lister[options.CreateIndexesOptions]) ([]string, error)
}

// ensureDomainEventIndexes is idempotent: MongoDB createIndexes accepts the
// same index specification repeatedly, so both dispatcher and standalone
// consumer startup can call it safely.
func ensureDomainEventIndexes(ctx context.Context, deliveries, checkpoints indexCreator) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := deliveries.CreateMany(ctx, deliveryIndexModels()); err != nil {
		return err
	}
	if _, err := checkpoints.CreateMany(ctx, checkpointIndexModels()); err != nil {
		return err
	}
	return nil
}
