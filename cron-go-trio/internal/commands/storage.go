package commands

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type repository interface {
	lookup(context.Context, string, string) (bson.M, error)
	cooldown(context.Context, string, string, time.Duration) (bool, error)
	count(context.Context, string, string, float64) error
}

type storage struct{ env *core.Env }

func commandKey(channel, name string) string { return channel + ":commands:" + name }
func commandFilter(channel, name string) bson.M {
	// Keyword matching belongs to Twitch ingress. A reference never activates one.
	return bson.M{"channelID": channel, "cmd": name, "activation": bson.M{"$ne": "keyword"}}
}

func (s storage) lookup(ctx context.Context, channel, name string) (bson.M, error) {
	cache, err := s.env.Redis.Client(ctx, "Commands")
	if err != nil {
		return nil, err
	}
	key := commandKey(channel, name)
	cached, err := cache.Get(ctx, key).Bytes()
	var row bson.M
	if err == nil && len(cached) > 0 {
		if err = json.Unmarshal(cached, &row); err != nil {
			return nil, err
		}
		if doc.String(row, "activation") == "keyword" {
			return nil, nil
		}
		return row, nil
	}
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	db, err := s.env.Mongo.Database(ctx, "Commands")
	if err != nil {
		return nil, err
	}
	err = db.Collection("commands").FindOne(ctx, commandFilter(channel, name), options.FindOne().SetProjection(bson.M{"blocks": 0})).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Match the hydrated CommandsSchema defaults on cache misses.
	defaults := bson.M{
		"enabled": true, "cooldown": 20, "count": 0, "userLevel": 0, "activation": "command",
		"message": "", "type": "command", "platform": "twitch", "reserved": false, "paused": false,
		"authoring": "text", "userLevelName": "everyone", "permissionExpression": nil,
		"responses": bson.A{}, "permissions": bson.M{}, "variables": bson.M{},
		"premiumRequired": false, "premiumLevelRequired": 0, "cooldownOverride": false,
		"description": "No description provided.",
	}
	for k, v := range defaults {
		if _, ok := row[k]; !ok {
			row[k] = v
		}
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	if err = cache.Set(ctx, key, encoded, time.Hour).Err(); err != nil {
		return nil, err
	}
	return row, nil
}

func (s storage) cooldown(ctx context.Context, channel, name string, ttl time.Duration) (bool, error) {
	cache, err := s.env.Redis.Client(ctx, "CommandCooldown")
	if err != nil {
		return false, err
	}
	return cache.SetNX(ctx, "command:execution:cooldown:"+channel+":"+name, "1", ttl).Result()
}

func (s storage) count(ctx context.Context, channel, name string, n float64) error {
	db, err := s.env.Mongo.Database(ctx, "Commands")
	if err != nil {
		return err
	}
	result, err := db.Collection("commands").UpdateOne(ctx, commandFilter(channel, name), bson.M{"$set": bson.M{"count": doc.NumberValue(n)}})
	if err != nil || result.MatchedCount == 0 {
		return err
	}
	cache, err := s.env.Redis.Client(ctx, "Commands")
	if err != nil {
		return err
	}
	return cache.Del(ctx, commandKey(channel, name)).Err()
}
