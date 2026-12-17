package state

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"

	"github.com/redis/go-redis/v9"
)

type slot struct {
	channel string
	viewer  bool
	name    string
}

type batch struct {
	ready   chan struct{}
	writers int
	allowed bool
	err     error
	release func()
}

type Quota struct {
	env     *core.Env
	mu      sync.Mutex
	pending map[slot]*batch
	acquire func(context.Context, string) (lease, error)
}

type lease interface {
	owned(context.Context) (bool, error)
	release(context.Context) error
}

func New(env *core.Env) *Quota {
	q := &Quota{env: env, pending: make(map[slot]*batch)}
	q.acquire = q.lock
	return q
}

// Join only an outstanding decision. The last writer releases the lock,
// even if a different writer was the one that acquired it.
func (q *Quota) save(ctx context.Context, key slot, active, write func() (bool, error)) (bool, error) {
	q.mu.Lock()
	b, found := q.pending[key]
	if !found {
		b = &batch{ready: make(chan struct{})}
		q.pending[key] = b
	}
	b.writers++
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		b.writers--
		last := b.writers == 0
		q.mu.Unlock()
		if last && b.release != nil {
			b.release()
		}
	}()
	if !found {
		b.allowed, b.release, b.err = q.check(ctx, key, active)
		q.mu.Lock()
		delete(q.pending, key)
		close(b.ready)
		q.mu.Unlock()
	} else {
		select {
		case <-b.ready:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if b.err != nil || !b.allowed {
		return false, b.err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return write()
}

func (q *Quota) check(ctx context.Context, key slot, active func() (bool, error)) (bool, func(), error) {
	scope := "channel"
	if key.viewer {
		scope = "viewer"
	}
	held, err := q.acquire(ctx, "ast:quota:"+key.channel+":"+scope)
	if err != nil {
		return false, nil, err
	}
	release := func() {
		op, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := held.release(op); err != nil {
			q.env.Log.Warn("Error releasing AST quota lease", nil)
		}
	}
	allowed, err := active()
	if err == nil && allowed {
		var owned bool
		owned, err = held.owned(ctx)
		if err == nil && !owned {
			err = errors.New("AST variable quota lease lost")
		}
	}
	return allowed, release, err
}

type redisLease struct {
	client     *redis.Client
	key, token string
}

func (l redisLease) owned(ctx context.Context) (bool, error) {
	token, err := l.client.Get(ctx, l.key).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return token == l.token, err
}

func (l redisLease) release(ctx context.Context) error {
	return l.client.Eval(ctx, "if redis.call('GET',KEYS[1]) == ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0", []string{l.key}, l.token).Err()
}

func (q *Quota) lock(ctx context.Context, key string) (lease, error) {
	cache, err := q.env.Redis.Client(ctx, "AST variable quota")
	if err != nil {
		return nil, err
	}
	l := redisLease{cache, key, doc.NewUUID()}
	err = waitLock(ctx, q.env.Clock, func() (bool, error) { return cache.SetNX(ctx, key, l.token, 10*time.Second).Result() })
	return l, err
}

func waitLock(ctx context.Context, clock core.Clock, try func() (bool, error)) error {
	deadline := clock.Now().Add(2 * time.Second)
	for {
		if ok, err := try(); err != nil || ok {
			return err
		}
		if !clock.Now().Before(deadline) {
			return ast.ErrQuotaBusy
		}
		if err := clock.Sleep(ctx, 10*time.Millisecond+rand.N(20*time.Millisecond)); err != nil {
			return err
		}
	}
}
