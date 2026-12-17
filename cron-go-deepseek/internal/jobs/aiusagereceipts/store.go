package aiusagereceipts

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

const reclaimReceiptsLua = `
local moved = 0
while true do
    local item = redis.call('RPOP', KEYS[1])
    if not item then return moved end
    redis.call('LPUSH', KEYS[2], item)
    moved = moved + 1
end
`

const extendReceiptsLockScript = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], ARGV[2]) end
return 0
`

const releaseReceiptsLockLua = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0
`

type store struct {
	env    *platform.Env
	cache  usage.Cache
	ledger *usage.MongoStore
	cfg    Config
}

func newStore(ctx context.Context, env *platform.Env, cfg Config) (*store, error) {
	db, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	client, err := env.Cache.Client(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	cache := usage.NewRedisCache(client)
	ledger := usage.NewMongoStore(db)
	if err := ledger.EnsureIndexes(ctx); err != nil {
		return nil, err
	}
	return &store{env: env, cache: cache, ledger: ledger, cfg: cfg}, nil
}

func (s *store) now() time.Time {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now().UTC()
}

func receiptQueue() usage.UsageQueue {
	return usage.UsageQueues[0]
}

func (s *store) Claim(ctx context.Context, now time.Time) (string, error) {
	return usage.ClaimUsageJob(ctx, s.cache, receiptQueue(), now)
}

func (s *store) Complete(ctx context.Context, raw string) error {
	return usage.CompleteUsageJob(ctx, s.cache, receiptQueue(), raw)
}

func (s *store) Fail(ctx context.Context, raw string, invalid bool) error {
	_, err := usage.FailUsageJob(ctx, s.cache, receiptQueue(), raw, invalid)
	return err
}

func (s *store) Reclaim(ctx context.Context) error {
	_, err := s.cache.Eval(ctx, reclaimReceiptsLua, []string{
		usage.AIUsageReceiptProcessingKey, usage.AIUsageReceiptQueueKey,
	})
	return err
}

func (s *store) IncrGeneration(ctx context.Context, channelID string) error {
	_, err := s.cache.Incr(ctx, "twitch:"+channelID+":ai:usage-receipts:generation")
	return err
}

func (s *store) TryLock(ctx context.Context, owner string, ttl time.Duration) (bool, error) {
	return s.cache.SetNX(ctx, s.cfg.LockKey, owner, ttl)
}

func valueIsOne(value any) bool {
	switch v := value.(type) {
	case int64:
		return v == 1
	case int:
		return v == 1
	case float64:
		return v == 1
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return err == nil && parsed == 1
	case []byte:
		parsed, err := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
		return err == nil && parsed == 1
	default:
		return false
	}
}

func (s *store) ExtendLock(ctx context.Context, owner string, ttl time.Duration) (bool, error) {
	seconds := int64(ttl / time.Second)
	if seconds <= 0 {
		seconds = s.cfg.LockTTLSeconds
	}
	value, err := s.cache.Eval(ctx, extendReceiptsLockScript, []string{s.cfg.LockKey}, owner, strconv.FormatInt(seconds, 10))
	if err != nil {
		return false, err
	}
	return valueIsOne(value), nil
}

func (s *store) ReleaseLock(ctx context.Context, owner string) (bool, error) {
	value, err := s.cache.Eval(ctx, releaseReceiptsLockLua, []string{s.cfg.LockKey}, owner)
	if err != nil {
		return false, err
	}
	return valueIsOne(value), nil
}

func (s *store) PlanTier(ctx context.Context, channelID string) (usage.Tier, error) {
	return s.ledger.UserPlanTier(ctx, channelID)
}

func (s *store) PersistReceipt(ctx context.Context, receipt usage.QueuedAiUsageReceipt, tier usage.Tier, now time.Time) (string, error) {
	return usage.PersistAiUsageReceipt(ctx, s.ledger, s.cache, receipt, string(tier), func() time.Time { return now })
}

func (s *store) RefreshDashboards(ctx context.Context, stopping func() bool, bound func(context.Context, func(context.Context) error) error) (int, error) {
	return usage.RefreshAiUsageDashboards(ctx, s.ledger, s.ledger, s.cache, usage.DashboardRefreshOptions{
		Limit: 20, Stopping: stopping, Bound: bound, Now: s.now,
	})
}

func parseQueueThreshold(vars platform.Vars, key string, fallback float64) float64 {
	raw := ""
	if vars != nil {
		raw = vars.Get(key)
	}
	if raw == "" {
		raw = strconv.FormatFloat(fallback, 'f', -1, 64)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	parsed, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return math.NaN()
	}
	return parsed
}

func (s *store) MonitorQueues(ctx context.Context) error {
	var vars platform.Vars
	if s.env != nil {
		vars = s.env.Vars
	}
	maxAge := parseQueueThreshold(vars, "AI_USAGE_QUEUE_MAX_AGE_SECONDS", 900)
	processingMaxAge := parseQueueThreshold(vars, "AI_USAGE_PROCESSING_MAX_AGE_SECONDS", 900)
	failureThreshold := parseQueueThreshold(vars, "AI_USAGE_QUEUE_FAILURE_THRESHOLD", 3)
	_, err := usage.MonitorAiUsageQueues(ctx, s.cache, usage.MonitorConfig{
		Now: s.now(), MaxAgeSeconds: &maxAge,
		ProcessingMaxAgeSeconds: &processingMaxAge, FailureThreshold: &failureThreshold,
		Warn: func(warnCtx context.Context, status usage.QueueStatus) error {
			if s.env == nil || s.env.Log == nil {
				return nil
			}
			return s.env.Log.Log(warnCtx, platform.LogLevelWarn, "ai_usage_receipts",
				"AI usage queue requires attention", status.Fields(),
				platform.LogOptions{Destination: platform.LogDestinationBoth})
		},
	})
	return err
}

func (s *store) Info(ctx context.Context, message string, fields map[string]any) error {
	if s.env == nil || s.env.Log == nil {
		return nil
	}
	return s.env.Log.Log(ctx, platform.LogLevelInfo, "ai_usage_receipts", message, fields,
		platform.LogOptions{Destination: platform.LogDestinationConsole})
}

func (s *store) Error(ctx context.Context, message string, fields map[string]any) error {
	if s.env == nil || s.env.Log == nil {
		return nil
	}
	return s.env.Log.Log(ctx, platform.LogLevelError, "ai_usage_receipts", message, fields,
		platform.LogOptions{Destination: platform.LogDestinationBoth})
}
