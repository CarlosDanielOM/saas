package state

import (
	"context"
	"errors"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// activeSlot excludes the proposed name. At most three *other* channel
// names (one for viewers) can affect the decision.
func activeSlot(ctx context.Context, col *mongo.Collection, channel string, viewer bool, name string) (bool, error) {
	var user any = ""
	limit := 3
	if !viewer {
		op, cancel := context.WithTimeout(ctx, queryLimit)
		hint := bson.D{{Key: "channelID", Value: 1}, {Key: "scopeType", Value: 1}, {Key: "scopeName", Value: 1}, {Key: "userId", Value: 1}}
		err := col.FindOne(op, bson.M{"channelID": channel, "userId": "", "scopeType": bson.M{"$ne": "global"}, "scopeName": bson.M{"$exists": true}}, options.FindOne().SetHint(hint).SetProjection(bson.M{"_id": 1})).Err()
		cancel()
		if errors.Is(err, mongo.ErrNoDocuments) {
			op, cancel := context.WithTimeout(ctx, queryLimit)
			defer cancel()
			var row bson.M
			err = col.FindOne(op, global(channel, ""), options.FindOne().SetProjection(bson.M{"variables": 1})).Decode(&row)
			if errors.Is(err, mongo.ErrNoDocuments) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return channelSlot(doc.Map(row, "variables"), name), nil
		}
		if err != nil {
			return false, err
		}
	} else {
		limit = 1
		user = bson.M{"$gt": "", "$not": bson.Regex{Pattern: "^login:"}}
	}
	candidates := bson.A{
		bson.M{"$match": bson.M{"channelID": channel, "userId": user, "$or": bson.A{
			bson.M{"scopeType": "global", "scopeName": "global"}, bson.M{"scopeType": bson.M{"$ne": "global"}, "scopeName": bson.M{"$exists": true}},
		}}},
		bson.M{"$project": bson.M{"userId": 1, "updatedAt": 1, "global": bson.M{"$eq": bson.A{"$scopeType", "global"}}, "entries": bson.M{"$objectToArray": "$variables"}}},
		bson.M{"$unwind": "$entries"},
		bson.M{"$match": bson.M{"entries.k": bson.M{"$ne": name}}},
	}
	rows := func(stages ...any) ([]bson.M, error) {
		op, cancel := context.WithTimeout(ctx, queryLimit)
		defer cancel()
		cursor, err := col.Aggregate(op, append(candidates, stages...))
		if err != nil {
			return nil, err
		}
		var result []bson.M
		err = cursor.All(op, &result)
		return result, err
	}
	if viewer {
		hits, err := rows(bson.M{"$match": bson.M{"entries.v": bson.M{"$ne": ""}}}, bson.M{"$limit": 1})
		if err != nil {
			return false, err
		}
		if len(hits) == 0 {
			return true, nil
		}
		if doc.Bool(hits[0], "global") {
			return false, nil
		}
	}
	order := bson.D{{Key: "global", Value: -1}, {Key: "updatedAt", Value: -1}, {Key: "_id", Value: -1}}
	active, err := rows(
		bson.M{"$group": bson.M{"_id": bson.M{"user": "$userId", "name": "$entries.k"}, "value": bson.M{"$top": bson.M{"sortBy": order, "output": "$entries.v"}}}},
		bson.M{"$match": bson.M{"value": bson.M{"$ne": ""}}},
		bson.M{"$group": bson.M{"_id": "$_id.name"}},
		bson.M{"$limit": limit},
	)
	return err == nil && len(active) < limit, err
}

func channelSlot(vars bson.M, name string) bool {
	others := 0
	for key, v := range vars {
		if key != name && v != "" {
			others++
		}
	}
	return others < 3
}
