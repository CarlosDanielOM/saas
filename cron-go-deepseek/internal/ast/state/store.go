// Package state implements the shared AST variable, cache and viewer-ID store.
package state

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"dimacron/internal/platform"
)

// Plan is the streamer's billing plan, matching the baseline values.
type Plan string

const (
	PlanFree    Plan = "free"
	PlanPremium Plan = "premium"
	PlanPro     Plan = "pro"
)

// VariableKey identifies one persistent AST variable. Platform is kept for the
// cache key; Mongo stores channel, user and variable fields without a platform.
type VariableKey struct {
	Platform  string
	ChannelID string
	UserID    string
	Name      string
}

// Store is the shared AST variable, cache and viewer-ID state contract.
type Store interface {
	CacheGet(ctx context.Context, key string) (string, bool, error)
	CacheSet(ctx context.Context, key, value string, ttl time.Duration) error
	CacheDel(ctx context.Context, key string) error
	CacheExists(ctx context.Context, key string) (bool, error)
	LoadVariable(ctx context.Context, k VariableKey) (string, bool, error)
	SaveVariable(ctx context.Context, k VariableKey, value string, plan Plan) (bool, error)
	DeleteVariable(ctx context.Context, k VariableKey, plan Plan) (bool, error)
	ResolveViewerID(ctx context.Context, login string) (string, bool, error)
}

// CacheKey builds the baseline cache-variable key. A non-empty user ID adds
// the viewer-specific suffix.
func CacheKey(platform, channelID, name, userID string) string {
	key := platform + ":" + channelID + ":variable:" + name
	if userID != "" {
		key += ":id:" + userID
	}
	return key
}

type store struct {
	env     *platform.Env
	clock   platform.Clock
	repo    variableRepository
	cache   cacheRepository
	viewers viewerResolver

	quotaMu sync.Mutex
	pending map[quotaBatchKey]*quotaBatch
}

var _ Store = (*store)(nil)

// New returns a Store backed by the shared platform clients and Twitch Helix.
// Construction performs no I/O.
func New(env *platform.Env) Store {
	return newStore(
		env,
		newMongoRepository(env),
		newRedisRepository(env),
		newHelixViewerResolver(env),
		clockFromEnv(env),
	)
}

func newStore(env *platform.Env, repo variableRepository, cache cacheRepository, viewers viewerResolver, clock platform.Clock) *store {
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &store{
		env:     env,
		clock:   clock,
		repo:    repo,
		cache:   cache,
		viewers: viewers,
		pending: make(map[quotaBatchKey]*quotaBatch),
	}
}

func clockFromEnv(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (s *store) now() time.Time {
	if s != nil && s.clock != nil {
		return s.clock.Now()
	}
	return time.Now()
}

func (s *store) CacheGet(ctx context.Context, key string) (string, bool, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if s == nil || s.cache == nil {
		return "", false, errors.New("ast state: cache repository is not configured")
	}
	return s.cache.Get(ctx, cacheCaller, key)
}

func (s *store) CacheSet(ctx context.Context, key, value string, ttl time.Duration) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.cache == nil {
		return errors.New("ast state: cache repository is not configured")
	}
	return s.cache.Set(ctx, cacheCaller, key, value, ttl)
}

func (s *store) CacheDel(ctx context.Context, key string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.cache == nil {
		return errors.New("ast state: cache repository is not configured")
	}
	return s.cache.Del(ctx, cacheCaller, key)
}

func (s *store) CacheExists(ctx context.Context, key string) (bool, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s == nil || s.cache == nil {
		return false, errors.New("ast state: cache repository is not configured")
	}
	return s.cache.Exists(ctx, cacheCaller, key)
}

func (s *store) LoadVariable(ctx context.Context, k VariableKey) (string, bool, error) {
	ctx = normalizeContext(ctx)
	if !validVariableKey(k) {
		return "", false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if s == nil || s.repo == nil {
		return "", false, errors.New("ast state: variable repository is not configured")
	}
	value, found, err := s.repo.ReadGlobal(ctx, k.ChannelID, k.UserID, k.Name)
	if err != nil {
		return "", false, err
	}
	if found {
		return value, true, nil
	}
	return s.repo.ReadLegacy(ctx, k.ChannelID, k.UserID, k.Name)
}

func (s *store) SaveVariable(ctx context.Context, k VariableKey, value string, plan Plan) (bool, error) {
	ctx = normalizeContext(ctx)
	if !validVariableKey(k) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s == nil || s.repo == nil {
		return false, errors.New("ast state: variable repository is not configured")
	}
	return s.saveVariable(ctx, k, value, plan)
}

func (s *store) DeleteVariable(ctx context.Context, k VariableKey, plan Plan) (bool, error) {
	return s.SaveVariable(ctx, k, "", plan)
}

func (s *store) saveVariable(ctx context.Context, k VariableKey, value string, plan Plan) (bool, error) {
	paid := isPaidPlan(plan)
	if value == "" {
		return s.deleteVariableValue(ctx, k, paid)
	}
	write := func(writeCtx context.Context) (bool, error) {
		return s.writeVariableValue(writeCtx, k, value, paid)
	}
	if paid {
		return write(ctx)
	}
	return s.saveFreeVariable(ctx, k.ChannelID, k.UserID != "", k.Name, write)
}

func (s *store) deleteVariableValue(ctx context.Context, k VariableKey, paid bool) (bool, error) {
	legacy, err := s.repo.LegacyFieldExists(ctx, k.ChannelID, k.UserID, k.Name)
	if err != nil {
		return false, err
	}
	if legacy {
		return s.writeVariableValue(ctx, k, "", paid)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := s.repo.UnsetField(ctx, k.ChannelID, k.UserID, k.Name, s.now()); err != nil {
		return false, err
	}
	return true, nil
}

func (s *store) writeVariableValue(ctx context.Context, k VariableKey, value string, paid bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	_, err := s.repo.WriteField(
		ctx, k.ChannelID, k.UserID, k.Name, value, true, !paid, s.now(),
	)
	if err == nil {
		return true, nil
	}
	if !isDuplicateKeyError(err) {
		return false, err
	}
	// A concurrent first write may have inserted this ID. Retry the exact
	// identity without upsert and never fall back to a login-keyed document.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	matched, retryErr := s.repo.WriteField(
		ctx, k.ChannelID, k.UserID, k.Name, value, false, !paid, s.now(),
	)
	if retryErr != nil {
		return false, retryErr
	}
	if !matched {
		return false, err
	}
	return true, nil
}

func isPaidPlan(plan Plan) bool {
	return plan == PlanPremium || plan == PlanPro
}

func validVariableKey(k VariableKey) bool {
	return k.ChannelID != "" && validVariableName(k.Name)
}

func validVariableName(name string) bool {
	if name == "" {
		return false
	}
	if strings.ContainsAny(name, ".\x00") {
		return false
	}
	if strings.HasPrefix(name, "$") {
		return false
	}
	switch name {
	case "__proto__", "constructor", "prototype":
		return false
	}
	return true
}
