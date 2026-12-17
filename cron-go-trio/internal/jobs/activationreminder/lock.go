package activationreminder

import (
	"context"
	"math"
	"time"

	"github.com/redis/go-redis/v9"
)

// Locker coordinates exclusive execution of an activation-reminder sweep.
type Locker interface {
	Acquire(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	Refresh(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, key, owner string) error
}

var (
	refreshLockScript = redis.NewScript(`
if redis.call("get", KEYS[1]) == ARGV[1] then
	return redis.call("expire", KEYS[1], ARGV[2])
end
return 0
`)
	releaseLockScript = redis.NewScript(`
if redis.call("get", KEYS[1]) == ARGV[1] then
	return redis.call("del", KEYS[1])
end
return 0
`)
)

type redisLocker struct {
	client *redis.Client
}

func newRedisLocker(client *redis.Client) Locker {
	return &redisLocker{client: client}
}

func (l *redisLocker) Acquire(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	return l.client.SetNX(ctx, key, owner, ttl).Result()
}

func (l *redisLocker) Refresh(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	ttlSeconds := max(1, int64(math.Ceil(ttl.Seconds())))
	n, err := refreshLockScript.Run(ctx, l.client, []string{key}, owner, ttlSeconds).Int64()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (l *redisLocker) Release(ctx context.Context, key, owner string) error {
	_, err := releaseLockScript.Run(ctx, l.client, []string{key}, owner).Result()
	return err
}
