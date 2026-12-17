package moderation

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	chatterCollection = "moderation_chatter"
	spamBudgetScript  = `
        local now = redis.call('TIME')
        local window = math.floor(tonumber(now[1]) / 60)
        local channel = redis.call('HMGET', KEYS[1], 'window', 'count')
        local global = redis.call('HMGET', KEYS[2], 'window', 'count')
        local channelCount = tonumber(channel[1]) == window and tonumber(channel[2]) or 0
        local globalCount = tonumber(global[1]) == window and tonumber(global[2]) or 0
        if channelCount >= tonumber(ARGV[1]) or globalCount >= tonumber(ARGV[2]) then return 0 end
        redis.call('HSET', KEYS[1], 'window', window, 'count', channelCount + 1)
        redis.call('HSET', KEYS[2], 'window', window, 'count', globalCount + 1)
        redis.call('EXPIRE', KEYS[1], 120)
        redis.call('EXPIRE', KEYS[2], 120)
        return 1
    `
)

// ClaimObservedMessage counts a chatter's message in a channel up to past the
// included allowance and returns its ordinal, or 0 beyond the counted ones.
func ClaimObservedMessage(ctx context.Context, db *mongo.Database, cache redis.UniversalClient, channelID, userID string) (int, error) {
	if db == nil {
		return 0, errors.New("moderation: Mongo database is not configured")
	}
	if cache == nil {
		return 0, errors.New("moderation: cache client is not configured")
	}
	id := ChatterMarkerID(channelID, userID)
	key := "moderation:seen:" + id
	seenKey, err := cache.Get(ctx, key).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return 0, err
	}
	if seenKey != "" {
		return 0, nil
	}
	const past = int64(MaxIncludedSpamReview + 1)
	legacy := bson.D{{Key: "$and", Value: bson.A{
		bson.D{{Key: "$ne", Value: bson.A{
			bson.D{{Key: "$type", Value: "$firstSeenAt"}},
			"missing",
		}}},
		bson.D{{Key: "$eq", Value: bson.A{
			bson.D{{Key: "$type", Value: "$seen"}},
			"missing",
		}}},
	}}}
	seenExpression := bson.D{{Key: "$cond", Value: bson.A{
		legacy,
		past,
		bson.D{{Key: "$min", Value: bson.A{
			past,
			bson.D{{Key: "$add", Value: bson.A{
				bson.D{{Key: "$ifNull", Value: bson.A{"$seen", int64(0)}}},
				int64(1),
			}}},
		}}},
	}}}
	update := bson.A{
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "firstSeenAt", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$firstSeenAt", "$$NOW"}}}},
			{Key: "seen", Value: seenExpression},
		}}},
	}
	seen := past
	coll := db.Collection(chatterCollection)
	for attempt := 0; ; attempt++ {
		var marker bson.M
		err := coll.FindOneAndUpdate(
			ctx,
			bson.D{{Key: "_id", Value: id}},
			update,
			options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After),
		).Decode(&marker)
		if err != nil {
			if attempt == 0 && mongo.IsDuplicateKeyError(err) {
				continue
			}
			return 0, err
		}
		value := int(docInt(marker, "seen"))
		if value == 0 {
			value = int(past)
		}
		seen = value
		break
	}
	if seen < int(past) {
		return seen, nil
	}
	if err := cache.Set(ctx, key, "1", 24*time.Hour).Err(); err != nil {
		return 0, err
	}
	return 0, nil
}

func docInt(document map[string]any, key string) int64 {
	value, ok := numberValue(document[key])
	if !ok {
		return 0
	}
	return int64(value)
}

// ClaimSpamReviewBudget atomically claims one channel and global minute slot.
func ClaimSpamReviewBudget(ctx context.Context, cache redis.UniversalClient, channelID string) (bool, error) {
	if cache == nil {
		return false, errors.New("moderation: cache client is not configured")
	}
	result, err := cache.Eval(ctx, spamBudgetScript,
		[]string{"moderation:spam-budget:channel:" + channelID, "moderation:spam-budget:global"},
		strconv.Itoa(SpamChannelPerMinute), strconv.Itoa(SpamGlobalPerMinute),
	).Result()
	if err != nil {
		return false, err
	}
	value, ok := redisInt(result)
	return ok && value == 1, nil
}
