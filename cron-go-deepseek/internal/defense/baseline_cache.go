package defense

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

const (
	baselineCacheRequestTTL = 60 * time.Second
	baselineCacheCaller     = "defenseBaseline"
	baselineRefreshCaller   = "defenseBaseline.refresh"
	baselineWorkerCaller    = "defenseBaseline.worker"
	baselineHealthCaller    = "defenseBaseline.health"
)

// GetDefenseBaseline returns the cached? baseline for channelID using the
// environment's cache and clock. Stale/missing data requests a refresh
// atomically (SET NX EX 60 + ZADD LT) and returns null after two days so a
// lost cache can never lower a large channel to a fixed threshold.
func GetDefenseBaseline(ctx context.Context, env *platform.Env, channelID string) (*DefenseBaseline, error) {
	if env == nil || env.Cache == nil {
		return nil, errors.New("defense baseline cache is not configured")
	}
	now := time.Now()
	if env.Clock != nil {
		now = env.Clock.Now()
	}
	return GetDefenseBaselineFromCache(ctx, env.Cache, now, channelID)
}

// GetDefenseBaselineFromCache is the cache-only implementation of getDefenseBaseline.
func GetDefenseBaselineFromCache(ctx context.Context, cache platform.Cache, now time.Time, channelID string) (*DefenseBaseline, error) {
	if cache == nil {
		return nil, errors.New("defense baseline cache is not configured")
	}
	client, err := cache.Client(ctx, baselineCacheCaller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("defense baseline cache client is unavailable")
	}
	key := BaselineCacheKey(channelID)
	raw, err := client.Get(ctx, key).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	if errors.Is(err, redis.Nil) {
		raw = ""
	}
	value, calculatedAt, calculatedValid := decodeDefenseBaseline(raw)
	nowMs := float64(now.UnixMilli())
	expired := !calculatedValid || nowMs-calculatedAt > float64(BaselineDayMs)
	if expired {
		acquired, setErr := client.SetNX(ctx, key+":requested", "1", baselineCacheRequestTTL).Result()
		if setErr != nil {
			return nil, setErr
		}
		if acquired {
			if err := client.ZAddArgs(ctx, BaselineDueKey, redis.ZAddArgs{
				LT:      true,
				Members: []redis.Z{{Score: nowMs, Member: channelID}},
			}).Err(); err != nil {
				return nil, err
			}
		}
	}
	if value == nil || !calculatedValid || nowMs-calculatedAt > float64(2*BaselineDayMs) {
		return nil, nil
	}
	return value, nil
}

func decodeDefenseBaseline(raw string) (value *DefenseBaseline, calculatedAt float64, calculatedValid bool) {
	if raw == "" {
		return nil, 0, false
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, 0, false
	}
	document, ok := parsed.(map[string]any)
	if !ok {
		return nil, 0, false
	}
	number := func(key string) float64 {
		if v, ok := document[key].(float64); ok {
			return v
		}
		return 0
	}
	calc, hasCalc := document["calculatedAt"].(float64)
	if hasCalc && (math.IsNaN(calc) || math.IsInf(calc, 0)) {
		hasCalc = false
	}
	var threshold *float64
	if rawThreshold, exists := document["attackThreshold"]; exists && rawThreshold != nil {
		if typed, ok := rawThreshold.(float64); ok && !math.IsNaN(typed) && !math.IsInf(typed, 0) {
			copied := typed
			threshold = &copied
		}
	}
	baseline := &DefenseBaseline{
		CalculatedAt:    int64(calc),
		AverageDaily:    number("averageDaily"),
		AverageStream:   number("averageStream"),
		SampleDays:      int(number("sampleDays")),
		StreamCount:     number("streamCount"),
		ExcludedDays:    int(number("excludedDays")),
		AttackThreshold: threshold,
	}
	if hasCalc {
		return baseline, calc, true
	}
	return baseline, 0, false
}

func encodeDefenseBaseline(baseline DefenseBaseline) (string, error) {
	encoded, err := json.Marshal(baseline)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
