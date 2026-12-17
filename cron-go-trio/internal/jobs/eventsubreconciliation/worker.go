// Package eventsubreconciliation runs the long-interval singleton EventSub pass.
package eventsubreconciliation

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/eventsub"
	"dimacron/internal/twitch"
)

const worker = "eventsub_reconciliation"
const prefix = "EVENTSUB_RECONCILIATION_"

type config struct {
	Interval int64   `json:"intervalMs"`
	Delay    int64   `json:"requestDelayMs"`
	Grace    int64   `json:"missingGraceMs"`
	Ratio    float64 `json:"unhealthyCircuitBreakerRatio"`
	Minimum  float64 `json:"unhealthyCircuitBreakerMinCount"`
	Key      string  `json:"lockKey"`
	TTL      int64   `json:"lockTtlSeconds"`
	Start    bool    `json:"runOnStart"`
	Once     bool    `json:"runOnce"`
}

func resolve(env *core.Env) config {
	get := func(key string) string { return env.Vars.Get(prefix + key) }
	number := func(key string, fallback, floor float64) float64 {
		text := get(key)
		if text == "" {
			return fallback
		}
		v := doc.StringToNumber(text)
		if !doc.IsFinite(v) {
			return fallback
		}
		return max(floor, v)
	}
	key := get("LOCK_KEY")
	if key == "" {
		key = "worker:eventsub-reconciliation:lock"
	}
	return config{
		Interval: int64(number("INTERVAL_MS", 21600000, 3600000)),
		Delay:    int64(number("REQUEST_DELAY_MS", 250, 0)),
		Grace:    int64(number("MISSING_GRACE_MS", 43200000, 60000)),
		Ratio:    math.Min(1, number("UNHEALTHY_RATIO", 0.25, 0)), Minimum: number("UNHEALTHY_MIN_COUNT", 5, 1),
		Key: key, TTL: int64(number("LOCK_TTL_SECONDS", 10800, 600)),
		Start: get("RUN_ON_START") != "false", Once: env.HasArg("--once"),
	}
}

func Run(ctx context.Context, env *core.Env) error {
	cfg := resolve(env)
	out := json.NewEncoder(env.Stdout)
	out.SetIndent("", "  ")
	if env.Vars.Get(prefix+"ENABLED") == "false" {
		return out.Encode(core.Fields{"worker": worker, "message": "EventSub reconciliation worker disabled; EVENTSUB_RECONCILIATION_ENABLED=false", "enabled": false})
	}
	if env.HasArg("--dry-run") {
		return out.Encode(core.Fields{"worker": worker, "message": "Dry run mode - resolved configuration", "config": cfg})
	}
	err := bootstrap(ctx, env, cfg)
	if err != nil && ctx.Err() == nil {
		env.Log.Error("Failed to bootstrap EventSub reconciliation worker", core.Fields{"worker": worker, "errorCode": fmt.Sprintf("%T", err)})
		return err
	}
	return nil
}

func bootstrap(ctx context.Context, env *core.Env, cfg config) error {
	const caller = "EventsubReconciliationWorker"
	if _, err := env.Mongo.Database(ctx, caller); err != nil {
		return err
	}
	_, _ = twitch.New(env).SyncAccountsFromDB(ctx)
	cache, err := env.Redis.Client(ctx, caller)
	if err != nil {
		return err
	}
	run := func() error {
		lock := redisLock{cache, cfg.Key, fmt.Sprintf("%d-%d", os.Getpid(), env.Clock.Now().UnixMilli()), cfg.TTL}
		return runLocked(ctx, env, cfg, lock, eventsub.Reconcile)
	}
	if cfg.Once || cfg.Start {
		if err := run(); err != nil || cfg.Once {
			return err
		}
	}
	for ctx.Err() == nil {
		if err := env.Clock.Sleep(ctx, time.Duration(cfg.Interval)*time.Millisecond); err != nil {
			return err
		}
		if err := run(); err != nil {
			return err
		}
	}
	return nil
}
