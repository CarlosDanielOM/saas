package streamanalytics

import (
	"context"
	"errors"
	"time"

	redis "github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/streams"
)

type store struct {
	env     *platform.Env
	cache   redis.UniversalClient
	service *streams.Service
	growth  streams.GrowthRecorder
	cfg     Config
}

func openStore(ctx context.Context, env *platform.Env, cfg Config) (*store, error) {
	if env == nil {
		return nil, errors.New("stream-analytics: nil environment")
	}
	if env.Cache == nil {
		return nil, errors.New("stream-analytics: cache client is not configured")
	}
	if env.Mongo == nil {
		return nil, errors.New("stream-analytics: mongo client is not configured")
	}
	cache, err := env.Cache.Client(ctx, cacheCaller)
	if err != nil {
		return nil, err
	}
	if cache == nil {
		return nil, errors.New("stream-analytics: cache client is nil")
	}
	db, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("stream-analytics: mongo database is nil")
	}
	return newStore(env, cache, db, cfg), nil
}

func newStore(env *platform.Env, cache redis.UniversalClient, db *mongo.Database, cfg Config) *store {
	backend := streams.NewBackend(env, db, cache)
	growthRec := streams.NewGrowthRecorder(env)
	clock := streams.Clock(realClock{})
	if env != nil && env.Clock != nil {
		clock = env.Clock
	}
	var helix platform.Twitch
	if env != nil && env.Twitch != nil {
		helix = env.Twitch
	} else {
		helix = twitch.New(env)
	}
	service := streams.NewService(streams.Deps{
		Store:                   backend,
		Queues:                  backend,
		Growth:                  growthRec,
		Twitch:                  helix,
		Log:                     env.Log,
		Clock:                   clock,
		CachedLiveBoardMaxAgeMs: streams.CachedLiveBoardMaxAgeMs(env.Vars),
		Operations:              backend,
		Reconciliations:         backend,
	})
	return &store{
		env:     env,
		cache:   cache,
		service: service,
		growth:  growthRec,
		cfg:     cfg,
	}
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *store) Now() time.Time {
	if s != nil && s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

func (s *store) Sleep(ctx context.Context, d time.Duration) error {
	if s != nil && s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Sleep(ctx, d)
	}
	return realClock{}.Sleep(ctx, d)
}

func (s *store) AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	return redisadapter.AcquireLease(ctx, s.cache, s.cfg.LockKey, token, ttl)
}

func (s *store) RefreshLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	return redisadapter.RenewLease(ctx, s.cache, s.cfg.LockKey, token, ttl)
}

func (s *store) ReleaseLock(ctx context.Context, token string) error {
	return redisadapter.ReleaseLease(ctx, s.cache, s.cfg.LockKey, token)
}

func (s *store) LoadTwitchAccounts(ctx context.Context) error {
	return s.service.LoadTwitchAccountsIntoCache(ctx)
}

func (s *store) ReconcileStartup(ctx context.Context) int {
	return s.service.ReconcileLiveSessionsOnStartup(ctx)
}

func (s *store) Tick(ctx context.Context, reason string) int {
	return s.service.RunSnapshotTick(ctx, reason)
}

func (s *store) CloseGrowth(ctx context.Context) error {
	if s.growth == nil {
		return nil
	}
	return s.growth.Close(ctx)
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, level, "stream_analytics", message, fields, opt)
}
