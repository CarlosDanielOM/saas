package redis

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	renewLeaseScript   = `if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('PEXPIRE', KEYS[1], ARGV[2]) end return 0`
	releaseLeaseScript = `if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end return 0`
)

// AcquireLease claims key for token with SET NX PX. A false result means the
// lease is already held; a non-positive TTL is rejected before any command.
func AcquireLease(ctx context.Context, c redis.UniversalClient, key, token string, ttl time.Duration) (bool, error) {
	ms, err := leaseTTLMillis(ttl)
	if err != nil {
		return false, err
	}
	if c == nil {
		return false, errors.New("redis: nil client")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := c.Do(ctx, "SET", key, token, "NX", "PX", ms).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch value := result.(type) {
	case string:
		return strings.EqualFold(value, "OK"), nil
	case []byte:
		return strings.EqualFold(string(value), "OK"), nil
	case bool:
		return value, nil
	default:
		return false, fmt.Errorf("redis: unexpected SET reply type %T", result)
	}
}

// RenewLease extends the lease only while its value still equals token.
func RenewLease(ctx context.Context, c redis.UniversalClient, key, token string, ttl time.Duration) (bool, error) {
	ms, err := leaseTTLMillis(ttl)
	if err != nil {
		return false, err
	}
	if c == nil {
		return false, errors.New("redis: nil client")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := c.Eval(ctx, renewLeaseScript, []string{key}, token, ms).Int()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return result == 1, nil
}

// ReleaseLease deletes the lease only while its value still equals token.
func ReleaseLease(ctx context.Context, c redis.UniversalClient, key, token string) error {
	if c == nil {
		return errors.New("redis: nil client")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return c.Eval(ctx, releaseLeaseScript, []string{key}, token).Err()
}

func leaseTTLMillis(ttl time.Duration) (int64, error) {
	if ttl <= 0 {
		return 0, errors.New("redis: lease ttl must be positive")
	}
	ms := ttl.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return ms, nil
}
