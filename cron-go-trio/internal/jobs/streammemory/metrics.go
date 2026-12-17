package streammemory

import (
	"context"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/memory"
)

func (c *consumer) jobMetrics(ctx context.Context, in memory.Input, name string, result memory.Result, elapsed time.Duration) {
	fields := map[string]int64{"requests": 1, "job:" + name: 1, "source:" + in.Source: 1, "status:" + result.Status: 1, "latencyMsTotal": max(0, elapsed.Round(time.Millisecond).Milliseconds())}
	if result.Failed {
		fields["errors"] = 1
	}
	c.record(ctx, "job", in.ChannelID, fields)
}

func (c *consumer) actionMetrics(ctx context.Context, in memory.Input, counts map[string]int64) {
	fields := map[string]int64{}
	for action, n := range counts {
		fields["action:"+action] += n
		fields["count"] += n
		fields["source:"+in.Source] += n
	}
	c.record(ctx, "action", in.ChannelID, fields)
}

func (c *consumer) record(ctx context.Context, kind, channel string, fields map[string]int64) {
	client, err := c.env.Redis.Client(ctx, "BotRuntimeMetrics.StreamMemory")
	if err != nil {
		return
	}
	now := c.env.Clock.Now().UTC()
	prefix := c.env.Vars.Get("BOT_METRICS_PREFIX")
	if prefix == "" {
		prefix = "metrics:bot"
	}
	prefix += ":stream_memory:" + kind
	minute := ":minute:" + now.Format("200601021504")
	cumulative := prefix + ":cumulative"
	pipe := client.Pipeline()
	for _, key := range []string{prefix + minute, prefix + ":channel:" + channel + minute, cumulative} {
		for field, n := range fields {
			pipe.HIncrBy(ctx, key, field, n)
		}
		if key == cumulative {
			pipe.HSet(ctx, key, "updatedAt", doc.ISOTime(now))
		}
		pipe.Expire(ctx, key, 24*time.Hour)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		c.env.Log.Warn("Stream memory metrics write failed", nil)
	}
}
