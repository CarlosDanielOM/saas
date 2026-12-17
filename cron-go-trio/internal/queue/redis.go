package queue

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis is the command set the queues use. NewRedis adapts a go-redis
// client; tests inject an in-memory implementation. Absent replies are
// reported with ok=false or a nil result, never as an error.
type Redis interface {
	// Eval runs script and returns its reply: int64, string, []any or nil.
	Eval(ctx context.Context, script *Script, keys []string, args ...string) (any, error)
	LPush(ctx context.Context, key, value string) error
	RPush(ctx context.Context, key, value string) error
	LRem(ctx context.Context, key string, count int64, value string) (int64, error)
	RPopLPush(ctx context.Context, source, destination string) (string, bool, error)
	BLMove(ctx context.Context, source, destination string, from, to Side, timeout time.Duration) (string, bool, error)
	BLPop(ctx context.Context, key string, timeout time.Duration) (string, bool, error)
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	Exists(ctx context.Context, key string) (bool, error)
	Del(ctx context.Context, key string) error
}

// Side names a list end for BLMOVE.
type Side string

const (
	Left  Side = "LEFT"
	Right Side = "RIGHT"
)

// NewRedis adapts a go-redis client. Scripts run with EVALSHA and fall
// back to EVAL on NOSCRIPT.
func NewRedis(client redis.UniversalClient) Redis {
	return &goRedis{client: client}
}

type goRedis struct {
	client  redis.UniversalClient
	scripts sync.Map // *Script -> *redis.Script
}

func (r *goRedis) script(script *Script) *redis.Script {
	if found, ok := r.scripts.Load(script); ok {
		return found.(*redis.Script)
	}
	compiled, _ := r.scripts.LoadOrStore(script, redis.NewScript(script.Source))
	return compiled.(*redis.Script)
}

func (r *goRedis) Eval(ctx context.Context, script *Script, keys []string, args ...string) (any, error) {
	values := make([]any, len(args))
	for i, arg := range args {
		values[i] = arg
	}
	result, err := r.script(script).Run(ctx, r.client, keys, values...).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return result, err
}

func (r *goRedis) LPush(ctx context.Context, key, value string) error {
	return r.client.LPush(ctx, key, value).Err()
}

func (r *goRedis) RPush(ctx context.Context, key, value string) error {
	return r.client.RPush(ctx, key, value).Err()
}

func (r *goRedis) LRem(ctx context.Context, key string, count int64, value string) (int64, error) {
	return r.client.LRem(ctx, key, count, value).Result()
}

func (r *goRedis) RPopLPush(ctx context.Context, source, destination string) (string, bool, error) {
	return optional(r.client.RPopLPush(ctx, source, destination).Result())
}

func (r *goRedis) BLMove(ctx context.Context, source, destination string, from, to Side, timeout time.Duration) (string, bool, error) {
	return optional(r.client.BLMove(ctx, source, destination, string(from), string(to), timeout).Result())
}

func (r *goRedis) BLPop(ctx context.Context, key string, timeout time.Duration) (string, bool, error) {
	values, err := r.client.BLPop(ctx, timeout, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if len(values) != 2 {
		return "", false, errors.New("queue: malformed BLPOP reply")
	}
	return values[1], true, nil
}

func (r *goRedis) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	return r.client.SetNX(ctx, key, value, ttl).Result()
}

func (r *goRedis) Exists(ctx context.Context, key string) (bool, error) {
	count, err := r.client.Exists(ctx, key).Result()
	return count > 0, err
}

func (r *goRedis) Del(ctx context.Context, key string) error {
	return r.client.Del(ctx, key).Err()
}

func optional(value string, err error) (string, bool, error) {
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// replyInt reads an integer script reply (Number(result) in TypeScript).
func replyInt(reply any) int64 {
	switch typed := reply.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	}
	return 0
}
