package goals

import (
	"context"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// NewPass initializes the contribution indexes once. Stream the finite set of
// channel IDs on each pass, finishing the in-flight channel on shutdown.
func NewPass(stop context.Context, env *core.Env, deliver Deliver) (func(context.Context) (core.Outcome, error), error) {
	db, err := env.Mongo.Database(stop, "goals-completion")
	if err != nil {
		return nil, err
	}
	_, err = db.Collection("goal_contributions").Indexes().CreateMany(stop, []mongo.IndexModel{
		{Keys: bson.D{{Key: "channel", Value: 1}, {Key: "goal", Value: 1}, {Key: "occurredAt", Value: 1}}},
		{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
	})
	if err != nil {
		return nil, err
	}
	s := open(db, env)
	filter := bson.M{"$or": bson.A{bson.M{"goals.0": bson.M{"$exists": true}}, bson.M{"twitchActions.0": bson.M{"$exists": true}}}}
	return func(ctx context.Context) (core.Outcome, error) {
		var result core.Outcome
		cursor, err := db.Collection("channel_goals").Find(ctx, filter, options.Find().SetProjection(bson.M{"_id": 1}))
		if err != nil {
			return result, err
		}
		defer cursor.Close(ctx)
		for stop.Err() == nil && cursor.Next(ctx) {
			var row struct {
				Channel string `bson:"_id"`
			}
			if err := cursor.Decode(&row); err != nil {
				return result, err
			}
			finish := core.BeginWorkerItem(env, time.Time{})
			err := s.settle(ctx, row.Channel, env.Clock.Now().UnixMilli(), deliver)
			finish(err)
			if err != nil {
				env.Log.Error("Goal evaluation failed", core.Fields{"channel": row.Channel})
				result.Failed = true
				continue
			}
			result.Events++
		}
		return result, cursor.Err()
	}, nil
}
