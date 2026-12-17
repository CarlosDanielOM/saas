package timer

import (
	"cmp"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	activeKey   = "timer:active"
	defaultLock = "worker:timer:lock"
)

func channelKey(channel string) string       { return "timer:channel:" + channel + ":timers" }
func heartbeatKey(channel, id string) string { return "timer:channel:" + channel + ":heartbeat:" + id }
func heartbeatUnitKey(channel, id string) string {
	return "timer:channel:" + channel + ":heartbeat-unit:" + id
}

type settings struct {
	once, start          bool
	lock                 string
	ttl, interval, retry float64
}

func readSettings(env *core.Env) settings {
	number := func(key string, fallback, minimum float64) float64 {
		raw, ok := env.Vars.Lookup(key)
		if !ok {
			return fallback
		}
		v := doc.StringToNumber(raw)
		if !doc.IsFinite(v) {
			return fallback
		}
		return max(v, minimum)
	}
	return settings{
		once: env.HasArg("--once"), start: env.Vars.Get("TIMER_WORKER_RUN_ON_START") == "true",
		lock:     cmp.Or(env.Vars.Get("TIMER_WORKER_LOCK_KEY"), defaultLock),
		ttl:      number("TIMER_WORKER_LOCK_TTL_SECONDS", 900, 120),
		interval: number("TIMER_WORKER_INTERVAL_MS", 60000, 60000),
		retry:    number("TIMER_WORKER_LOCK_RETRY_MS", 10000, 2000),
	}
}

func delay(ms float64) time.Duration {
	// Node clamps oversized setTimeout delays to one millisecond.
	if ms > 2147483647 {
		return time.Millisecond
	}
	return time.Duration(ms) * time.Millisecond
}

func (s settings) dryRun(env *core.Env) error {
	mode := "scheduler"
	if s.once {
		mode = "once"
	}
	value := func(k, fallback string) string { return cmp.Or(env.Vars.Get(k), fallback) }
	config := bson.D{
		{Key: "mode", Value: mode}, {Key: "dryRun", Value: true},
		{Key: "flags", Value: bson.D{{Key: "RUN_ONCE", Value: s.once}, {Key: "RUN_ON_START", Value: s.start}, {Key: "DRY_RUN", Value: true}}},
		{Key: "intervals", Value: bson.D{{Key: "INTERVAL_MS", Value: s.interval}, {Key: "LOCK_TTL_SECONDS", Value: s.ttl}, {Key: "LOCK_RETRY_MS", Value: s.retry}}},
		{Key: "keys", Value: bson.D{
			{Key: "LOCK_KEY", Value: s.lock}, {Key: "TIMER_ACTIVE_KEY", Value: activeKey},
			{Key: "timerChannelPattern", Value: channelKey("{channelID}")},
			{Key: "timerHeartbeatPattern", Value: heartbeatKey("{channelID}", "{timerID}")},
			{Key: "timerHeartbeatUnitPattern", Value: heartbeatUnitKey("{channelID}", "{timerID}")},
		}},
		{Key: "environment", Value: bson.D{
			{Key: "NODE_ENV", Value: value("NODE_ENV", "undefined")},
			{Key: "TIMER_WORKER_INTERVAL_MS", Value: value("TIMER_WORKER_INTERVAL_MS", "60000 (default)")},
			{Key: "TIMER_WORKER_RUN_ON_START", Value: value("TIMER_WORKER_RUN_ON_START", "false (default)")},
			{Key: "TIMER_WORKER_LOCK_KEY", Value: value("TIMER_WORKER_LOCK_KEY", defaultLock+" (default)")},
			{Key: "TIMER_WORKER_LOCK_TTL_SECONDS", Value: value("TIMER_WORKER_LOCK_TTL_SECONDS", "900 (default)")},
			{Key: "TIMER_WORKER_LOCK_RETRY_MS", Value: value("TIMER_WORKER_LOCK_RETRY_MS", "10000 (default)")},
			{Key: "DRAGONFLY_HOST", Value: value("DRAGONFLY_HOST", "undefined")},
		}},
	}
	raw, err := doc.MarshalIndent(config, "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(env.Stdout, string(raw))
	return err
}
