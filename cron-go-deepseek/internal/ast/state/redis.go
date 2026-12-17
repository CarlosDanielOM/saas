package state

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

const (
	cacheCaller = "AST parser"
	quotaCaller = "AST variable quota"
)

// cacheRepository is the Redis/Valkey boundary used by the store. The
// production implementation is redisRepository; tests inject an in-memory fake.
type cacheRepository interface {
	Get(ctx context.Context, caller, key string) (string, bool, error)
	Set(ctx context.Context, caller, key, value string, ttl time.Duration) error
	Del(ctx context.Context, caller, key string) error
	Exists(ctx context.Context, caller, key string) (bool, error)
	SetNX(ctx context.Context, caller, key, value string, ttl time.Duration) (bool, error)
	Eval(ctx context.Context, caller, script string, keys []string, args ...string) error
}

type redisRepository struct {
	env *platform.Env
}

var _ cacheRepository = (*redisRepository)(nil)

func newRedisRepository(env *platform.Env) *redisRepository {
	return &redisRepository{env: env}
}

func (r *redisRepository) client(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if r == nil || r.env == nil || r.env.Cache == nil {
		return nil, errors.New("ast state: cache adapter is not configured")
	}
	client, err := r.env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("ast state: cache client is unavailable")
	}
	return client, nil
}

func (r *redisRepository) Get(ctx context.Context, caller, key string) (string, bool, error) {
	client, err := r.client(ctx, caller)
	if err != nil {
		return "", false, err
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

func (r *redisRepository) Set(ctx context.Context, caller, key, value string, ttl time.Duration) error {
	client, err := r.client(ctx, caller)
	if err != nil {
		return err
	}
	return client.Set(ctx, key, value, ttl).Err()
}

func (r *redisRepository) Del(ctx context.Context, caller, key string) error {
	client, err := r.client(ctx, caller)
	if err != nil {
		return err
	}
	return client.Del(ctx, key).Err()
}

func (r *redisRepository) Exists(ctx context.Context, caller, key string) (bool, error) {
	client, err := r.client(ctx, caller)
	if err != nil {
		return false, err
	}
	count, err := client.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *redisRepository) SetNX(ctx context.Context, caller, key, value string, ttl time.Duration) (bool, error) {
	client, err := r.client(ctx, caller)
	if err != nil {
		return false, err
	}
	ok, err := client.SetNX(ctx, key, value, ttl).Result()
	if err != nil {
		return false, err
	}
	return ok, nil
}

func (r *redisRepository) Eval(ctx context.Context, caller, script string, keys []string, args ...string) error {
	client, err := r.client(ctx, caller)
	if err != nil {
		return err
	}
	redisArgs := make([]any, len(args))
	for i, arg := range args {
		redisArgs[i] = arg
	}
	return client.Eval(ctx, script, keys, redisArgs...).Err()
}
