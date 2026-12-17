package eventsubreconciliation

import (
	"context"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	redislock "dimacron/internal/adapters/redis"
	"dimacron/internal/eventsub"
	"dimacron/internal/platform"
)

const (
	usersCollection     = "users"
	eventsubsCollection = "eventsubs"
	prefsCollection     = "raid_subscription_preferences"
)

type store struct {
	env       *platform.Env
	cache     goredis.UniversalClient
	users     *mongo.Collection
	eventsubs *mongo.Collection
	prefs     *mongo.Collection
}

func newStore(env *platform.Env, db *mongo.Database, cache goredis.UniversalClient) *store {
	return &store{
		env:       env,
		cache:     cache,
		users:     db.Collection(usersCollection),
		eventsubs: db.Collection(eventsubsCollection),
		prefs:     db.Collection(prefsCollection),
	}
}

func decodeDocuments(ctx context.Context, cursor *mongo.Cursor) ([]map[string]any, error) {
	defer cursor.Close(ctx)
	out := make([]map[string]any, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		out = append(out, map[string]any(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeOne(result *mongo.SingleResult) (map[string]any, error) {
	var raw bson.M
	if err := result.Decode(&raw); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return map[string]any(raw), nil
}

func (s *store) ActiveUsers(ctx context.Context) ([]map[string]any, error) {
	filter := bson.M{
		"accounts": bson.M{
			"$elemMatch": bson.M{
				"type":            "twitch",
				"actived":         true,
				"has_permissions": true,
			},
		},
	}
	cursor, err := s.users.Find(ctx, filter, options.Find().SetProjection(bson.M{"accounts": 1}))
	if err != nil {
		return nil, err
	}
	return decodeDocuments(ctx, cursor)
}

func (s *store) UpsertRemote(ctx context.Context, id string, set map[string]any) (map[string]any, error) {
	if set == nil {
		set = map[string]any{}
	}
	if _, ok := set["id"]; !ok {
		set["id"] = id
	}
	update := bson.M{"$set": set}
	if defaults := eventsub.InsertDefaultsForSet(set); len(defaults) > 0 {
		update["$setOnInsert"] = defaults
	}
	var raw bson.M
	err := s.eventsubs.FindOneAndUpdate(
		ctx,
		bson.M{"id": id},
		update,
		options.FindOneAndUpdate().
			SetUpsert(true).
			SetReturnDocument(options.After),
	).Decode(&raw)
	if err != nil {
		return nil, err
	}
	return map[string]any(raw), nil
}

func (s *store) FindStaleCanonical(ctx context.Context, channelID string, remoteIDs []string) (map[string]any, error) {
	ids := make(bson.A, len(remoteIDs))
	for i, id := range remoteIDs {
		ids[i] = id
	}
	filter := bson.M{
		"channelID": channelID,
		"type":      eventsub.CanonicalBitsEventType,
		"id":        bson.M{"$nin": ids},
	}
	return decodeOne(s.eventsubs.FindOne(ctx, filter))
}

func (s *store) UpdateLegacyConfig(ctx context.Context, channelID string, config map[string]any) error {
	if len(config) == 0 {
		return nil
	}
	legacy := make(bson.A, len(eventsub.LegacyBitsEventTypes))
	for i, typ := range eventsub.LegacyBitsEventTypes {
		legacy[i] = typ
	}
	filter := bson.M{
		"channelID": channelID,
		"type":      bson.M{"$in": legacy},
	}
	_, err := s.eventsubs.UpdateMany(ctx, filter, bson.M{"$set": config})
	return err
}

func (s *store) DeleteByID(ctx context.Context, id string) error {
	_, err := s.eventsubs.DeleteOne(ctx, bson.M{"id": id})
	return err
}

func (s *store) FindLocalByChannelIDs(ctx context.Context, channelIDs []string) ([]map[string]any, error) {
	ids := make(bson.A, len(channelIDs))
	for i, id := range channelIDs {
		ids[i] = id
	}
	filter := bson.M{"channelID": bson.M{"$in": ids}}
	cursor, err := s.eventsubs.Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	return decodeDocuments(ctx, cursor)
}

func (s *store) SetRemoteMissingSince(ctx context.Context, id string, value any) error {
	_, err := s.eventsubs.UpdateOne(ctx,
		bson.M{"id": id},
		bson.M{"$set": bson.M{"remote_missing_since": value}})
	return err
}

func (s *store) DeleteMissingLocal(ctx context.Context, id string, expected any) (int64, error) {
	result, err := s.eventsubs.DeleteOne(ctx, bson.M{
		"id":                   id,
		"remote_missing_since": expected,
	})
	if err != nil {
		return 0, err
	}
	return result.DeletedCount, nil
}

func (s *store) DeleteManyByObjectIDs(ctx context.Context, ids []any) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	values := make(bson.A, len(ids))
	copy(values, ids)
	result, err := s.eventsubs.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": values}})
	if err != nil {
		return 0, err
	}
	return result.DeletedCount, nil
}

func (s *store) RaidPreference(ctx context.Context, preferenceID string) (map[string]any, error) {
	return decodeOne(s.prefs.FindOne(ctx, bson.M{"_id": preferenceID}))
}

func (s *store) RaidDeletedExists(ctx context.Context, preferenceID string) (bool, error) {
	count, err := s.prefs.CountDocuments(ctx,
		bson.M{"_id": preferenceID, "deleted": true},
		options.Count().SetLimit(1))
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *store) FindOneLocal(ctx context.Context, channelID, typ string) (map[string]any, error) {
	return decodeOne(s.eventsubs.FindOne(ctx, bson.M{"channelID": channelID, "type": typ}))
}

func (s *store) FindLocalByType(ctx context.Context, channelID string, types []string) ([]map[string]any, error) {
	values := make(bson.A, len(types))
	for i, typ := range types {
		values[i] = typ
	}
	cursor, err := s.eventsubs.Find(ctx, bson.M{
		"channelID": channelID,
		"type":      bson.M{"$in": values},
	})
	if err != nil {
		return nil, err
	}
	return decodeDocuments(ctx, cursor)
}

func (s *store) UpdateByObjectID(ctx context.Context, objectID any, set map[string]any) (map[string]any, error) {
	var raw bson.M
	err := s.eventsubs.FindOneAndUpdate(
		ctx,
		bson.M{"_id": objectID},
		bson.M{"$set": set},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return map[string]any(raw), nil
}

func (s *store) FindByChannelTypeVersion(ctx context.Context, channelID, typ, version string) ([]map[string]any, error) {
	cursor, err := s.eventsubs.Find(ctx, bson.M{
		"channelID": channelID,
		"type":      typ,
		"version":   version,
	})
	if err != nil {
		return nil, err
	}
	return decodeDocuments(ctx, cursor)
}

func (s *store) AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redislock.AcquireLease(ctx, s.cache, key, token, ttl)
}

func (s *store) RenewLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redislock.RenewLease(ctx, s.cache, key, token, ttl)
}

func (s *store) ReleaseLock(ctx context.Context, key, token string) error {
	return redislock.ReleaseLease(ctx, s.cache, key, token)
}

func (s *store) LockOwner(ctx context.Context, key string) (string, error) {
	if s.cache == nil {
		return "", errors.New("eventsub reconciliation: cache client is not configured")
	}
	value, err := s.cache.Get(ctx, key).Result()
	if errors.Is(err, goredis.Nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return value, nil
}
