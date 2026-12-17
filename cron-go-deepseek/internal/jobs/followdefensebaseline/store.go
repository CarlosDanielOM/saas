package followdefensebaseline

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/defense"
	"dimacron/internal/platform"
)

const baselineWorkerCacheCaller = "defenseBaseline.worker"

type store struct {
	env   *platform.Env
	db    *mongo.Database
	cache platform.Cache
}

func newStore(env *platform.Env, db *mongo.Database) *store {
	st := &store{env: env, db: db}
	if env != nil {
		st.cache = env.Cache
	}
	return st
}

func (s *store) Now() time.Time {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

func (s *store) workerClient(ctx context.Context) (redis.UniversalClient, error) {
	if s.cache == nil {
		return nil, fmt.Errorf("defense baseline cache is not configured")
	}
	client, err := s.cache.Client(ctx, baselineWorkerCacheCaller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, fmt.Errorf("defense baseline cache client is unavailable")
	}
	return client, nil
}

func (s *store) ReadDue(ctx context.Context, now time.Time) (BaselineDue, bool, error) {
	client, err := s.workerClient(ctx)
	if err != nil {
		return BaselineDue{}, false, err
	}
	values, err := client.ZRangeWithScores(ctx, defense.BaselineDueKey, 0, 0).Result()
	if err != nil {
		return BaselineDue{}, false, err
	}
	if len(values) == 0 {
		return BaselineDue{}, false, nil
	}
	return BaselineDue{Member: fmt.Sprint(values[0].Member), Score: values[0].Score}, true, nil
}

func (s *store) ClaimDue(ctx context.Context, channelID string, now time.Time) error {
	client, err := s.workerClient(ctx)
	if err != nil {
		return err
	}
	return client.ZAdd(ctx, defense.BaselineDueKey, redis.Z{
		Score:  float64(now.UnixMilli() + 60_000),
		Member: channelID,
	}).Err()
}

func (s *store) Refresh(ctx context.Context, channelID string, now time.Time, phases map[string]float64) (defense.DefenseBaseline, error) {
	return defense.RefreshDefenseBaseline(ctx, s.db, s.cache, channelID, now, phases)
}

func (s *store) Reschedule(ctx context.Context, channelID string, now time.Time) error {
	client, err := s.workerClient(ctx)
	if err != nil {
		return err
	}
	return client.ZAdd(ctx, defense.BaselineDueKey, redis.Z{
		Score:  float64(now.UnixMilli() + 3_600_000),
		Member: channelID,
	}).Err()
}

func (s *store) Backlog(ctx context.Context, now time.Time) (defense.BacklogHealth, error) {
	return defense.DefenseBaselineBacklog(ctx, s.cache, now)
}
