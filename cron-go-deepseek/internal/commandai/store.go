package commandai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/activity"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/growth"
	qdrantint "dimacron/internal/integrations/qdrant"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/roles"
	"dimacron/internal/streams"
)

func newEnvDeps(env *platform.Env) *Deps {
	deps := &Deps{
		Vars:          platform.VarsOf(env),
		Clock:         platform.ClockOf(env),
		Accounts:      &twitchAccountLookup{env: env},
		Personalities: &mongoPersonalityStore{env: env},
		Memories:      &mongoMemoryStore{env: env},
		Embeddings:    memory.NewEmbeddingsClient(env),
		Hybrid:        &qdrantHybridSearcher{env: env},
		ChatHistory:   &redisChatHistory{env: env},
	}
	if env != nil {
		deps.Log = env.Log
		deps.HTTP = env.HTTP
		if env.Cache != nil {
			deps.Cache = &redisCache{env: env, caller: "Messages"}
		}
		emoteCache := &activityEmoteCache{env: env, caller: "TwitchEmotes"}
		deps.Emotes = &envEmoteProvider{
			env:     env,
			aiCache: &activityEmoteCache{env: env, caller: "AIEmoteContext"},
			loader:  activity.NewCatalogLoader(emoteCache, env.Twitch, platform.ClockOf(env)),
		}
		deps.Live = &envLiveProvider{
			reader: roles.NewLiveStatusReader(env, &rolesRedisCache{env: env, caller: "SiteAnalytics"}),
		}
		deps.StreamMetrics = &streamMetricsProvider{env: env}
		if env.Polar != nil {
			deps.Polar = env.Polar
		}
		if env.Growth != nil {
			if recorder, ok := env.Growth.(GrowthRecorder); ok {
				deps.Growth = recorder
			}
		}
		if deps.Growth == nil {
			deps.Growth = growth.New(env)
		}
	} else {
		deps.Growth = growth.New(nil)
	}
	return deps
}

func envCacheClient(ctx context.Context, env *platform.Env, caller string) (redis.UniversalClient, error) {
	if env == nil || env.Cache == nil {
		return nil, errors.New("cache client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("cache client is not configured")
	}
	return client, nil
}

// redisCache implements commandai.Cache over the shared go-redis client.
type redisCache struct {
	env    *platform.Env
	caller string
}

func (c *redisCache) Get(ctx context.Context, key string) (string, bool, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return "", false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	value, err := client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (c *redisCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Set(ctx, key, value, ttl).Err()
}

func (c *redisCache) Exists(ctx context.Context, key string) (int64, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return 0, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Exists(ctx, key).Result()
}

func (c *redisCache) Del(ctx context.Context, key string) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Del(ctx, key).Err()
}

func (c *redisCache) HIncrBy(ctx context.Context, key, field string, incr int64) (int64, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return 0, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.HIncrBy(ctx, key, field, incr).Result()
}

func (c *redisCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Expire(ctx, key, ttl).Err()
}

func (c *redisCache) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.LRange(ctx, key, start, stop).Result()
}

// twitchAccountLookup implements AccountLookup over the shared Twitch client.
type twitchAccountLookup struct {
	env *platform.Env
}

func (l *twitchAccountLookup) GetTwitchAccount(ctx context.Context, channelID string) (*Streamer, error) {
	if l == nil || l.env == nil {
		return nil, nil
	}
	account, err := twitchint.New(l.env).GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	if account == nil {
		return nil, nil
	}
	return &Streamer{
		ID:                account.ID,
		Name:              account.Name,
		PlanTier:          account.PlanTier,
		PolarSHCustomerID: account.PolarSHCustomerID,
	}, nil
}

func mongoDatabaseFor(ctx context.Context, env *platform.Env, caller string) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("MongoDB adapter is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	database, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("MongoDB database is unavailable")
	}
	return database, nil
}

func findOneMap(ctx context.Context, coll *mongo.Collection, filter bson.M, projection bson.M) (map[string]any, error) {
	var document bson.M
	var err error
	if projection != nil {
		err = coll.FindOne(ctx, filter, options.FindOne().SetProjection(projection)).Decode(&document)
	} else {
		err = coll.FindOne(ctx, filter).Decode(&document)
	}
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if document == nil {
		return nil, nil
	}
	return map[string]any(document), nil
}

func findMaps(ctx context.Context, coll *mongo.Collection, filter bson.M, sort bson.D, limit int64, projection bson.M) ([]map[string]any, error) {
	findOptions := options.Find()
	if len(sort) > 0 {
		findOptions.SetSort(sort)
	}
	if limit > 0 {
		findOptions.SetLimit(limit)
	}
	if projection != nil {
		findOptions.SetProjection(projection)
	}
	cursor, err := coll.Find(ctx, filter, findOptions)
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cursor.Close(closeCtx)
	}()
	out := make([]map[string]any, 0)
	for cursor.Next(ctx) {
		var document bson.M
		if err := cursor.Decode(&document); err != nil {
			return nil, err
		}
		if document != nil {
			out = append(out, map[string]any(document))
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func mongoTimeValue(value any) time.Time {
	switch typed := value.(type) {
	case time.Time:
		return typed
	case *time.Time:
		if typed != nil {
			return *typed
		}
	case bson.DateTime:
		return typed.Time()
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, typed); err == nil {
				return parsed
			}
		}
	}
	return time.Time{}
}

func mongoTimePointer(value any) *time.Time {
	if value == nil {
		return nil
	}
	parsed := mongoTimeValue(value)
	if parsed.IsZero() {
		return nil
	}
	return &parsed
}

// mongoPersonalityStore implements PersonalityStore over channelaipersonalities.
type mongoPersonalityStore struct {
	env *platform.Env
}

func (s *mongoPersonalityStore) Find(ctx context.Context, channelID string) (map[string]any, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	return findOneMap(ctx, db.Collection(memory.CollectionChannelAIPersonality), bson.M{"channelID": channelID}, nil)
}

func (s *mongoPersonalityStore) Create(ctx context.Context, document map[string]any) (map[string]any, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	if document == nil {
		document = map[string]any{}
	}
	if _, exists := document["_id"]; !exists {
		document["_id"] = bson.NewObjectID()
	}
	if _, err := db.Collection(memory.CollectionChannelAIPersonality).InsertOne(ctx, document); err != nil {
		return nil, err
	}
	return document, nil
}

func (s *mongoPersonalityStore) OwnerLanguage(ctx context.Context, channelID string) (string, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return "", err
	}
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}}
	document, err := findOneMap(ctx, db.Collection(memory.CollectionUsers), filter, bson.M{"language": 1})
	if err != nil {
		return "", err
	}
	if document == nil {
		return "", nil
	}
	if language, ok := document["language"].(string); ok {
		return language, nil
	}
	return "", nil
}

func (s *mongoPersonalityStore) LearningConfig(ctx context.Context, channelID string) (LearningConfig, error) {
	result := LearningConfig{AutoConfirmThreshold: 0.82, CreateMinConfidence: 0.72, AutoConfirmEnabled: true}
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return result, err
	}
	document, err := findOneMap(ctx, db.Collection(memory.CollectionChannelAIPersonality), bson.M{"channelID": channelID}, bson.M{"learningConfig": 1})
	if err != nil {
		return result, err
	}
	if document == nil {
		return result, nil
	}
	config := doc.Map(document, "learningConfig")
	if config == nil {
		return result, nil
	}
	if value, exists := config["autoConfirmThreshold"]; exists && value != nil {
		result.AutoConfirmThreshold = jsNumber(value)
	}
	if value, exists := config["createMinConfidence"]; exists && value != nil {
		result.CreateMinConfidence = jsNumber(value)
	}
	if value, exists := config["autoConfirmEnabled"]; exists && value != nil {
		result.AutoConfirmEnabled = jsTruthy(value)
	}
	return result, nil
}

func (s *mongoPersonalityStore) MemoryPolicy(ctx context.Context, channelID string) (memory.MemoryPolicySettings, error) {
	result := memory.DefaultMemoryPolicySettings()
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return result, err
	}
	document, err := findOneMap(ctx, db.Collection(memory.CollectionChannelAIPersonality), bson.M{"channelID": channelID}, bson.M{"memoryPolicy": 1})
	if err != nil {
		return result, err
	}
	if document == nil {
		return result, nil
	}
	policy := doc.Map(document, "memoryPolicy")
	if policy == nil {
		return result, nil
	}
	if value, exists := policy["allowSensitiveMemories"]; exists && value != nil {
		result.AllowSensitiveMemories = jsTruthy(value)
	}
	if value, exists := policy["allowUserPreferenceMemories"]; exists && value != nil {
		result.AllowUserPreferenceMemories = jsTruthy(value)
	}
	if value, exists := policy["allowRunningJokes"]; exists && value != nil {
		result.AllowRunningJokes = jsTruthy(value)
	}
	return result, nil
}

// mongoMemoryStore implements MemoryContextStore and memory.MemoryStore over
// the shared Mongo/Qdrant/embedding clients.
type mongoMemoryStore struct {
	env *platform.Env
}

func (s *mongoMemoryStore) now() time.Time {
	if s != nil && s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

func (s *mongoMemoryStore) logWarn(ctx context.Context, function, message string, fields map[string]any, channelID string) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	merged := make(map[string]any, len(fields)+1)
	for key, value := range fields {
		merged[key] = value
	}
	merged["function"] = function
	_ = s.env.Log.Log(ctx, platform.LogLevelWarn, "ast_parser", message, merged, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
		ChannelID:   channelID,
	})
}

func (s *mongoMemoryStore) logError(ctx context.Context, function, message string, fields map[string]any, channelID string) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	merged := make(map[string]any, len(fields)+1)
	for key, value := range fields {
		merged[key] = value
	}
	merged["function"] = function
	_ = s.env.Log.Log(ctx, platform.LogLevelError, "ast_parser", message, merged, platform.LogOptions{
		Destination: platform.LogDestinationBoth,
		ChannelID:   channelID,
	})
}

func (s *mongoMemoryStore) KnownUserFacts(ctx context.Context, channelID, userID string, limit int, allowSensitive bool) ([]KnownUserFact, error) {
	channelID = memory.NormalizeText(channelID)
	userID = memory.NormalizeText(userID)
	if limit <= 0 {
		limit = 1
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 10 {
		limit = 10
	}
	if channelID == "" || userID == "" {
		return []KnownUserFact{}, nil
	}
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		s.logWarn(ctx, "getKnownUserMemoryContext", "getKnownUserMemoryContext failed", map[string]any{"error": err.Error(), "channelID": channelID}, channelID)
		return []KnownUserFact{}, nil
	}
	now := s.now()
	query := bson.M{
		"channelID":      channelID,
		"status":         "confirmed",
		"type":           "known_user_fact",
		"subject.scope":  "user",
		"subject.userID": userID,
		"$and": []bson.M{{
			"$or": []bson.M{
				{"expiresAt": bson.M{"$exists": false}},
				{"expiresAt": nil},
				{"expiresAt": bson.M{"$gt": now}},
			},
		}},
	}
	if !allowSensitive {
		query["risk"] = "low"
	}
	rows, err := findMaps(ctx, db.Collection(memory.CollectionChannelAIMemory), query,
		bson.D{{Key: "confidence", Value: -1}, {Key: "lastUsedAt", Value: -1}, {Key: "updatedAt", Value: -1}},
		int64(limit),
		bson.M{"_id": 1, "type": 1, "risk": 1, "confidence": 1, "summary": 1, "updatedAt": 1})
	if err != nil {
		s.logWarn(ctx, "getKnownUserMemoryContext", "getKnownUserMemoryContext failed", map[string]any{"error": err.Error(), "channelID": channelID}, channelID)
		return []KnownUserFact{}, nil
	}
	out := make([]KnownUserFact, 0, len(rows))
	for _, row := range rows {
		updatedAt := int64(0)
		if parsed := mongoTimeValue(row["updatedAt"]); !parsed.IsZero() {
			updatedAt = parsed.Unix()
		}
		out = append(out, KnownUserFact{
			MemoryID:   idValueString(row["_id"]),
			MemoryType: doc.String(row, "type"),
			Risk:       doc.String(row, "risk"),
			Summary:    doc.String(row, "summary"),
			Confidence: doc.Float(row, "confidence"),
			UpdatedAt:  updatedAt,
		})
	}
	return out, nil
}

func (s *mongoMemoryStore) ValidateMemories(ctx context.Context, channelID string, candidates []memory.MemoryCandidate, limit int, policy memory.MemoryPolicySettings) ([]memory.ValidatedMemoryContextItem, error) {
	valid := make([]memory.MemoryCandidate, 0, len(candidates))
	objectIDs := make([]bson.ObjectID, 0, len(candidates))
	for _, candidate := range candidates {
		if oid, err := bson.ObjectIDFromHex(candidate.MemoryID); err == nil {
			valid = append(valid, candidate)
			objectIDs = append(objectIDs, oid)
		}
	}
	if channelID == "" || len(valid) == 0 || limit <= 0 {
		return []memory.ValidatedMemoryContextItem{}, nil
	}
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		s.logWarn(ctx, "validateChannelMemoryContext", "validateChannelMemoryContext failed", map[string]any{"error": err.Error(), "channelID": channelID, "candidateCount": len(candidates)}, channelID)
		return []memory.ValidatedMemoryContextItem{}, nil
	}
	rows, err := findMaps(ctx, db.Collection(memory.CollectionChannelAIMemory), bson.M{"_id": bson.M{"$in": objectIDs}, "channelID": channelID}, nil, 0,
		bson.M{"_id": 1, "channelID": 1, "status": 1, "type": 1, "risk": 1, "subject": 1, "summary": 1, "expiresAt": 1})
	if err != nil {
		s.logWarn(ctx, "validateChannelMemoryContext", "validateChannelMemoryContext failed", map[string]any{"error": err.Error(), "channelID": channelID, "candidateCount": len(candidates)}, channelID)
		return []memory.ValidatedMemoryContextItem{}, nil
	}
	records := make([]memory.MemoryValidationRecord, 0, len(rows))
	for _, row := range rows {
		subject := doc.Map(row, "subject")
		records = append(records, memory.MemoryValidationRecord{
			MemoryID:        idValueString(row["_id"]),
			ChannelID:       doc.String(row, "channelID"),
			Status:          doc.String(row, "status"),
			Type:            doc.String(row, "type"),
			Risk:            doc.String(row, "risk"),
			SubjectScope:    doc.String(subject, "scope"),
			SubjectUsername: doc.String(subject, "username"),
			Summary:         doc.String(row, "summary"),
			ExpiresAt:       mongoTimePointer(row["expiresAt"]),
		})
	}
	return memory.SelectValidatedChannelMemories(struct {
		ChannelID  string
		Candidates []memory.MemoryCandidate
		Records    []memory.MemoryValidationRecord
		Policy     memory.MemoryPolicySettings
		Limit      int
		Now        time.Time
	}{
		ChannelID: channelID, Candidates: valid, Records: records, Policy: policy, Limit: limit, Now: s.now(),
	}), nil
}

func (s *mongoMemoryStore) RecordMemoryUsage(ctx context.Context, channelID string, memoryIDs []string) {
	if s == nil || s.env == nil || channelID == "" || len(memoryIDs) == 0 {
		return
	}
	objectIDs := make([]bson.ObjectID, 0, len(memoryIDs))
	for _, id := range memoryIDs {
		if id == "" {
			continue
		}
		if oid, err := bson.ObjectIDFromHex(id); err == nil {
			objectIDs = append(objectIDs, oid)
		}
	}
	if len(objectIDs) == 0 {
		return
	}
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		s.logWarn(ctx, "recordChannelMemoryUsage", "recordChannelMemoryUsage failed", map[string]any{"error": err.Error(), "channelID": channelID, "memoryCount": len(memoryIDs)}, channelID)
		return
	}
	now := s.now()
	_, err = db.Collection(memory.CollectionChannelAIMemory).UpdateMany(ctx,
		bson.M{"channelID": channelID, "_id": bson.M{"$in": objectIDs}},
		bson.M{"$inc": bson.M{"useCount": 1}, "$set": bson.M{"lastUsedAt": now, "updatedAt": now}})
	if err != nil {
		s.logWarn(ctx, "recordChannelMemoryUsage", "recordChannelMemoryUsage failed", map[string]any{"error": err.Error(), "channelID": channelID, "memoryCount": len(memoryIDs)}, channelID)
	}
}

func recallBaseFilter(channelID string, policy memory.MemoryPolicySettings, now time.Time) bson.M {
	filter := bson.M{
		"channelID": channelID,
		"status":    "confirmed",
		"$or": []bson.M{
			{"expiresAt": bson.M{"$exists": false}},
			{"expiresAt": nil},
			{"expiresAt": bson.M{"$gt": now}},
		},
	}
	if !policy.AllowSensitiveMemories {
		filter["risk"] = "low"
	}
	return filter
}

func recallRecordFromMap(row map[string]any) RecallRecord {
	subject := doc.Map(row, "subject")
	return RecallRecord{
		MemoryID:        idValueString(row["_id"]),
		ChannelID:       doc.String(row, "channelID"),
		Status:          doc.String(row, "status"),
		Type:            doc.String(row, "type"),
		Risk:            doc.String(row, "risk"),
		SubjectScope:    doc.String(subject, "scope"),
		SubjectUsername: doc.String(subject, "username"),
		SubjectUserID:   doc.String(subject, "userID"),
		Summary:         doc.String(row, "summary"),
		Content:         doc.String(row, "content"),
		Confidence:      doc.Float(row, "confidence"),
		ExpiresAt:       mongoTimePointer(row["expiresAt"]),
		UpdatedAt:       mongoTimeValue(row["updatedAt"]),
	}
}

var recallProjection = bson.M{
	"_id": 1, "channelID": 1, "status": 1, "type": 1, "risk": 1,
	"subject": 1, "summary": 1, "content": 1, "confidence": 1, "expiresAt": 1, "updatedAt": 1,
}

func (s *mongoMemoryStore) RecallByUsername(ctx context.Context, channelID, username string, policy memory.MemoryPolicySettings, now time.Time) ([]RecallRecord, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	escaped := escapeMongoRegex(username)
	exact := bson.Regex{Pattern: "^" + escaped + "$", Options: "i"}
	mention := bson.Regex{Pattern: "(^|[^a-zA-Z0-9_])" + escaped + "($|[^a-zA-Z0-9_])", Options: "i"}
	filter := recallBaseFilter(channelID, policy, now)
	filter["$and"] = []bson.M{{"$or": []bson.M{
		{"subject.username": exact},
		{"summary": mention},
		{"content": mention},
	}}}
	rows, err := findMaps(ctx, db.Collection(memory.CollectionChannelAIMemory), filter, bson.D{{Key: "updatedAt", Value: -1}}, 120, recallProjection)
	if err != nil {
		return nil, err
	}
	out := make([]RecallRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, recallRecordFromMap(row))
	}
	return out, nil
}

func (s *mongoMemoryStore) RecallOverview(ctx context.Context, channelID string, policy memory.MemoryPolicySettings, now time.Time) ([]RecallRecord, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	rows, err := findMaps(ctx, db.Collection(memory.CollectionChannelAIMemory), recallBaseFilter(channelID, policy, now), bson.D{{Key: "updatedAt", Value: -1}}, 100, recallProjection)
	if err != nil {
		return nil, err
	}
	out := make([]RecallRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, recallRecordFromMap(row))
	}
	return out, nil
}

func (s *mongoMemoryStore) RecallByIDs(ctx context.Context, channelID string, ids []string, policy memory.MemoryPolicySettings, now time.Time) ([]RecallRecord, error) {
	objectIDs := make([]bson.ObjectID, 0, len(ids))
	for _, id := range ids {
		if oid, err := bson.ObjectIDFromHex(id); err == nil {
			objectIDs = append(objectIDs, oid)
		}
	}
	if len(objectIDs) == 0 {
		return []RecallRecord{}, nil
	}
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	filter := recallBaseFilter(channelID, policy, now)
	filter["_id"] = bson.M{"$in": objectIDs}
	rows, err := findMaps(ctx, db.Collection(memory.CollectionChannelAIMemory), filter, nil, 0, recallProjection)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]RecallRecord, len(rows))
	for _, row := range rows {
		record := recallRecordFromMap(row)
		if record.MemoryID != "" {
			byID[record.MemoryID] = record
		}
	}
	out := make([]RecallRecord, 0, len(ids))
	for _, id := range ids {
		if record, ok := byID[id]; ok {
			out = append(out, record)
		}
	}
	return out, nil
}

func (s *mongoMemoryStore) CreateMemory(ctx context.Context, input memory.CreateMemoryInput) memory.MemoryOperationResult {
	service := memory.NewMemoryService(s, s.now)
	return service.CreateOrUpdateChannelMemory(ctx, input)
}

// ----- memory.MemoryStore implementation for create_memory -----

func (s *mongoMemoryStore) GetPersonality(ctx context.Context, channelID string) (map[string]any, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	return findOneMap(ctx, db.Collection(memory.CollectionChannelAIPersonality), bson.M{"channelID": channelID}, nil)
}

func (s *mongoMemoryStore) GetStreamerAccount(ctx context.Context, channelID string) (*memory.StreamerAccount, error) {
	if s == nil || s.env == nil {
		return nil, nil
	}
	account, err := twitchint.New(s.env).GetTwitchAccountByID(ctx, channelID)
	if err != nil || account == nil {
		return nil, nil
	}
	return &memory.StreamerAccount{
		ID:                account.ID,
		Name:              account.Name,
		Email:             account.Email,
		PlanTier:          account.PlanTier,
		PolarSHCustomerID: account.PolarSHCustomerID,
	}, nil
}

func memoryIDFilterValue(value string) any {
	if oid, err := bson.ObjectIDFromHex(value); err == nil {
		return oid
	}
	return value
}

func (s *mongoMemoryStore) FindMemoryByID(ctx context.Context, channelID, memoryID string) (map[string]any, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	return findOneMap(ctx, db.Collection(memory.CollectionChannelAIMemory), bson.M{"channelID": channelID, "_id": memoryIDFilterValue(memoryID)}, nil)
}

func (s *mongoMemoryStore) FindMemoryByFingerprint(ctx context.Context, channelID, fingerprint string) (map[string]any, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return nil, err
	}
	return findOneMap(ctx, db.Collection(memory.CollectionChannelAIMemory), bson.M{"channelID": channelID, "fingerprint": fingerprint}, nil)
}

func (s *mongoMemoryStore) CountMemories(ctx context.Context, channelID, status string) (int64, error) {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return 0, err
	}
	return db.Collection(memory.CollectionChannelAIMemory).CountDocuments(ctx, bson.M{"channelID": channelID, "status": status})
}

func (s *mongoMemoryStore) InsertMemory(ctx context.Context, document map[string]any) error {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return err
	}
	_, err = db.Collection(memory.CollectionChannelAIMemory).InsertOne(ctx, document)
	return err
}

func (s *mongoMemoryStore) SaveMemory(ctx context.Context, memoryDoc map[string]any) error {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return err
	}
	id, exists := memoryDoc["_id"]
	if !exists {
		return errors.New("commandai: memory document has no _id")
	}
	setFields := make(bson.M, len(memoryDoc))
	for key, value := range memoryDoc {
		if key == "_id" {
			continue
		}
		setFields[key] = value
	}
	_, err = db.Collection(memory.CollectionChannelAIMemory).UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": setFields})
	return err
}

func (s *mongoMemoryStore) DeleteMemory(ctx context.Context, channelID, memoryID string) error {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return err
	}
	_, err = db.Collection(memory.CollectionChannelAIMemory).DeleteOne(ctx, bson.M{"channelID": channelID, "_id": memoryIDFilterValue(memoryID)})
	return err
}

func (s *mongoMemoryStore) UpdateMemoryQdrantPointID(ctx context.Context, memoryID any, pointID int64) error {
	db, err := mongoDatabaseFor(ctx, s.env, "AIHarness")
	if err != nil {
		return err
	}
	_, err = db.Collection(memory.CollectionChannelAIMemory).UpdateOne(ctx, bson.M{"_id": memoryID}, bson.M{"$set": bson.M{"qdrantPointID": pointID}})
	return err
}

func (s *mongoMemoryStore) UpsertMemoryEmbedding(ctx context.Context, params memory.EmbeddingUpsertParams) error {
	if s == nil || s.env == nil {
		return errors.New("Failed to upsert channel memory embedding")
	}
	client, err := memory.NewQdrantClient(platform.VarsOf(s.env), s.env.HTTP)
	if err != nil {
		return errors.New("Failed to upsert channel memory embedding")
	}
	generator := memory.NewEmbeddingsClient(s.env)
	return memory.UpsertChannelMemoryEmbedding(ctx, client, generator, params)
}

func (s *mongoMemoryStore) DeleteMemoryEmbedding(ctx context.Context, pointID int64, channelID, memoryID string) error {
	if s == nil || s.env == nil {
		return errors.New("Failed to delete channel memory embedding")
	}
	client, err := memory.NewQdrantClient(platform.VarsOf(s.env), s.env.HTTP)
	if err != nil {
		return errors.New("Failed to delete channel memory embedding")
	}
	return memory.DeleteChannelMemoryEmbedding(ctx, client, pointID, channelID, memoryID)
}

func (s *mongoMemoryStore) Now() time.Time {
	return s.now()
}

func (s *mongoMemoryStore) LogError(ctx context.Context, function string, fields map[string]any) {
	channelID := doc.String(fields, "channelID")
	s.logError(ctx, function, "Memory service error", fields, channelID)
}

// qdrantHybridSearcher runs the combined dense+BM25 queryBatch search.
type qdrantHybridSearcher struct {
	env *platform.Env
}

func qdrantPointIDText(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return jsString(typed)
	case float32:
		return jsString(float64(typed))
	case int:
		return jsString(int64(typed))
	case int64:
		return jsString(typed)
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return jsString(parsed)
		}
		if parsed, err := typed.Float64(); err == nil {
			return jsString(parsed)
		}
		return typed.String()
	case nil:
		return ""
	default:
		return jsString(value)
	}
}

func (q *qdrantHybridSearcher) HybridSearch(ctx context.Context, params HybridSearchParams) (HybridSearchResult, error) {
	if q == nil || q.env == nil {
		return HybridSearchResult{}, errors.New("Qdrant is not configured")
	}
	client, err := qdrantint.NewClient(platform.VarsOf(q.env), q.env.HTTP)
	if err != nil {
		return HybridSearchResult{}, err
	}
	searches := buildHybridSearches(params)
	path := "/collections/" + url.PathEscape(params.Collection) + "/points/query/batch"
	root, err := client.Request(ctx, http.MethodPost, path, map[string]any{"searches": searches})
	if err != nil {
		return HybridSearchResult{}, err
	}
	rawResponses := toArray(doc.Get(root, "result"))
	if rawResponses == nil {
		return HybridSearchResult{}, fmt.Errorf("Qdrant returned no results for %d searches", len(searches))
	}
	if len(rawResponses) != len(searches) {
		return HybridSearchResult{}, fmt.Errorf("Qdrant returned %d results for %d searches", len(rawResponses), len(searches))
	}
	responses := make([]HybridSearchResponse, 0, len(rawResponses))
	for _, rawResponse := range rawResponses {
		responseMap := toMap(rawResponse)
		var rawPoints []any
		if responseMap != nil {
			rawPoints = toArray(responseMap["points"])
		} else {
			rawPoints = toArray(rawResponse)
		}
		points := make([]HybridPoint, 0, len(rawPoints))
		for _, rawPoint := range rawPoints {
			pointMap := toMap(rawPoint)
			if pointMap == nil {
				continue
			}
			score, _ := floatField(pointMap, "score")
			points = append(points, HybridPoint{
				ID:      qdrantPointIDText(pointMap["id"]),
				Payload: mapField(pointMap, "payload"),
				Score:   score,
			})
		}
		responses = append(responses, HybridSearchResponse{Points: points})
	}
	textFieldCount := 0
	if len(searches) > 1 {
		textFieldCount = len(params.TextFields)
	}
	return mergeHybridResults(responses, textFieldCount, params.MinScore), nil
}

// activityEmoteCache adapts the shared go-redis client to activity.EmoteCache.
type activityEmoteCache struct {
	env    *platform.Env
	caller string
}

func (c *activityEmoteCache) Get(ctx context.Context, key string) (string, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	value, err := client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return value, nil
}

func (c *activityEmoteCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Set(ctx, key, value, ttl).Err()
}

type envEmoteProvider struct {
	env     *platform.Env
	aiCache *activityEmoteCache
	loader  *activity.CatalogLoader
}

func (p *envEmoteProvider) fetchGlobalEmoteNames(ctx context.Context) ([]string, error) {
	if p == nil || p.env == nil || p.env.Twitch == nil {
		return nil, errors.New("twitch integration is not configured")
	}
	response, err := p.env.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "chat/emotes/global", nil, nil)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return nil, err
	}
	if jsTruthy(payload["error"]) {
		return nil, nil
	}
	data := toArray(payload["data"])
	if data == nil {
		return nil, nil
	}
	names := make([]string, 0, len(data))
	for _, item := range data {
		entry := toMap(item)
		if entry == nil {
			continue
		}
		if name, ok := entry["name"].(string); ok {
			names = append(names, name)
		}
	}
	return names, nil
}

func (p *envEmoteProvider) EmoteNames(ctx context.Context, channelID string) ([]string, error) {
	if p == nil || p.env == nil || channelID == "" {
		return nil, nil
	}
	key := "twitch:" + channelID + ":ai:emotes"
	if p.aiCache != nil {
		cached, err := p.aiCache.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		if cached != "" {
			var names []string
			if err := json.Unmarshal([]byte(cached), &names); err != nil {
				return nil, err
			}
			return names, nil
		}
	}
	names := make([]string, 0)
	if p.loader != nil {
		catalog, _ := p.loader.Get(ctx, channelID)
		for _, emote := range catalog.Emotes {
			names = append(names, emote.Name)
		}
	}
	if len(names) == 0 {
		global, err := p.fetchGlobalEmoteNames(ctx)
		if err != nil {
			return nil, err
		}
		names = global
	}
	if len(names) == 0 {
		return nil, nil
	}
	if len(names) > 40 {
		names = names[:40]
	}
	if p.aiCache != nil {
		encoded, err := marshalJSONNoEscape(names)
		if err != nil {
			return nil, err
		}
		if err := p.aiCache.Set(ctx, key, string(encoded), 3600*time.Second); err != nil {
			return nil, err
		}
	}
	return names, nil
}

// rolesRedisCache implements roles.Cache over the shared go-redis client.
type rolesRedisCache struct {
	env    *platform.Env
	caller string
}

func (c *rolesRedisCache) Get(ctx context.Context, key string) (string, bool, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return "", false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	value, err := client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (c *rolesRedisCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Set(ctx, key, value, ttl).Err()
}

func (c *rolesRedisCache) Del(ctx context.Context, key string) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Del(ctx, key).Err()
}

func (c *rolesRedisCache) RPush(ctx context.Context, key, value string) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.RPush(ctx, key, value).Err()
}

func (c *rolesRedisCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Expire(ctx, key, ttl).Err()
}

func (c *rolesRedisCache) LRange(ctx context.Context, key string) ([]string, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.LRange(ctx, key, 0, -1).Result()
}

func (c *rolesRedisCache) SRem(ctx context.Context, key string, members ...string) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values := make([]any, len(members))
	for index, member := range members {
		values[index] = member
	}
	return client.SRem(ctx, key, values...).Err()
}

func (c *rolesRedisCache) SMembers(ctx context.Context, key string) ([]string, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.SMembers(ctx, key).Result()
}

func (c *rolesRedisCache) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.HGetAll(ctx, key).Result()
}

func (c *rolesRedisCache) HDel(ctx context.Context, key string, fields ...string) error {
	client, err := envCacheClient(ctx, c.env, c.caller)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.HDel(ctx, key, fields...).Err()
}

type envLiveProvider struct {
	reader *roles.LiveStatusReader
}

func (p *envLiveProvider) CachedLiveStatus(ctx context.Context, channelID string) (roles.CachedLiveStatus, error) {
	if p == nil || p.reader == nil {
		return roles.CachedLiveStatus{}, errors.New("live status is not configured")
	}
	return p.reader.CachedLiveStatus(ctx, channelID)
}

type streamMetricsProvider struct {
	env *platform.Env
}

func (p *streamMetricsProvider) GetLiveSessionMetrics(ctx context.Context, channelID string, currentViewers *float64) *streams.LiveSessionMetrics {
	if p == nil || p.env == nil {
		return nil
	}
	database, err := mongoDatabaseFor(ctx, p.env, "stream_analytics")
	if err != nil {
		return nil
	}
	var cache redis.UniversalClient
	if p.env.Cache != nil {
		if client, cacheErr := p.env.Cache.Client(ctx, "stream_analytics"); cacheErr == nil {
			cache = client
		}
	}
	backend := streams.NewBackend(p.env, database, cache)
	service := streams.NewService(streams.Deps{
		Store: backend,
		Log:   p.env.Log,
		Clock: platform.ClockOf(p.env),
	})
	return service.GetLiveSessionMetrics(ctx, channelID, currentViewers)
}

type redisChatHistory struct {
	env *platform.Env
}

func (p *redisChatHistory) RecentMessages(ctx context.Context, channelID string, limit int) []map[string]any {
	if p == nil || p.env == nil || channelID == "" {
		return []map[string]any{}
	}
	if limit < 1 {
		limit = 1
	}
	client, err := envCacheClient(ctx, p.env, "ChatHistory")
	if err != nil {
		if p.env.Log != nil {
			_ = p.env.Log.Log(ctx, platform.LogLevelError, "ast_parser", "ChatHistory.getRecentMessages failed", map[string]any{
				"function":  "ChatHistory.getRecentMessages",
				"error":     err.Error(),
				"channelID": channelID,
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
		}
		return []map[string]any{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values, err := client.LRange(ctx, "twitch:"+channelID+":chat:history", 0, int64(limit-1)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return []map[string]any{}
		}
		if p.env.Log != nil {
			_ = p.env.Log.Log(ctx, platform.LogLevelError, "ast_parser", "ChatHistory.getRecentMessages failed", map[string]any{
				"function":  "ChatHistory.getRecentMessages",
				"error":     err.Error(),
				"channelID": channelID,
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
		}
		return []map[string]any{}
	}
	rows := make([]map[string]any, 0, len(values))
	for _, raw := range values {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			if p.env.Log != nil {
				_ = p.env.Log.Log(ctx, platform.LogLevelError, "ast_parser", "ChatHistory.getRecentMessages failed", map[string]any{
					"function":  "ChatHistory.getRecentMessages",
					"error":     err.Error(),
					"channelID": channelID,
				}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
			}
			return []map[string]any{}
		}
		if parsed == nil {
			parsed = map[string]any{}
		}
		rows = append(rows, parsed)
	}
	return rows
}
