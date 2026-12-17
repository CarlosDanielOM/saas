package streammemory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

type store struct {
	env          *platform.Env
	cache        redis.UniversalClient
	db           *mongo.Database
	queueClient  *queue.Client
	twitchClient *twitch.Client
	embeddings   *memory.EmbeddingsClient
	qdrant       *memory.QdrantClient
}

func newStore(ctx context.Context, env *platform.Env) (*store, error) {
	if env == nil || env.Cache == nil {
		return nil, errors.New("stream-memory: cache is not configured")
	}
	if env.Mongo == nil {
		return nil, errors.New("stream-memory: mongo is not configured")
	}
	cache, err := env.Cache.Client(ctx, "StreamMemoryWorker")
	if err != nil {
		return nil, err
	}
	if cache == nil {
		return nil, errors.New("stream-memory: cache client is nil")
	}
	db, err := env.Mongo.Database(ctx, "StreamMemoryWorker")
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("stream-memory: mongo database is nil")
	}
	twitchClient := twitch.New(env)
	st := &store{
		env:          env,
		cache:        cache,
		db:           db,
		queueClient:  queue.New(db, cache),
		twitchClient: twitchClient,
		embeddings:   memory.NewEmbeddingsClient(env),
	}
	if _, twitchErr := twitchClient.GetTwitchAccountsFromDB(ctx); twitchErr != nil {
		st.log(ctx, platform.LogLevelError, "stream_memory", "TwitchStreamers.getTwitchAccountsFromDB", map[string]any{
			"function": "TwitchStreamers.getTwitchAccountsFromDB",
			"error":    twitchErr.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationBoth})
	}
	return st, nil
}

func (s *store) Now() time.Time {
	if s != nil && s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

func (s *store) log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = s.env.Log.Log(ctx, level, worker, message, fields, opt)
}

// Log implements ServiceDeps.
func (s *store) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) {
	s.log(ctx, level, worker, message, fields, opt)
}

// RecordJobMetric implements ServiceDeps.
func (s *store) RecordJobMetric(ctx context.Context, input memory.StreamMemoryJobMetricInput) {
	memory.RecordStreamMemoryJobMetric(ctx, s.env, input)
}

// LogError implements memory.MemoryStore.
func (s *store) LogError(ctx context.Context, function string, fields map[string]any) {
	channelID := doc.String(fields, "channelID")
	s.log(ctx, platform.LogLevelError, "stream_memory", "Memory service error", fields, platform.LogOptions{
		Destination: platform.LogDestinationBoth,
		ChannelID:   channelID,
	})
}

func (s *store) getQdrant() (*memory.QdrantClient, error) {
	if s.qdrant != nil {
		return s.qdrant, nil
	}
	vars := varsFor(s.env)
	client, err := memory.NewQdrantClient(vars, s.env.HTTP)
	if err != nil {
		return nil, err
	}
	s.qdrant = client
	return client, nil
}

func (s *store) UpsertMemoryEmbedding(ctx context.Context, params memory.EmbeddingUpsertParams) error {
	client, err := s.getQdrant()
	if err != nil {
		return errors.New("Failed to upsert channel memory embedding")
	}
	return memory.UpsertChannelMemoryEmbedding(ctx, client, s.embeddings, params)
}

func (s *store) DeleteMemoryEmbedding(ctx context.Context, pointID int64, channelID, memoryID string) error {
	client, err := s.getQdrant()
	if err != nil {
		return errors.New("Failed to delete channel memory embedding")
	}
	return memory.DeleteChannelMemoryEmbedding(ctx, client, pointID, channelID, memoryID)
}

// RetrieveChatWindow implements memory.SummaryContextStore.
func (s *store) RetrieveChatWindow(ctx context.Context, params memory.ChatWindowParams) memory.ChatWindowResult {
	client, err := s.getQdrant()
	if err != nil {
		return memory.ChatWindowResult{Error: true, Message: "Failed to retrieve chat window context", Items: []memory.ChatMessageItem{}}
	}
	return memory.RetrieveChannelChatWindow(ctx, client, params)
}

// ----- Worker cache/queue adapter methods -----

func (s *store) AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redisadapter.AcquireLease(ctx, s.cache, key, token, ttl)
}

func (s *store) RenewLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redisadapter.RenewLease(ctx, s.cache, key, token, ttl)
}

func (s *store) ReleaseLock(ctx context.Context, key, token string) error {
	return redisadapter.ReleaseLease(ctx, s.cache, key, token)
}

func (s *store) BLMove(ctx context.Context, source, destination string, timeout time.Duration) (string, error) {
	result, err := s.cache.BLMove(ctx, source, destination, "LEFT", "RIGHT", timeout).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return result, nil
}

func (s *store) RPopLPush(ctx context.Context, source, destination string) (string, error) {
	result, err := s.cache.RPopLPush(ctx, source, destination).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return result, nil
}

func (s *store) LPush(ctx context.Context, key, value string) error {
	return s.cache.LPush(ctx, key, value).Err()
}

func (s *store) RPush(ctx context.Context, key, value string) error {
	return s.cache.RPush(ctx, key, value).Err()
}

func (s *store) LRem(ctx context.Context, key string, count int64, value string) (int64, error) {
	return s.cache.LRem(ctx, key, count, value).Result()
}

func (s *store) EvalInt(ctx context.Context, script string, keys []string, args []string) (int64, error) {
	redisArgs := make([]any, len(args))
	for i, arg := range args {
		redisArgs[i] = arg
	}
	result, err := s.cache.Eval(ctx, script, keys, redisArgs...).Result()
	if err != nil {
		return 0, err
	}
	switch typed := result.(type) {
	case int64:
		return typed, nil
	case int:
		return int64(typed), nil
	case int32:
		return int64(typed), nil
	case uint64:
		return int64(typed), nil
	case string:
		var parsed int64
		_, scanErr := fmt.Sscan(typed, &parsed)
		return parsed, scanErr
	default:
		return 0, fmt.Errorf("unexpected redis eval result %T", result)
	}
}

// QueueOps delegation to the shared internal/queue client.

func (s *store) Claim(ctx context.Context, job queue.Job, queueKey, owner string) (queue.ClaimResult, error) {
	return s.queueClient.Claim(ctx, job, queueKey, owner)
}

func (s *store) Complete(ctx context.Context, claim queue.Claim) (bool, error) {
	return s.queueClient.Complete(ctx, claim)
}

func (s *store) Retry(ctx context.Context, claim queue.Claim, job queue.Job, due time.Time) (bool, error) {
	return s.queueClient.Retry(ctx, claim, job, due)
}

func (s *store) Dead(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	return s.queueClient.Dead(ctx, claim, reason)
}

func (s *store) Uncertain(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	return s.queueClient.Uncertain(ctx, claim, reason)
}

func (s *store) Renew(ctx context.Context, claim queue.Claim) (bool, error) {
	return s.queueClient.Renew(ctx, claim)
}

func (s *store) AssertActive(ctx context.Context, claim queue.Claim) (bool, error) {
	return s.queueClient.AssertActive(ctx, claim)
}

func (s *store) Recover(ctx context.Context, queueKey string, opts queue.RecoverOptions) (queue.RecoverResult, error) {
	return s.queueClient.Recover(ctx, queueKey, opts)
}

func (s *store) GetStreamerIDs(ctx context.Context) ([]string, error) {
	ids, err := s.twitchClient.GetTwitchStreamers(ctx)
	if err != nil {
		s.log(ctx, platform.LogLevelError, "stream_memory", "TwitchStreamers.getTwitchStreamers", map[string]any{
			"function": "TwitchStreamers.getTwitchStreamers",
			"error":    err.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationBoth})
		return []string{}, nil
	}
	if ids == nil {
		return []string{}, nil
	}
	return ids, nil
}

func (s *store) EnqueueMaintenanceJob(ctx context.Context, channelID, cadence, periodToken, requestedBy, reason string) (memory.EnqueueJobResult, error) {
	return memory.EnqueueMemoryMaintenanceJob(ctx, s.queueClient, varsFor(s.env), s.Now(), memory.EnqueueMemoryMaintenanceJobInput{
		ChannelID:   channelID,
		Cadence:     cadence,
		PeriodToken: periodToken,
		Reason:      reason,
		RequestedBy: requestedBy,
	})
}

// ----- Mongo adapters -----

func (s *store) collection(name string) *mongo.Collection {
	return s.db.Collection(name)
}

func findOneDocument(ctx context.Context, collection *mongo.Collection, filter any) (map[string]any, error) {
	var document bson.M
	err := collection.FindOne(ctx, filter).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return document, nil
}

func findOneDocumentSorted(ctx context.Context, collection *mongo.Collection, filter any, sort bson.D) (map[string]any, error) {
	var document bson.M
	err := collection.FindOne(ctx, filter, options.FindOne().SetSort(sort)).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return document, nil
}

func findDocuments(ctx context.Context, collection *mongo.Collection, filter any, sort bson.D, limit int64) ([]map[string]any, error) {
	findOptions := options.Find().SetSort(sort)
	if limit > 0 {
		findOptions.SetLimit(limit)
	}
	cursor, err := collection.Find(ctx, filter, findOptions)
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
		out = append(out, document)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func idFilterValue(id string) any {
	trimmed := strings.TrimSpace(id)
	if oid, err := bson.ObjectIDFromHex(trimmed); err == nil {
		return oid
	}
	return trimmed
}

func (s *store) FindSessionByID(ctx context.Context, channelID, sessionID string) (map[string]any, error) {
	filter := bson.D{{Key: "channelID", Value: channelID}, {Key: "_id", Value: idFilterValue(sessionID)}}
	return findOneDocument(ctx, s.collection(memory.CollectionStreamSessions), filter)
}

func (s *store) FindSessionByStreamID(ctx context.Context, channelID, streamID string) (map[string]any, error) {
	filter := bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "stream_id", Value: streamID},
		{Key: "ended_at", Value: bson.D{{Key: "$ne", Value: nil}}},
	}
	return findOneDocumentSorted(ctx, s.collection(memory.CollectionStreamSessions), filter, bson.D{{Key: "ended_at", Value: -1}})
}

func (s *store) FindLatestClosedSession(ctx context.Context, channelID string) (map[string]any, error) {
	filter := bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "ended_at", Value: bson.D{{Key: "$ne", Value: nil}}},
	}
	return findOneDocumentSorted(ctx, s.collection(memory.CollectionStreamSessions), filter, bson.D{{Key: "ended_at", Value: -1}})
}

func (s *store) FindSnapshots(ctx context.Context, channelID string, sessionID any) ([]map[string]any, error) {
	filter := bson.D{{Key: "channelID", Value: channelID}, {Key: "session_id", Value: sessionID}}
	return findDocuments(ctx, s.collection(memory.CollectionStreamViewerSnapshots), filter, bson.D{{Key: "captured_at", Value: 1}}, 0)
}

func (s *store) FindMemories(ctx context.Context, channelID, status string, limit int) ([]map[string]any, error) {
	filter := bson.D{{Key: "channelID", Value: channelID}, {Key: "status", Value: status}}
	return findDocuments(ctx, s.collection(memory.CollectionChannelAIMemory), filter, bson.D{{Key: "updatedAt", Value: -1}}, int64(limit))
}

// GetPersonality implements memory.MemoryStore / DecisionStore.
func (s *store) GetPersonality(ctx context.Context, channelID string) (map[string]any, error) {
	filter := bson.D{{Key: "channelID", Value: channelID}}
	return findOneDocument(ctx, s.collection(memory.CollectionChannelAIPersonality), filter)
}

// FindPersonality implements memory.DecisionStore.
func (s *store) FindPersonality(ctx context.Context, channelID string) (map[string]any, error) {
	return s.GetPersonality(ctx, channelID)
}

func (s *store) GetStreamerAccount(ctx context.Context, channelID string) (*memory.StreamerAccount, error) {
	account, err := s.twitchClient.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		return nil, nil
	}
	if account == nil {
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

func (s *store) GetLanguage(ctx context.Context, channelID string) (string, error) {
	personality, err := s.GetPersonality(ctx, channelID)
	if err != nil {
		return "", err
	}
	if personality == nil {
		return "", nil
	}
	return doc.String(personality, "language"), nil
}

func (s *store) GetRunConfig(ctx context.Context, channelID string) (memory.RunConfig, error) {
	personality, err := s.GetPersonality(ctx, channelID)
	if err != nil {
		return memory.RunConfig{}, err
	}
	return memory.RunConfigFromPersonality(personality), nil
}

func (s *store) FindMemoryByID(ctx context.Context, channelID, memoryID string) (map[string]any, error) {
	filter := bson.D{{Key: "channelID", Value: channelID}, {Key: "_id", Value: idFilterValue(memoryID)}}
	return findOneDocument(ctx, s.collection(memory.CollectionChannelAIMemory), filter)
}

func (s *store) FindMemoryByFingerprint(ctx context.Context, channelID, fingerprint string) (map[string]any, error) {
	filter := bson.D{{Key: "channelID", Value: channelID}, {Key: "fingerprint", Value: fingerprint}}
	return findOneDocument(ctx, s.collection(memory.CollectionChannelAIMemory), filter)
}

func (s *store) CountMemories(ctx context.Context, channelID, status string) (int64, error) {
	filter := bson.D{{Key: "channelID", Value: channelID}, {Key: "status", Value: status}}
	return s.collection(memory.CollectionChannelAIMemory).CountDocuments(ctx, filter)
}

func (s *store) InsertMemory(ctx context.Context, document map[string]any) error {
	_, err := s.collection(memory.CollectionChannelAIMemory).InsertOne(ctx, document)
	return err
}

func (s *store) SaveMemory(ctx context.Context, memoryDoc map[string]any) error {
	id, exists := memoryDoc["_id"]
	if !exists {
		return errors.New("stream-memory: memory document has no _id")
	}
	setFields := make(bson.M, len(memoryDoc))
	for key, value := range memoryDoc {
		if key == "_id" {
			continue
		}
		setFields[key] = value
	}
	_, err := s.collection(memory.CollectionChannelAIMemory).UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}},
		bson.D{{Key: "$set", Value: setFields}})
	return err
}

func (s *store) DeleteMemory(ctx context.Context, channelID, memoryID string) error {
	filter := bson.D{{Key: "channelID", Value: channelID}, {Key: "_id", Value: idFilterValue(memoryID)}}
	_, err := s.collection(memory.CollectionChannelAIMemory).DeleteOne(ctx, filter)
	return err
}

func (s *store) UpdateMemoryQdrantPointID(ctx context.Context, memoryID any, pointID int64) error {
	_, err := s.collection(memory.CollectionChannelAIMemory).UpdateOne(ctx,
		bson.D{{Key: "_id", Value: memoryID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "qdrantPointID", Value: pointID}}}})
	return err
}

func (s *store) UpsertSummary(ctx context.Context, channelID, sessionID, source string, setFields map[string]any, setOnInsert map[string]any) (string, error) {
	filter := bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "stream_session_id", Value: idFilterValue(sessionID)},
		{Key: "source", Value: source},
	}
	update := bson.D{
		{Key: "$set", Value: setFields},
		{Key: "$setOnInsert", Value: setOnInsert},
	}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)
	var document bson.M
	err := s.collection(memory.CollectionChannelStreamSummaries).FindOneAndUpdate(ctx, filter, update, opts).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return memory.IDString(doc.Get(document, "_id")), nil
}

func (s *store) FindUserByTwitchAccount(ctx context.Context, channelID string) (map[string]any, error) {
	filter := bson.D{
		{Key: "accounts.id", Value: channelID},
		{Key: "accounts.type", Value: "twitch"},
	}
	return findOneDocument(ctx, s.collection(memory.CollectionUsers), filter)
}

// RunStreamMemoryWorkflow is implemented by WorkerService wiring the memory
// workflow service; the method itself lives in worker.go's runtime wrapper.
