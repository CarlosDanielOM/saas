package temporaryroles

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/ast"
	"dimacron/internal/platform"
	"dimacron/internal/roles"
)

type store struct {
	env        *platform.Env
	cache      redis.UniversalClient
	cachePort  roles.Cache
	vips       *mongo.Collection
	moderators *mongo.Collection
	remover    *roles.Remover
	announcer  *roles.Announcer
	live       *roles.LiveStatusReader
	cfg        Config
}

type redisCacheAdapter struct {
	client redis.UniversalClient
}

func newRedisCacheAdapter(client redis.UniversalClient) roles.Cache {
	return &redisCacheAdapter{client: client}
}

func (c *redisCacheAdapter) ensure(ctx context.Context) error {
	if c == nil || c.client == nil {
		return errors.New("roles: cache client is not configured")
	}
	if ctx == nil {
		return errors.New("roles: nil context")
	}
	return nil
}

func (c *redisCacheAdapter) Get(ctx context.Context, key string) (string, bool, error) {
	if err := c.ensure(ctx); err != nil {
		return "", false, err
	}
	value, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (c *redisCacheAdapter) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if err := c.ensure(ctx); err != nil {
		return err
	}
	return c.client.Set(ctx, key, value, ttl).Err()
}

func (c *redisCacheAdapter) Del(ctx context.Context, key string) error {
	if err := c.ensure(ctx); err != nil {
		return err
	}
	return c.client.Del(ctx, key).Err()
}

func (c *redisCacheAdapter) RPush(ctx context.Context, key, value string) error {
	if err := c.ensure(ctx); err != nil {
		return err
	}
	return c.client.RPush(ctx, key, value).Err()
}

func (c *redisCacheAdapter) Expire(ctx context.Context, key string, ttl time.Duration) error {
	if err := c.ensure(ctx); err != nil {
		return err
	}
	return c.client.Expire(ctx, key, ttl).Err()
}

func (c *redisCacheAdapter) LRange(ctx context.Context, key string) ([]string, error) {
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	return c.client.LRange(ctx, key, 0, -1).Result()
}

func (c *redisCacheAdapter) SRem(ctx context.Context, key string, members ...string) error {
	if err := c.ensure(ctx); err != nil {
		return err
	}
	args := make([]any, len(members))
	for index, member := range members {
		args[index] = member
	}
	return c.client.SRem(ctx, key, args...).Err()
}

func (c *redisCacheAdapter) SMembers(ctx context.Context, key string) ([]string, error) {
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	return c.client.SMembers(ctx, key).Result()
}

func (c *redisCacheAdapter) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	return c.client.HGetAll(ctx, key).Result()
}

func (c *redisCacheAdapter) HDel(ctx context.Context, key string, fields ...string) error {
	if err := c.ensure(ctx); err != nil {
		return err
	}
	return c.client.HDel(ctx, key, fields...).Err()
}

type activityAdapter struct {
	recorder ast.ActivityRecorder
	env      *platform.Env
}

func (a activityAdapter) RecordBotMessage(ctx context.Context, activity roles.BotMessageActivity) {
	if a.recorder == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	data := map[string]any{"origin": activity.Origin}
	if activity.MessageID != "" {
		data["messageId"] = activity.MessageID
	}
	if activity.HTTPStatus > 0 {
		data["httpStatus"] = activity.HTTPStatus
	}
	if activity.TwitchMessage != "" {
		data["twitchMessage"] = activity.TwitchMessage
	}
	at := platform.Now(a.env)
	input := ast.ActivityInput{
		Kind:       "bot_message",
		Name:       activity.Origin,
		ChannelID:  activity.ChannelID,
		Outcome:    activity.Outcome,
		Reason:     activity.Reason,
		Text:       activity.Text,
		Ref:        activity.MessageID,
		DurationMs: activity.DurationMs,
		Data:       data,
		At:         at,
		Service:    "cron",
	}
	_ = a.recorder.Record(context.WithoutCancel(ctx), input)
}

func newStore(env *platform.Env, cache redis.UniversalClient, db *mongo.Database, cfg Config) *store {
	cachePort := newRedisCacheAdapter(cache)
	activity := activityAdapter{recorder: ast.NewMongoActivityRecorder(env), env: env}
	sender := roles.NewSender(env, activity)
	return &store{
		env:        env,
		cache:      cache,
		cachePort:  cachePort,
		vips:       db.Collection(vipCollection),
		moderators: db.Collection(temporaryModCollection),
		remover:    roles.NewRemover(env, cachePort),
		announcer:  roles.NewAnnouncer(env, cachePort, sender),
		live:       roles.NewLiveStatusReader(env, cachePort),
		cfg:        cfg,
	}
}

func (s *store) Now() time.Time {
	if s == nil {
		return platform.Now(nil)
	}
	return platform.Now(s.env)
}

func (s *store) Sleep(ctx context.Context, d time.Duration) error {
	if s != nil && s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Sleep(ctx, d)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return platform.ClockOf(nil).Sleep(ctx, d)
}

func (s *store) AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	return redisadapter.AcquireLease(ctx, s.cache, s.cfg.LockKey, token, ttl)
}

func (s *store) RenewLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	return redisadapter.RenewLease(ctx, s.cache, s.cfg.LockKey, token, ttl)
}

func (s *store) ReleaseLock(ctx context.Context, token string) error {
	return redisadapter.ReleaseLease(ctx, s.cache, s.cfg.LockKey, token)
}

func (s *store) FindExpiringVips(ctx context.Context, limit int64) ([]map[string]any, error) {
	return s.findRaw(ctx, s.vips,
		bson.D{{Key: "vip", Value: true}},
		bson.D{
			{Key: "_id", Value: 1},
			{Key: "channelID", Value: 1},
			{Key: "userID", Value: 1},
			{Key: "username", Value: 1},
			{Key: "expireTimestamp", Value: 1},
			{Key: "expireDate", Value: 1},
		},
		limit,
	)
}

func (s *store) DeleteVip(ctx context.Context, id any) error {
	_, err := s.vips.DeleteOne(ctx, bson.D{{Key: "_id", Value: id}})
	return err
}

func (s *store) FindExpiringModerators(ctx context.Context, now time.Time, limit int64) ([]map[string]any, error) {
	return s.findRaw(ctx, s.moderators,
		bson.D{{Key: "expireTimestamp", Value: bson.D{{Key: "$lte", Value: now}}}},
		bson.D{
			{Key: "_id", Value: 1},
			{Key: "channelID", Value: 1},
			{Key: "userID", Value: 1},
			{Key: "username", Value: 1},
			{Key: "expireTimestamp", Value: 1},
		},
		limit,
	)
}

func (s *store) DeleteModerator(ctx context.Context, id any) error {
	_, err := s.moderators.DeleteOne(ctx, bson.D{{Key: "_id", Value: id}})
	return err
}

func (s *store) findRaw(
	ctx context.Context,
	collection *mongo.Collection,
	filter bson.D,
	projection bson.D,
	limit int64,
) ([]map[string]any, error) {
	cursor, err := collection.Find(ctx, filter, options.Find().
		SetProjection(projection).
		SetLimit(limit))
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cursor.Close(closeCtx)
	}()
	rows := make([]map[string]any, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, map[string]any(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *store) RemoveVIP(ctx context.Context, channelID, userID string) roles.RemovalResult {
	return s.remover.RemoveVIP(ctx, channelID, userID)
}

func (s *store) RemoveModerator(ctx context.Context, channelID, userID string) roles.RemovalResult {
	return s.remover.RemoveModerator(ctx, channelID, userID)
}

func (s *store) EnqueueAnnouncement(ctx context.Context, channelID, role, username, userID string) error {
	return s.announcer.Enqueue(ctx, channelID, role, username, userID)
}

func (s *store) FlushAnnouncements(ctx context.Context, channelID string) (int, error) {
	result, err := s.announcer.Flush(ctx, channelID)
	return result.Sent, err
}

func (s *store) LiveStatus(ctx context.Context, channelID string) (bool, error) {
	status, err := s.live.CachedLiveStatus(ctx, channelID)
	if err != nil {
		return false, err
	}
	return status.IsLive, nil
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any, channelID string) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = s.env.Log.Log(ctx, level, logWorker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
		ChannelID:   channelID,
	})
}
