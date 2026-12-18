package freecreditreset

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
)

type config struct {
	IntervalMS int    `json:"intervalMs"`
	BatchSize  int    `json:"batchSize"`
	LockKey    string `json:"lockKey"`
	TTLSeconds int    `json:"lockTtlSeconds"`
	RunOnStart bool   `json:"runOnStart"`
	Once       bool   `json:"runOnce"`
}

func configure(env *core.Env) config {
	get := func(key string) string { return env.Vars.Get("FREE_CREDIT_RESET_" + key) }
	number := func(key string, fallback, minimum int) int {
		n, err := strconv.Atoi(strings.TrimSpace(get(key)))
		if err != nil {
			return fallback
		}
		return max(n, minimum)
	}
	key := get("LOCK_KEY")
	if key == "" {
		key = "worker:free-credit-reset:lock"
	}
	return config{
		IntervalMS: number("INTERVAL_MS", 3600000, 60000), BatchSize: min(1000, number("BATCH_SIZE", 100, 1)),
		LockKey: key, TTLSeconds: number("LOCK_TTL_SECONDS", 1800, 60),
		RunOnStart: get("RUN_ON_START") != "false", Once: env.HasArg("--once"),
	}
}

const release = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end return 0`
const extend = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("EXPIRE", KEYS[1], ARGV[2]) end return 0`

func lockedScan(ctx context.Context, s scanner, cache *redis.Client, c config) (err error) {
	endPass := core.BeginWorkerPass(s.env)
	var worked, failed int
	var lockLost bool
	defer func() {
		switch {
		case err != nil:
			endPass(0, err)
		case lockLost:
			endPass(0, errLost)
		case failed > 0:
			endPass(0, errScanPartial)
		default:
			endPass(worked, nil)
		}
	}()
	owner := rand.Text()
	ttl := time.Duration(c.TTLSeconds) * time.Second
	acquired, err := cache.SetNX(ctx, c.LockKey, owner, ttl).Result()
	if err != nil || !acquired {
		return err
	}

	active, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	keys := []string{c.LockKey}
	go func() {
		defer close(done)
		heartbeat := max(5*time.Second, ttl/3/time.Millisecond*time.Millisecond)
		for s.env.Clock.Sleep(active, heartbeat) == nil {
			n, err := cache.Eval(active, extend, keys, owner, c.TTLSeconds).Int64()
			if err != nil || n != 1 {
				cancel()
				return
			}
		}
	}()
	defer func() {
		cancel()
		<-done
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		err = errors.Join(err, cache.Eval(cleanup, release, keys, owner).Err())
	}()
	s.ownsLock = func(ctx context.Context) bool {
		value, err := cache.Get(ctx, c.LockKey).Result()
		return err == nil && value == owner
	}
	worked, failed, err = s.scanCounts(active, c.BatchSize)
	if ctx.Err() == nil && (active.Err() != nil || errors.Is(err, errLost)) {
		lockLost = true
		s.env.Log.Warn("Free credit reset lock lost", core.Fields{"worker": "free_credit_reset"})
		return nil
	}
	return err
}

// This worker has its own startup policy and runs one paged scan per interval.
func Run(ctx context.Context, env *core.Env) error {
	c := configure(env)
	if env.Vars.Get("FREE_CREDIT_RESET_ENABLED") == "false" {
		return json.NewEncoder(env.Stdout).Encode(core.Fields{"worker": "free_credit_reset", "enabled": false, "message": "Free credit reset worker disabled; FREE_CREDIT_RESET_ENABLED=false"})
	}
	if env.HasArg("--dry-run") {
		return json.NewEncoder(env.Stdout).Encode(core.Fields{"worker": "free_credit_reset", "message": "Dry run mode - resolved configuration", "config": c})
	}
	db, err := env.Mongo.Database(ctx, "FreeCreditResetWorker")
	if err != nil {
		return err
	}
	cache, err := env.Redis.Client(ctx, "FreeCreditResetWorker")
	if err != nil {
		return err
	}
	s := scanner{env: env, ledger: mongoLedger{db.Collection("users")}, polar: billing.New(env)}
	for run := c.Once || c.RunOnStart; ctx.Err() == nil; run = true {
		if run {
			err = lockedScan(ctx, s, cache, c)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil || c.Once {
				return err
			}
		}
		if err = env.Clock.Sleep(ctx, time.Duration(c.IntervalMS)*time.Millisecond); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}
