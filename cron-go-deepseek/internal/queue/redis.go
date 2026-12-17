package queue

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/redis/go-redis/v9"
)

type queueRedis interface {
	Eval(ctx context.Context, script string, keys []string, args []string) (int64, error)
	LPush(ctx context.Context, key string, value string) error
	Del(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (int64, error)
}

type redisAdapter struct {
	client redis.UniversalClient
}

func (r *redisAdapter) Eval(ctx context.Context, script string, keys []string, args []string) (int64, error) {
	if r == nil || r.client == nil {
		return 0, errors.New("queue: Redis client is required")
	}
	redisArgs := make([]any, len(args))
	for i, arg := range args {
		redisArgs[i] = arg
	}
	result, err := r.client.Eval(ctx, script, keys, redisArgs...).Result()
	if err != nil {
		return 0, err
	}
	return redisInt(result)
}

func (r *redisAdapter) LPush(ctx context.Context, key string, value string) error {
	if r == nil || r.client == nil {
		return errors.New("queue: Redis client is required")
	}
	return r.client.LPush(ctx, key, value).Err()
}

func (r *redisAdapter) Del(ctx context.Context, key string) error {
	if r == nil || r.client == nil {
		return errors.New("queue: Redis client is required")
	}
	return r.client.Del(ctx, key).Err()
}

func (r *redisAdapter) Exists(ctx context.Context, key string) (int64, error) {
	if r == nil || r.client == nil {
		return 0, errors.New("queue: Redis client is required")
	}
	return r.client.Exists(ctx, key).Result()
}

func redisInt(value any) (int64, error) {
	switch typed := value.(type) {
	case int64:
		return typed, nil
	case int:
		return int64(typed), nil
	case int32:
		return int64(typed), nil
	case uint64:
		return int64(typed), nil
	case string:
		return strconv.ParseInt(typed, 10, 64)
	case []byte:
		return strconv.ParseInt(string(typed), 10, 64)
	case nil:
		return 0, errors.New("queue: unexpected nil Redis integer result")
	default:
		return 0, fmt.Errorf("queue: unexpected Redis integer result type %T", value)
	}
}
