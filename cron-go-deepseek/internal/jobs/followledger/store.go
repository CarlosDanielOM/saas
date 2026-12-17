package followledger

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/ledger"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

const (
	cacheCaller = "FollowLedgerWorker"
	mongoCaller = "FollowLedgerWorker"
	workerTag   = "follow_ledger"
)

type store struct {
	env    *platform.Env
	clock  platform.Clock
	cache  redis.UniversalClient
	engine *ledger.Engine
}

type accountSyncStore struct {
	*ledger.MongoStore
	accounts ledger.AccountDirectory
}

func (s *accountSyncStore) ResolveStreamer(ctx context.Context, channelID string) (ledger.Streamer, error) {
	if s.accounts == nil {
		return s.MongoStore.ResolveStreamer(ctx, channelID)
	}
	account, err := s.accounts.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		if ctx.Err() != nil {
			return ledger.Streamer{}, ctx.Err()
		}
		return ledger.Streamer{}, nil
	}
	if account == nil || account.ID == "" {
		return ledger.Streamer{}, nil
	}
	streamer := ledger.Streamer{
		Exists:         true,
		Login:          ledger.NormalizeValue(account.Name),
		HasPermissions: account.HasPermissions == "true",
	}
	if !streamer.HasPermissions {
		return streamer, nil
	}
	token, tokenErr := s.accounts.GetAccountTokenByID(ctx, channelID, "twitch", "")
	if ctx.Err() != nil {
		return ledger.Streamer{}, ctx.Err()
	}
	if tokenErr != nil || token == "" {
		streamer.TokenUnavailable = true
	}
	return streamer, nil
}

type engineLogger struct {
	env *platform.Env
}

func (l engineLogger) Log(ctx context.Context, level, message string, fields map[string]any) {
	logEvent(l.env, ctx, level, message, fields, "")
}

func clockOf(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}

func logEvent(env *platform.Env, ctx context.Context, level, message string, fields map[string]any, channelID string) {
	if env == nil || env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if fields == nil {
		fields = map[string]any{}
	}
	_ = env.Log.Log(ctx, level, workerTag, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
		ChannelID:   channelID,
	})
}

func newStore(env *platform.Env, cache redis.UniversalClient, db *mongo.Database) *store {
	clock := clockOf(env)
	mongoStore := ledger.NewMongoStore(db)
	var syncStore ledger.SyncStore = mongoStore
	if env != nil {
		if directory, ok := env.Twitch.(ledger.AccountDirectory); ok {
			syncStore = &accountSyncStore{MongoStore: mongoStore, accounts: directory}
		}
	}
	fetcher := &ledger.TwitchFetcher{}
	if env != nil {
		fetcher.Twitch = env.Twitch
	}
	engine := ledger.NewEngine(syncStore, fetcher, clock, engineLogger{env: env})
	return &store{
		env:    env,
		clock:  clock,
		cache:  cache,
		engine: engine,
	}
}

func (s *store) RefreshAccounts(ctx context.Context) {
	if s == nil || s.env == nil {
		return
	}
	directory, ok := s.env.Twitch.(ledger.AccountDirectory)
	if !ok {
		return
	}
	_, _ = directory.GetTwitchAccountsFromDB(ctx)
}

func (s *store) Now() time.Time {
	return s.clock.Now()
}

func (s *store) After(d time.Duration) <-chan time.Time {
	return s.clock.After(d)
}

func (s *store) Sleep(ctx context.Context, d time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return s.clock.Sleep(ctx, d)
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any, channelID string) {
	logEvent(s.env, ctx, level, message, fields, channelID)
}

func (s *store) requireCache() (redis.UniversalClient, error) {
	if s.cache == nil {
		return nil, errors.New("follow-ledger: cache client is not configured")
	}
	return s.cache, nil
}

func (s *store) AcquireDailyLock(ctx context.Context, key, runID string, ttl time.Duration) (bool, error) {
	cache, err := s.requireCache()
	if err != nil {
		return false, err
	}
	acquired, err := cache.SetNX(ctx, key, runID, ttl).Result()
	if err != nil {
		return false, err
	}
	return acquired, nil
}

func (s *store) ReleaseDailyLock(ctx context.Context, key, runID string) error {
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	current, err := cache.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return err
	}
	if current == runID {
		return cache.Del(ctx, key).Err()
	}
	return nil
}

func (s *store) AcquireChannelLock(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	cache, err := s.requireCache()
	if err != nil {
		return false, err
	}
	acquired, err := cache.SetNX(ctx, key, value, ttl).Result()
	if err != nil {
		return false, err
	}
	return acquired, nil
}

func (s *store) ReleaseChannelLock(ctx context.Context, key string) error {
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	return cache.Del(ctx, key).Err()
}

func (s *store) PopJob(ctx context.Context, timeout time.Duration) (string, bool, error) {
	cache, err := s.requireCache()
	if err != nil {
		return "", false, err
	}
	result, err := cache.BLPop(ctx, timeout, queue.CronJobsQueueKey).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if len(result) < 2 {
		return "", false, nil
	}
	return result[1], true, nil
}

func (s *store) PushQueue(ctx context.Context, payload string) error {
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	return cache.RPush(ctx, queue.CronJobsQueueKey, payload).Err()
}

func (s *store) PushDeadLetter(ctx context.Context, payload string) error {
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	return cache.RPush(ctx, queue.CronJobsDeadLetterKey, payload).Err()
}

func (s *store) ClearDedupe(ctx context.Context, dedupeKey string) error {
	key := ledger.NormalizeValue(dedupeKey)
	if key == "" {
		return nil
	}
	cache, err := s.requireCache()
	if err != nil {
		return err
	}
	return cache.Del(ctx, key).Err()
}

func (s *store) ListChannelIDs(ctx context.Context) []string {
	return s.engine.SyncChannelIDs(ctx)
}

func (s *store) SyncChannel(ctx context.Context, channelID string, opts ledger.SyncOptions) ledger.SyncResult {
	return s.engine.SyncChannel(ctx, channelID, opts)
}
