package usage

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// Cache is the narrow Redis/Valkey surface used by AI usage ledger, queue and
// dashboard helpers. RedisCache adapts platform's go-redis client.
type Cache interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
	Get(ctx context.Context, key string) (string, bool, error)
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	SetEX(ctx context.Context, key, value string, ttl time.Duration) error
	Del(ctx context.Context, keys ...string) error
	Incr(ctx context.Context, key string) (int64, error)
	HGetAll(ctx context.Context, key string) (map[string]string, error)
	HSet(ctx context.Context, key string, values map[string]any) error
	LLen(ctx context.Context, key string) (int64, error)
	LIndex(ctx context.Context, key string, index int64) (string, bool, error)
	RPush(ctx context.Context, key string, values ...any) error
}

// RedisCache adapts a go-redis UniversalClient to Cache.
type RedisCache struct {
	Client redis.UniversalClient
}

// NewRedisCache wraps client; nil client returns nil.
func NewRedisCache(client redis.UniversalClient) Cache {
	if client == nil {
		return nil
	}
	return &RedisCache{Client: client}
}

func (c *RedisCache) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	result, err := c.Client.Eval(ctx, script, keys, args...).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return result, err
}

func (c *RedisCache) Get(ctx context.Context, key string) (string, bool, error) {
	value, err := c.Client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (c *RedisCache) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	return c.Client.SetNX(ctx, key, value, ttl).Result()
}

func (c *RedisCache) SetEX(ctx context.Context, key, value string, ttl time.Duration) error {
	return c.Client.Set(ctx, key, value, ttl).Err()
}

func (c *RedisCache) Del(ctx context.Context, keys ...string) error {
	return c.Client.Del(ctx, keys...).Err()
}

func (c *RedisCache) Incr(ctx context.Context, key string) (int64, error) {
	return c.Client.Incr(ctx, key).Result()
}

func (c *RedisCache) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	values, err := c.Client.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]string{}
	}
	return values, nil
}

func (c *RedisCache) HSet(ctx context.Context, key string, values map[string]any) error {
	return c.Client.HSet(ctx, key, values).Err()
}

func (c *RedisCache) LLen(ctx context.Context, key string) (int64, error) {
	return c.Client.LLen(ctx, key).Result()
}

func (c *RedisCache) LIndex(ctx context.Context, key string, index int64) (string, bool, error) {
	value, err := c.Client.LIndex(ctx, key, index).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (c *RedisCache) RPush(ctx context.Context, key string, values ...any) error {
	return c.Client.RPush(ctx, key, values...).Err()
}
