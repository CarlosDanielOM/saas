package chatlogretention

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
)

const (
	CompletedKey  = "worker:chat-log-retention:last-completed"
	MaxRunsPerDay = 3

	attemptsTTL  = 2 * 24 * time.Hour
	completedTTL = 8 * 24 * time.Hour
)

// AttemptsKey returns the per-day restart-attempt counter key in Valkey/Redis.
func AttemptsKey(day string) string {
	return "worker:chat-log-retention:attempts:" + day
}

// RunState persists daily completion and restart-attempt bounds in Redis/Valkey.
type RunState interface {
	ShouldCatchUp(ctx context.Context, today string) (bool, error)
	RecordAttempt(ctx context.Context, day string) error
	MarkCompleted(ctx context.Context, day string) error
}

type redisRunState struct {
	client *redis.Client
}

func newRedisRunState(client *redis.Client) RunState {
	return &redisRunState{client: client}
}

func (s *redisRunState) ShouldCatchUp(ctx context.Context, today string) (bool, error) {
	completed, err := s.client.Get(ctx, CompletedKey).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return false, err
	}
	if err == nil && completed == today {
		return false, nil
	}

	rawAttempts, err := s.client.Get(ctx, AttemptsKey(today)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return false, err
	}
	attempts := 0
	if err == nil && rawAttempts != "" {
		parsed := doc.StringToNumber(rawAttempts)
		if doc.IsFinite(parsed) {
			attempts = int(parsed)
		}
	}
	return attempts < MaxRunsPerDay, nil
}

func (s *redisRunState) RecordAttempt(ctx context.Context, day string) error {
	key := AttemptsKey(day)
	pipe := s.client.TxPipeline()
	pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, attemptsTTL)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *redisRunState) MarkCompleted(ctx context.Context, day string) error {
	return s.client.Set(ctx, CompletedKey, day, completedTTL).Err()
}
