package chatlogretention

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/integrations/qdrant"
	"dimacron/internal/platform"
)

type store struct {
	env    *platform.Env
	cache  redis.UniversalClient
	qdrant qdrant.RetentionClient
}

func newStore(env *platform.Env, cache redis.UniversalClient, client qdrant.RetentionClient) *store {
	return &store{env: env, cache: cache, qdrant: client}
}

func (s *store) Now() time.Time {
	return s.env.Clock.Now()
}

func (s *store) Completed(ctx context.Context) (string, error) {
	return s.getString(ctx, completedKey)
}

func (s *store) Attempts(ctx context.Context, day string) (string, error) {
	return s.getString(ctx, attemptsKey(day))
}

func (s *store) getString(ctx context.Context, key string) (string, error) {
	if s.cache == nil {
		return "", errors.New("cache client is not configured")
	}
	value, err := s.cache.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return value, nil
}

func (s *store) RecordAttempt(ctx context.Context, day string) error {
	if s.cache == nil {
		return errors.New("cache client is not configured")
	}
	pipe := s.cache.TxPipeline()
	pipe.Incr(ctx, attemptsKey(day))
	pipe.Expire(ctx, attemptsKey(day), attemptsTTL)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *store) SetCompleted(ctx context.Context, day string) error {
	if s.cache == nil {
		return errors.New("cache client is not configured")
	}
	return s.cache.Set(ctx, completedKey, day, completedTTL).Err()
}

func (s *store) ListChannels(ctx context.Context) (qdrant.ChannelList, error) {
	return qdrant.ListChatLogChannels(ctx, s.qdrant, qdrant.RetentionChannelPage)
}

func (s *store) ProcessChannel(ctx context.Context, channelID string, now time.Time) qdrant.ChannelOutcome {
	return qdrant.ProcessRetentionChannel(ctx, s.qdrant, channelID, now, s.resolveTier)
}

func (s *store) resolveTier(ctx context.Context, channelID string, _ time.Time) (qdrant.RetentionTier, error) {
	if s.env.Polar == nil {
		return "", errors.New("Polar integration is not configured")
	}
	tier, err := s.env.Polar.RetentionTier(ctx, channelID)
	if err != nil {
		return "", err
	}
	// The value is validated by ProcessRetentionChannel; an unknown tier is
	// skipped rather than treated as free.
	return qdrant.RetentionTier(tier), nil
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any) {
	if s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, level, prefix, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}
