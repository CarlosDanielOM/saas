package memory

import (
	"context"
	"math"
	"time"

	"dimacron/internal/platform"
)

// StreamMemoryJobMetricInput mirrors StreamMemoryJobMetricInput.
type StreamMemoryJobMetricInput struct {
	ChannelID string
	LatencyMS float64
	Failed    bool
	Status    string
	JobType   string
	Source    string
}

// StreamMemoryActionMetricInput mirrors StreamMemoryActionMetricInput.
type StreamMemoryActionMetricInput struct {
	ChannelID string
	Action    string
	Source    string
	Count     float64
}

func metricMinuteBucket(now time.Time) string {
	utc := now.UTC()
	return utc.Format("200601021504")
}

func metricPrefix(vars platform.Vars) string {
	raw := ""
	if vars != nil {
		raw = vars.Get("BOT_METRICS_PREFIX")
	}
	if raw == "" {
		return BotMetricsDefaultPrefix
	}
	return raw
}

func metricTimestamp(now time.Time) string {
	return ISOString(now)
}

// RecordStreamMemoryJobMetric mirrors recordStreamMemoryJobMetric in
// bot_runtime_metrics.ts (best-effort, errors swallowed).
func RecordStreamMemoryJobMetric(ctx context.Context, env *platform.Env, input StreamMemoryJobMetricInput) {
	if env == nil || env.Cache == nil {
		return
	}
	now := platform.ClockOf(env).Now()
	cache, err := env.Cache.Client(ctx, "BotRuntimeMetrics.StreamMemory")
	if err != nil || cache == nil {
		return
	}
	prefix := metricPrefix(env.Vars)
	bucket := metricMinuteBucket(now)
	minuteKey := prefix + ":stream_memory:job:minute:" + bucket
	channelMinuteKey := prefix + ":stream_memory:job:channel:" + input.ChannelID + ":minute:" + bucket
	cumulativeKey := prefix + ":stream_memory:job:cumulative"

	latency := math.Max(0, platform.RoundJS(input.LatencyMS))
	status := input.Status
	if status == "" {
		status = "noop"
	}
	jobType := input.JobType
	if jobType == "" {
		jobType = "unknown"
	}
	source := input.Source
	if source == "" {
		source = "stream_offline"
	}
	increment := func(key string) error {
		if err := cache.HIncrBy(ctx, key, "requests", 1).Err(); err != nil {
			return err
		}
		if err := cache.HIncrBy(ctx, key, "job:"+jobType, 1).Err(); err != nil {
			return err
		}
		if err := cache.HIncrBy(ctx, key, "source:"+source, 1).Err(); err != nil {
			return err
		}
		if err := cache.HIncrBy(ctx, key, "status:"+status, 1).Err(); err != nil {
			return err
		}
		if err := cache.HIncrBy(ctx, key, "latencyMsTotal", int64(latency)).Err(); err != nil {
			return err
		}
		if input.Failed {
			if err := cache.HIncrBy(ctx, key, "errors", 1).Err(); err != nil {
				return err
			}
		}
		return nil
	}
	if err := increment(minuteKey); err != nil {
		return
	}
	if err := increment(channelMinuteKey); err != nil {
		return
	}
	if err := increment(cumulativeKey); err != nil {
		return
	}
	if err := cache.HSet(ctx, cumulativeKey, "updatedAt", metricTimestamp(now)).Err(); err != nil {
		return
	}
	ttl := time.Duration(SemanticMetricsTTLSeconds) * time.Second
	_ = cache.Expire(ctx, minuteKey, ttl).Err()
	_ = cache.Expire(ctx, channelMinuteKey, ttl).Err()
	_ = cache.Expire(ctx, cumulativeKey, ttl).Err()
}

// RecordStreamMemoryActionMetric mirrors recordStreamMemoryActionMetric.
func RecordStreamMemoryActionMetric(ctx context.Context, env *platform.Env, input StreamMemoryActionMetricInput) {
	if env == nil || env.Cache == nil {
		return
	}
	count := math.Max(0, platform.RoundJS(input.Count))
	if count <= 0 {
		return
	}
	now := platform.ClockOf(env).Now()
	cache, err := env.Cache.Client(ctx, "BotRuntimeMetrics.StreamMemory")
	if err != nil || cache == nil {
		return
	}
	prefix := metricPrefix(env.Vars)
	bucket := metricMinuteBucket(now)
	minuteKey := prefix + ":stream_memory:action:minute:" + bucket
	channelMinuteKey := prefix + ":stream_memory:action:channel:" + input.ChannelID + ":minute:" + bucket
	cumulativeKey := prefix + ":stream_memory:action:cumulative"
	action := input.Action
	if action == "" {
		action = "unknown"
	}
	source := input.Source
	if source == "" {
		source = "stream_offline"
	}
	countInt := int64(count)
	increment := func(key string) error {
		if err := cache.HIncrBy(ctx, key, "count", countInt).Err(); err != nil {
			return err
		}
		if err := cache.HIncrBy(ctx, key, "action:"+action, countInt).Err(); err != nil {
			return err
		}
		if err := cache.HIncrBy(ctx, key, "source:"+source, countInt).Err(); err != nil {
			return err
		}
		return nil
	}
	if err := increment(minuteKey); err != nil {
		return
	}
	if err := increment(channelMinuteKey); err != nil {
		return
	}
	if err := increment(cumulativeKey); err != nil {
		return
	}
	if err := cache.HSet(ctx, cumulativeKey, "updatedAt", metricTimestamp(now)).Err(); err != nil {
		return
	}
	ttl := time.Duration(SemanticMetricsTTLSeconds) * time.Second
	_ = cache.Expire(ctx, minuteKey, ttl).Err()
	_ = cache.Expire(ctx, channelMinuteKey, ttl).Err()
	_ = cache.Expire(ctx, cumulativeKey, ttl).Err()
}
