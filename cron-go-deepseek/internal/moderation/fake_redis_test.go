package moderation

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

type evalCall struct {
	script string
	keys   []string
	args   []any
}

type fakeRedis struct {
	redis.UniversalClient

	mu        sync.Mutex
	values    map[string]string
	evalCalls []evalCall
	evalReply any
	evalErr   error
	getErr    error
	setErr    error
	existsErr error
	incrErr   error
	expireErr error
	setCalls  []string
	expires   map[string]time.Duration
}

func newFakeRedis() *fakeRedis {
	return &fakeRedis{
		values:  map[string]string{},
		expires: map[string]time.Duration{},
	}
}

func (r *fakeRedis) Get(_ context.Context, key string) *redis.StringCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return redis.NewStringResult("", r.getErr)
	}
	value, ok := r.values[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(value, nil)
}

func (r *fakeRedis) Exists(_ context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.existsErr != nil {
		return redis.NewIntResult(0, r.existsErr)
	}
	var count int64
	for _, key := range keys {
		if _, ok := r.values[key]; ok {
			count++
		}
	}
	return redis.NewIntResult(count, nil)
}

func (r *fakeRedis) Set(_ context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.setErr != nil {
		return redis.NewStatusResult("", r.setErr)
	}
	r.values[key] = fmt.Sprint(value)
	r.expires[key] = expiration
	r.setCalls = append(r.setCalls, key)
	return redis.NewStatusResult("OK", nil)
}

func (r *fakeRedis) Del(_ context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	var removed int64
	for _, key := range keys {
		if _, ok := r.values[key]; ok {
			delete(r.values, key)
			removed++
		}
	}
	return redis.NewIntResult(removed, nil)
}

func (r *fakeRedis) Eval(_ context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evalCalls = append(r.evalCalls, evalCall{
		script: script,
		keys:   append([]string{}, keys...),
		args:   append([]any{}, args...),
	})
	cmd := redis.NewCmd(context.Background())
	if r.evalErr != nil {
		cmd.SetErr(r.evalErr)
		return cmd
	}
	reply := r.evalReply
	if reply == nil {
		reply = int64(1)
	}
	cmd.SetVal(reply)
	return cmd
}

func (r *fakeRedis) Incr(_ context.Context, key string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.incrErr != nil {
		return redis.NewIntResult(0, r.incrErr)
	}
	var current int64
	if value, ok := r.values[key]; ok {
		_, _ = fmt.Sscan(value, &current)
	}
	current++
	r.values[key] = fmt.Sprint(current)
	return redis.NewIntResult(current, nil)
}

func (r *fakeRedis) Expire(_ context.Context, key string, expiration time.Duration) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.expireErr != nil {
		return redis.NewBoolResult(false, r.expireErr)
	}
	r.expires[key] = expiration
	return redis.NewBoolResult(true, nil)
}
