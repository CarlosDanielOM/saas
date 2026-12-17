package roles

import (
	"context"
	"time"
)

// Cache is the narrow Valkey/Redis boundary the role operations need. The job
// store adapts the shared redis client to it so unit tests can use an in-memory
// fake without a server.
type Cache interface {
	// Get returns the string value and whether the key exists.
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	Del(ctx context.Context, key string) error
	RPush(ctx context.Context, key, value string) error
	Expire(ctx context.Context, key string, ttl time.Duration) error
	LRange(ctx context.Context, key string) ([]string, error)
	SRem(ctx context.Context, key string, members ...string) error
	SMembers(ctx context.Context, key string) ([]string, error)
	HGetAll(ctx context.Context, key string) (map[string]string, error)
	HDel(ctx context.Context, key string, fields ...string) error
}
