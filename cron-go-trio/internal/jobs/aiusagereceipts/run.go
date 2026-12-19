// Package aiusagereceipts ports ai_usage_receipts.worker.ts: it drains the
// durable receipt queue into the Mongo ledger under a single-consumer lease,
// then refreshes dirty dashboards and records queue health.
package aiusagereceipts

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/core"
	"dimacron/internal/usage"
)

const (
	defaultLockKey = "worker:ai-usage-receipts:lock"
	// Initialization, each receipt and each maintenance step get their own
	// bound; a whole batch may take longer.
	unitLimit      = 20 * time.Second
	maintenanceGap = 10 * time.Second
	planCacheTTL   = 60 * time.Second
	maxAttempts    = 3

	reclaimScript = `
local moved = 0
while true do
    local item = redis.call('RPOP', KEYS[1])
    if not item then return moved end
    redis.call('LPUSH', KEYS[2], item)
    moved = moved + 1
end
`
	extendLockScript = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], ARGV[2]) end
return 0
`
)

// errUnitTimeout fails the pass; the supervisor restarts the worker and the
// claimed receipts are reclaimed, never dropped.
var errUnitTimeout = errors.New("AI usage operation exceeded its 20-second watchdog")

type config struct {
	intervalMS, lockTTLSeconds float64
	batchSize                  int
	lockKey                    string
}

// finiteOr is finite() in the worker: Number(value || fallback) when finite.
func finiteOr(vars core.Vars, key string, fallback float64) float64 {
	if v := usage.EnvNumber(vars, key, fallback); !math.IsNaN(v) && !math.IsInf(v, 0) {
		return v
	}
	return fallback
}

func loadConfig(vars core.Vars) config {
	lockKey := vars.Get("AI_USAGE_RECEIPTS_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	return config{
		intervalMS:     math.Max(250, finiteOr(vars, "AI_USAGE_RECEIPTS_INTERVAL_MS", 1_000)),
		batchSize:      int(math.Max(1, math.Min(1_000, math.Ceil(finiteOr(vars, "AI_USAGE_RECEIPTS_BATCH_SIZE", 200))))),
		lockKey:        lockKey,
		lockTTLSeconds: math.Max(30, math.Floor(finiteOr(vars, "AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS", 300))),
	}
}

func (c config) interval() time.Duration {
	return time.Duration(c.intervalMS * float64(time.Millisecond))
}

func (c config) heartbeat() time.Duration {
	return time.Duration(math.Max(5_000, math.Floor(c.lockTTLSeconds*1000/3))) * time.Millisecond
}

func (c config) dryRun() string {
	return usage.StringifyJSON(usage.Object{
		{Key: "worker", Value: "ai_usage_receipts"},
		{Key: "message", Value: "Dry run mode - resolved configuration"},
		{Key: "config", Value: usage.Object{
			{Key: "intervalMs", Value: c.intervalMS}, {Key: "batchSize", Value: c.batchSize},
			{Key: "lockKey", Value: c.lockKey}, {Key: "lockTtlSeconds", Value: c.lockTTLSeconds},
		}},
	})
}

const disabledLine = `{"worker":"ai_usage_receipts","message":"AI usage receipts worker disabled","enabled":false}`

// Run is the ai-usage-receipts worker.
func Run(ctx context.Context, env *core.Env) error {
	if env.Vars.Get("AI_USAGE_RECEIPTS_ENABLED") == "false" {
		_, err := fmt.Fprintln(env.Stdout, disabledLine)
		return err
	}
	cfg := loadConfig(env.Vars)
	return core.Run(ctx, env, core.Spec{
		Name: "ai-usage-receipts", Prefix: "ai_usage_receipts", BatchMetric: "batch_receipts",
		DryRun: cfg.dryRun(),
		// Only storage failures and watchdog timeouts fail a pass; a receipt
		// that fails is requeued or dead-lettered in place.
		OnFailure: core.Exit,
		Setup: func(stop context.Context) (core.Runtime, error) {
			w := &worker{env: env, cfg: cfg, stopping: stop, once: env.HasArg("--once"), limit: unitLimit}
			type services struct {
				db    *mongo.Database
				cache usage.Cache
			}
			s, err := unit(w, stop, func(ctx context.Context) (services, error) {
				db, err := env.Mongo.Database(ctx, "AiUsageReceiptsWorker")
				if err != nil {
					return services{}, err
				}
				client, err := env.Redis.Client(ctx, "AiUsageReceiptsWorker")
				if err != nil {
					return services{}, err
				}
				return services{db, client}, nil
			})
			if err != nil {
				return core.Runtime{}, err
			}
			ledger := usage.NewLedger(s.db, s.cache, env.Clock)
			w.cache = s.cache
			w.persist = ledger.PersistReceipt
			w.lookupTier = func(ctx context.Context, channelID string) (string, error) {
				return usage.ChannelPlanTier(ctx, s.db, channelID)
			}
			w.refresh = func(ctx context.Context, stopping func() bool, bound usage.Bound) error {
				_, err := ledger.RefreshDashboards(ctx, usage.DashboardRefreshLimit, stopping, bound)
				return err
			}
			w.monitor = func(ctx context.Context) error {
				_, err := usage.MonitorQueues(ctx, s.cache, env.Vars, env.Log, env.Clock.Now())
				return err
			}
			return core.Runtime{Pass: w.pass, Delay: w.delay}, nil
		},
	})
}

type planEntry struct {
	tier    string
	expires time.Time
}

type worker struct {
	env      *core.Env
	cfg      config
	cache    usage.Cache
	stopping context.Context
	once     bool
	limit    time.Duration

	persist    func(context.Context, usage.QueuedReceipt, string) (string, error)
	lookupTier func(context.Context, string) (string, error)
	refresh    func(context.Context, func() bool, usage.Bound) error
	monitor    func(context.Context) error

	planMu     sync.Mutex
	plans      map[string]planEntry
	maintained bool
	lastMaint  time.Time
}

func (w *worker) stopped() bool { return w.stopping.Err() != nil }

// unit bounds one step. On timeout the step's context is cancelled and the
// pass fails; the lease keeps its TTL because the step may still be running.
func unit[T any](w *worker, ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	stepCtx, cancel := context.WithCancelCause(ctx)
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := step(stepCtx)
		done <- result{value, err}
	}()
	select {
	case r := <-done:
		cancel(nil)
		return r.value, r.err
	case <-w.env.Clock.After(w.limit):
		cancel(errUnitTimeout)
		core.WorkerWatchdog(w.env)
		var zero T
		return zero, errUnitTimeout
	}
}

func (w *worker) bound(ctx context.Context, step func(context.Context) error) error {
	_, err := unit(w, ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, step(ctx) })
	return err
}

// resolvePlan caches each channel's retention tier for 60 s.
func (w *worker) resolvePlan(ctx context.Context, channelID string) (string, error) {
	now := w.env.Clock.Now()
	w.planMu.Lock()
	if entry, ok := w.plans[channelID]; ok && entry.expires.After(now) {
		w.planMu.Unlock()
		return entry.tier, nil
	}
	w.planMu.Unlock()
	tier, err := w.lookupTier(ctx, channelID)
	if err != nil {
		return "", err
	}
	w.planMu.Lock()
	if w.plans == nil {
		w.plans = map[string]planEntry{}
	}
	w.plans[channelID] = planEntry{tier, w.env.Clock.Now().Add(planCacheTTL)}
	w.planMu.Unlock()
	return tier, nil
}

type counts struct{ processed, inserted, duplicates, expired, invalid, failed int }

func (c *counts) fields() core.Fields {
	return core.Fields{"worker": "ai_usage_receipts", "processed": c.processed, "inserted": c.inserted, "duplicates": c.duplicates,
		"expired": c.expired, "invalid": c.invalid, "failed": c.failed}
}

const (
	queueEmpty = iota
	receiptHandled
	receiptFailed
)

// handle persists one receipt, acknowledges it and bumps the read-cache
// generation. Any failure here requeues the raw entry.
func (w *worker) handle(ctx context.Context, raw string, receipt usage.QueuedReceipt, c *counts) error {
	tier, err := w.resolvePlan(ctx, receipt.ChannelID)
	if err != nil {
		return err
	}
	result, err := w.persist(ctx, receipt, tier)
	if err != nil {
		return err
	}
	switch result {
	case usage.Inserted:
		c.inserted++
	case usage.Duplicate:
		c.duplicates++
	default:
		c.expired++
	}
	if err := usage.CompleteJob(ctx, w.cache, usage.ReceiptsQueue, raw); err != nil {
		return err
	}
	return usage.BumpGeneration(ctx, w.cache, receipt.ChannelID)
}

func (w *worker) processNext(ctx context.Context, c *counts) (int, error) {
	raw, ok, err := usage.ClaimJob(ctx, w.cache, usage.ReceiptsQueue, w.env.Clock.Now())
	if err != nil {
		return 0, err
	}
	if !ok || raw == "" {
		return queueEmpty, nil
	}
	c.processed++
	receipt, valid := usage.ParseQueuedReceipt(raw)
	finish := core.BeginWorkerItem(w.env, receipt.EnqueuedAt)
	handled := false
	defer func() {
		if handled {
			finish(nil)
		} else {
			finish(core.ErrPassFailed)
		}
	}()
	if !valid {
		c.invalid++
		decision, err := usage.FailJob(ctx, w.cache, usage.ReceiptsQueue, raw, true, maxAttempts)
		if err != nil {
			return 0, err
		}
		if decision == usage.FailDead {
			core.WorkerDeadAdded(w.env, 1)
		}
		return receiptFailed, nil
	}
	if cause := w.handle(ctx, raw, receipt, c); cause != nil {
		c.failed++
		decision, err := usage.FailJob(ctx, w.cache, usage.ReceiptsQueue, raw, false, maxAttempts)
		if err != nil {
			return 0, err
		}
		switch decision {
		case usage.FailRequeued:
			core.WorkerRetry(w.env)
		case usage.FailDead:
			core.WorkerDeadAdded(w.env, 1)
		}
		w.env.Log.Error("Receipt persistence failed; requeued or retained in dead letters",
			core.Fields{"worker": "ai_usage_receipts", "channelID": receipt.ChannelID, "error": cause.Error()})
		return receiptFailed, nil
	}
	handled = true
	return receiptHandled, nil
}

type batch struct {
	processed      int
	success, ready bool
}

func (w *worker) runBatch(ctx context.Context) (batch, error) {
	idle := batch{success: true}
	if w.stopped() {
		return idle, nil
	}
	owner := fmt.Sprintf("%d-%d", os.Getpid(), w.env.Clock.Now().UnixMilli())
	acquired, err := unit(w, ctx, func(ctx context.Context) (bool, error) {
		return usage.SetNX(ctx, w.cache, w.cfg.lockKey, owner, w.cfg.lockTTLSeconds)
	})
	if err != nil {
		return idle, err
	}
	if !acquired {
		return idle, nil
	}
	var lockLost atomic.Bool
	stopBeat := make(chan struct{})
	beatCtx := context.WithoutCancel(ctx)
	go func() {
		for {
			select {
			case <-stopBeat:
				return
			case <-w.env.Clock.After(w.cfg.heartbeat()):
				n, err := w.cache.Eval(beatCtx, extendLockScript, []string{w.cfg.lockKey}, owner, usage.JSString(w.cfg.lockTTLSeconds)).Int64()
				if err != nil || n != 1 {
					lockLost.Store(true)
				}
			}
		}
	}()
	c := &counts{}
	success := true
	var failure error
	func() {
		defer close(stopBeat)
		if !w.stopped() {
			if _, err := unit(w, ctx, func(ctx context.Context) (any, error) {
				return w.cache.Eval(ctx, reclaimScript, []string{usage.ReceiptProcessingKey, usage.ReceiptQueueKey}).Result()
			}); err != nil {
				failure = err
				return
			}
			for !w.stopped() && !lockLost.Load() && c.processed < w.cfg.batchSize {
				state, err := unit(w, ctx, func(ctx context.Context) (int, error) { return w.processNext(ctx, c) })
				if err != nil {
					failure = err
					return
				}
				if state == queueEmpty {
					break
				}
				success = success && state == receiptHandled
			}
		}
		if c.processed > 0 || w.once {
			w.env.Log.Info("AI usage receipt batch completed", c.fields())
		}
	}()
	if errors.Is(failure, errUnitTimeout) {
		return batch{}, failure
	}
	released, err := unit(w, ctx, func(ctx context.Context) (bool, error) {
		return usage.ReleaseLock(ctx, w.cache, w.cfg.lockKey, owner)
	})
	if failure == nil {
		failure = err
	}
	if failure != nil {
		return batch{}, failure
	}
	// Continue at once only after a clean, full batch whose lock was still
	// ours when released. A partial batch already saw the queue empty, and a
	// failed one keeps the normal interval so retries are paced.
	ready := success && c.processed == w.cfg.batchSize && !w.stopped() && !lockLost.Load() && released
	return batch{processed: c.processed, success: success, ready: ready}, nil
}

func (w *worker) maintain(ctx context.Context) error {
	if w.stopped() || (!w.once && w.maintained && w.env.Clock.Now().Sub(w.lastMaint) < maintenanceGap) {
		return nil
	}
	if err := w.refresh(ctx, w.stopped, w.bound); err != nil {
		return err
	}
	if w.stopped() {
		return nil
	}
	if err := w.bound(ctx, w.monitor); err != nil {
		return err
	}
	w.maintained, w.lastMaint = true, w.env.Clock.Now()
	return nil
}

func (w *worker) pass(ctx context.Context) (core.Outcome, error) {
	b, err := w.runBatch(ctx)
	if err != nil {
		return core.Outcome{}, err
	}
	if err := w.maintain(ctx); err != nil {
		return core.Outcome{}, err
	}
	events := 0
	if b.success {
		events = b.processed
	}
	return core.Outcome{Events: events, Failed: !b.success, Ready: b.ready}, nil
}

func (w *worker) delay(outcome *core.Outcome) time.Duration {
	if outcome != nil && outcome.Ready {
		return 0
	}
	return w.cfg.interval()
}
