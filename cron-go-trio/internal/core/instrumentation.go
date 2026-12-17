package core

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/event"
)

type trace struct {
	id, span, parent, channel string
	sampled                   bool
}

func newTrace() trace {
	return trace{id: randomHex(16), span: randomHex(8), sampled: rand.IntN(100) == 0}
}

func recordSpan(e *Env, kind, name, outcome string, started time.Time, d time.Duration, tr trace) {
	ms := float64(d) / float64(time.Millisecond)
	t, ok := e.Metrics.(*telemetry)
	if !ok {
		e.Metrics.Observe(kind, name, ms, outcome)
		return
	}
	if !t.active.Load() {
		return
	}
	t.observeChannelAt(kind, name, ms, outcome, tr.channel, started.UnixMilli())
	if tr.id == "" {
		tr.sampled = rand.IntN(100) == 0
		if d < time.Second && outcome != "error" && !tr.sampled {
			return
		}
		tr.id, tr.span = randomHex(16), randomHex(8)
	}
	if !tr.sampled && d < time.Second && outcome != "error" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.spans) >= 300 {
		t.dropped.Add(1)
		return
	}
	var parent any
	if tr.parent != "" {
		parent = tr.parent
	}
	t.spans = append(t.spans, Fields{
		"traceId": tr.id, "spanId": tr.span, "parentId": parent, "channel": tr.channel,
		"sampled": tr.sampled, "partial": !tr.sampled, "at": started.UnixMilli(),
		"kind": cleanLabel(kind, 30), "name": cleanLabel(name, 100), "duration": ms, "outcome": cleanLabel(outcome, 30),
	})
}

func mongoMonitor(e *Env) *event.CommandMonitor {
	finish := func(ctx context.Context, name string, d time.Duration, outcome string) {
		switch name {
		case "hello", "isMaster", "isMasterQuery", "ismaster", "saslStart", "saslContinue", "authenticate", "endSessions":
			return
		}
		recordSpan(e, "database", "mongo."+name, outcome, e.Clock.Now().Add(-d), d, childTrace(ctx))
	}
	return &event.CommandMonitor{
		Succeeded: func(ctx context.Context, ev *event.CommandSucceededEvent) {
			finish(ctx, ev.CommandName, ev.Duration, "ok")
		},
		Failed: func(ctx context.Context, ev *event.CommandFailedEvent) {
			finish(ctx, ev.CommandName, ev.Duration, "error")
		},
	}
}

type cacheHook struct{ env *Env }

func (h cacheHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h cacheHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

var cacheMethods = map[string]string{
	"get": "get", "set": "set", "hget": "hGet", "hgetall": "hGetAll", "hset": "hSet", "exists": "exists", "del": "del",
	"zadd": "zAdd", "zpopmin": "zPopMin", "zcard": "zCard", "lpush": "lPush", "rpush": "rPush", "lpop": "lPop", "rpop": "rPop", "eval": "eval",
}

func (h cacheHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		name, ok := cacheMethods[cmd.Name()]
		if !ok {
			return next(ctx, cmd)
		}
		start := h.env.Clock.Now()
		err := next(ctx, cmd)
		outcome := "ok"
		if err != nil && err != redis.Nil {
			outcome = "error"
		}
		tr := childTrace(ctx)
		end := h.env.Clock.Now()
		recordSpan(h.env, "cache", name, outcome, start, end.Sub(start), tr)
		if outcome == "ok" && (name == "get" || name == "hGet") {
			hit := "hit"
			if err == redis.Nil {
				hit = "miss"
			}
			observeChannel(h.env, "cache_lookup", name, 0, hit, tr.channel, end)
		}
		return err
	}
}
