package domain

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func index(fields ...string) mongo.IndexModel {
	keys := bson.D{}
	for _, name := range fields {
		dir := 1
		if name[0] == '-' {
			dir = -1
			name = name[1:]
		}
		keys = append(keys, bson.E{Key: name, Value: dir})
	}
	return mongo.IndexModel{Keys: keys}
}
func unique(fields ...string) mongo.IndexModel {
	idx := index(fields...)
	idx.Options = options.Index().SetUnique(true)
	return idx
}
func partial(filter bson.M, fields ...string) mongo.IndexModel {
	idx := index(fields...)
	idx.Options = options.Index().SetPartialFilterExpression(filter)
	return idx
}
func ttl() mongo.IndexModel {
	idx := index("expiresAt")
	idx.Options = options.Index().SetExpireAfterSeconds(0)
	return idx
}
func journalIndexes() []mongo.IndexModel {
	indexes := []mongo.IndexModel{
		index("type"), index("topic"), index("ownerUserId"), index("channelID"),
		unique("eventKey"), unique("source", "sourceEventId", "type"),
		index("topic", "_id"), index("topic", "source", "_id"), index("channelID", "source", "type", "occurredAt", "_id"),
		index("topic", "-occurredAt", "-_id"),
		partial(bson.M{"dispatchPending": true}, "dispatchPending", "_id"),
		partial(bson.M{"metadata.durableChatHandled": true}, "topic", "metadata.durableChatHandled", "_id"), ttl(),
	}
	for _, k := range []string{"user_id", "chatter_user_id", "from_broadcaster_user_id", "requester_user_id"} {
		name := "payload.event." + k
		indexes = append(indexes, partial(bson.M{"topic": "channel", name: bson.M{"$type": "string"}}, name, "-occurredAt", "-_id"))
	}
	return indexes
}

// The dispatcher establishes uniqueness before starting any children.
func (s *Store) EnsureIndexes(ctx context.Context) error {
	_, err := s.deliveries.Indexes().CreateMany(ctx, []mongo.IndexModel{
		index("consumer"), index("topic"), index("status"), unique("consumer", "eventKey"),
		index("consumer", "status", "nextAttemptAt"), index("consumer", "status", "lockedUntil"),
		index("consumer", "status", "updatedAt", "_id"), ttl(),
	})
	if err != nil {
		return err
	}
	if _, err = s.checkpoints.Indexes().CreateOne(ctx, unique("consumer", "topic")); err != nil {
		return err
	}
	_, err = s.journal.Indexes().CreateMany(ctx, journalIndexes())
	return err
}
