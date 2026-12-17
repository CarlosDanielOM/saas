package aiusagebackfill

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/backfill"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

// store is the thin adapter from the backfill service to MongoDB collections,
// the shared usage Valkey/Redis scripts and the read-only Polar history client.
type store struct {
	env        *platform.Env
	db         *mongo.Database
	client     redis.UniversalClient
	cache      usage.Cache
	mongoStore *usage.MongoStore
	polar      *backfill.PolarHistory
	clock      platform.Clock
	cfg        Config
}

func newStore(env *platform.Env, db *mongo.Database, client redis.UniversalClient, cfg Config) *store {
	clock := platform.ClockOf(env)
	var doer platform.Doer
	if env != nil {
		doer = env.HTTP
	}
	return &store{
		env:        env,
		db:         db,
		client:     client,
		cache:      usage.NewRedisCache(client),
		mongoStore: usage.NewMongoStore(db),
		polar:      backfill.NewPolarHistory(doer, platform.VarsOf(env)),
		clock:      clock,
		cfg:        cfg,
	}
}

func (s *store) Now() time.Time {
	return s.clock.Now().UTC().Truncate(time.Millisecond)
}

func (s *store) Sleep(ctx context.Context, d time.Duration) error {
	return s.clock.Sleep(ctx, d)
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) error {
	if s.env == nil || s.env.Log == nil {
		return nil
	}
	return s.env.Log.Log(ctx, level, backfill.WorkerLabel, message, fields, opt)
}

func (s *store) ClaimUsageJob(ctx context.Context) (string, error) {
	if s.cache == nil {
		return "", errors.New("AI usage backfill cache is unavailable")
	}
	return usage.ClaimUsageJob(ctx, s.cache, usage.UsageQueues[1], s.Now())
}

func (s *store) CompleteUsageJob(ctx context.Context, raw string) error {
	if s.cache == nil {
		return errors.New("AI usage backfill cache is unavailable")
	}
	return usage.CompleteUsageJob(ctx, s.cache, usage.UsageQueues[1], raw)
}

func (s *store) FailUsageJob(ctx context.Context, raw string, invalid bool, maxAttempts int64) (int64, error) {
	if s.cache == nil {
		return 0, errors.New("AI usage backfill cache is unavailable")
	}
	return usage.FailUsageJob(ctx, s.cache, usage.UsageQueues[1], raw, invalid, int(maxAttempts))
}

func (s *store) ReleaseDedupe(ctx context.Context, dedupeKey, owner string) error {
	if s.cache == nil {
		return errors.New("AI usage backfill cache is unavailable")
	}
	_, err := s.cache.Eval(ctx, backfill.ReleaseLockLua, []string{dedupeKey}, owner)
	return err
}

func (s *store) AcquireSweepLock(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	if s.cache == nil {
		return false, errors.New("AI usage backfill cache is unavailable")
	}
	return s.cache.SetNX(ctx, key, owner, ttl)
}

func (s *store) ReleaseSweepLock(ctx context.Context, key, owner string) error {
	return s.ReleaseDedupe(ctx, key, owner)
}

func (s *store) AcquireConsumer(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	if s.cache == nil {
		return false, errors.New("AI usage backfill cache is unavailable")
	}
	return s.cache.SetNX(ctx, backfill.ConsumerKey, token, ttl)
}

func (s *store) RenewConsumer(ctx context.Context, token string, _ time.Duration) (bool, error) {
	if s.cache == nil {
		return false, errors.New("AI usage backfill cache is unavailable")
	}
	value, err := s.cache.Eval(ctx, backfill.ExtendConsumerLua, []string{backfill.ConsumerKey}, token)
	if err != nil {
		return false, err
	}
	return luaIsOne(value), nil
}

func (s *store) ReleaseConsumer(ctx context.Context, token string) error {
	return s.ReleaseDedupe(ctx, backfill.ConsumerKey, token)
}

func (s *store) ReclaimProcessing(ctx context.Context) error {
	if s.cache == nil {
		return errors.New("AI usage backfill cache is unavailable")
	}
	queue := usage.UsageQueues[1]
	_, err := s.cache.Eval(ctx, backfill.ReclaimProcessingLua, []string{queue.Processing, queue.Queue})
	return err
}

func (s *store) FindJobUser(ctx context.Context, channelID string) (*backfill.JobUser, error) {
	if s.db == nil {
		return nil, errors.New("AI usage backfill Mongo database is unavailable")
	}
	var raw bson.M
	err := s.db.Collection(usage.UsersCollectionName).FindOne(
		ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}},
		options.FindOne().SetProjection(bson.M{"plan_tier": 1, "polar_sh_customer_id": 1}),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &backfill.JobUser{
		CustomerID: doc.String(raw, "polar_sh_customer_id"),
		PlanTier:   doc.String(raw, "plan_tier"),
	}, nil
}

func (s *store) FindSweepUsers(ctx context.Context) ([]backfill.SweepUser, error) {
	if s.db == nil {
		return nil, errors.New("AI usage backfill Mongo database is unavailable")
	}
	filter := bson.M{
		"polar_sh_customer_id": bson.M{"$type": "string", "$ne": ""},
		"accounts": bson.M{"$elemMatch": bson.M{
			"type": "twitch",
			"id":   bson.M{"$type": "string", "$ne": ""},
		}},
	}
	cursor, err := s.db.Collection(usage.UsersCollectionName).Find(
		ctx,
		filter,
		options.Find().SetProjection(bson.M{"accounts": 1, "polar_sh_customer_id": 1, "plan_tier": 1}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())

	users := make([]backfill.SweepUser, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		accounts := make([]backfill.Account, 0)
		for _, item := range doc.Array(raw, "accounts") {
			entry := doc.Map(item)
			if entry == nil || doc.String(entry, "type") != "twitch" {
				continue
			}
			idValue := doc.Get(entry, "id")
			if !jsTruthy(idValue) {
				continue
			}
			accounts = append(accounts, backfill.Account{Type: "twitch", ID: jsString(idValue)})
		}
		users = append(users, backfill.SweepUser{
			CustomerID: doc.String(raw, "polar_sh_customer_id"),
			PlanTier:   doc.String(raw, "plan_tier"),
			Accounts:   accounts,
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

func (s *store) EnqueueBackfill(ctx context.Context, input usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error) {
	if s.cache == nil {
		return usage.BackfillEnqueueResult{}, errors.New("AI usage backfill cache is unavailable")
	}
	return usage.EnqueueAiUsageBackfill(ctx, s.cache, input)
}

func (s *store) SyncBackfill(ctx context.Context, job usage.AiUsageBackfillJob, now time.Time) (usage.AiUsageBackfillResult, error) {
	return s.polar.Sync(ctx, s.mongoStore, s.cache, job, syncOptions(s.cfg), now)
}

func luaIsOne(value any) bool {
	switch v := value.(type) {
	case int64:
		return v == 1
	case int:
		return v == 1
	case int32:
		return v == 1
	case uint64:
		return v == 1
	case float64:
		return v == 1
	case string:
		parsed, err := strconv.ParseInt(v, 10, 64)
		return err == nil && parsed == 1
	case []byte:
		parsed, err := strconv.ParseInt(string(v), 10, 64)
		return err == nil && parsed == 1
	default:
		return false
	}
}

func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case bool:
		return v
	case int:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case uint:
		return v != 0
	case uint64:
		return v != 0
	default:
		return true
	}
}

func jsString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(v)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case uint64:
		return strconv.FormatUint(v, 10)
	default:
		return ""
	}
}
