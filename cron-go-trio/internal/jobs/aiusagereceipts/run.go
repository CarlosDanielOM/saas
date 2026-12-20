// Package aiusagereceipts ports ai_usage_receipts.worker.ts: it drains the
// durable receipt queue into the Mongo ledger under a single-consumer lease,
// then refreshes dirty dashboards and records queue health.
package aiusagereceipts

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/core"
	"dimacron/internal/usage"
)

const (
	defaultLockKey = "worker:ai-usage-receipts:lock"
	// Initialization, each customer write and each maintenance step get their own
	// bound; a whole batch may take longer.
	unitLimit      = 20 * time.Second
	maintenanceGap = 10 * time.Second
	repairGap      = 30 * time.Second
	repairBudget   = 5 * time.Second
	repairLimit    = 8
	maxAttempts    = 3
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
			w.persist = ledger.PersistReceipts
			w.repair = ledger.RepairPending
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

type worker struct {
	env      *core.Env
	cfg      config
	cache    usage.Cache
	stopping context.Context
	once     bool
	limit    time.Duration

	persist func(context.Context, string, string, string, []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error)
	repair  func(context.Context, string, int) (string, error)
	refresh func(context.Context, func() bool, usage.Bound) error
	monitor func(context.Context) error

	lastMaint, lastRepair time.Time
	repairCursor          string
}

func (w *worker) stopped() bool { return w.stopping.Err() != nil }

// unit bounds one step. On timeout the step's context is cancelled and the
// pass fails; the lease keeps its TTL because the step may still be running.
func unit[T any](w *worker, ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	if err := context.Cause(ctx); err != nil {
		var zero T
		return zero, err
	}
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

type counts struct{ processed, inserted, duplicates, expired, invalid, failed, deferred int }

func (c *counts) fields() core.Fields {
	return core.Fields{"worker": "ai_usage_receipts", "processed": c.processed, "inserted": c.inserted, "duplicates": c.duplicates,
		"expired": c.expired, "invalid": c.invalid, "failed": c.failed, "deferred": c.deferred}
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
	owner := usage.NewUUID()
	limit := min(queueChunk, w.cfg.batchSize)
	raws, err := w.claim(ctx, owner, limit, true)
	if err != nil || len(raws) == 0 {
		if w.once && err == nil && raws != nil {
			w.env.Log.Info("AI usage receipt batch completed", (&counts{}).fields())
		}
		return idle, err
	}

	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	beat, stop := context.WithCancel(work)
	var heartbeat sync.WaitGroup
	heartbeat.Go(func() { w.renew(beat, owner, cancel) })

	var c counts
	var released bool
	for len(raws) > 0 && !w.stopped() && work.Err() == nil {
		var retried bool
		last := len(raws) < limit || c.processed+len(raws) == w.cfg.batchSize
		retried, released, err = w.process(work, owner, raws, &c, last, stop)
		remaining := w.cfg.batchSize - c.processed
		if released || err != nil || c.deferred > 0 || remaining <= 0 || w.stopped() || (len(raws) < limit && !retried) {
			break
		}
		limit = min(queueChunk, remaining)
		raws, err = w.claim(work, owner, limit, false)
		if err != nil {
			break
		}
	}
	stop()
	heartbeat.Wait()
	if cause := context.Cause(work); cause != nil && !released && !errors.Is(err, errUnitTimeout) {
		err = cause
	}
	if errors.Is(err, errUnitTimeout) {
		// A timed-out call may still be unwinding. Leave the TTL in place.
		return batch{}, err
	}
	var releaseErr error
	if !released {
		released, releaseErr = unit(w, ctx, func(ctx context.Context) (bool, error) {
			return usage.ReleaseLock(ctx, w.cache, w.cfg.lockKey, owner)
		})
	}
	if err != nil && !errors.Is(err, errQueueLeaseLost) {
		return batch{}, err
	}
	if releaseErr != nil {
		return batch{}, releaseErr
	}
	if !released || errors.Is(err, errQueueLeaseLost) {
		w.env.Log.Warn("AI usage receipt queue lease lost", core.Fields{"worker": "ai_usage_receipts"})
	}
	if c.processed > 0 || w.once {
		w.env.Log.Info("AI usage receipt batch completed", c.fields())
	}
	success := released && err == nil && c.failed == 0 && c.invalid == 0 && c.deferred == 0
	return batch{processed: c.processed, success: success, ready: success && c.processed == w.cfg.batchSize && !w.stopped()}, nil
}

func (w *worker) maintain(ctx context.Context) error {
	now := w.env.Clock.Now()
	if w.stopped() || (!w.once && !w.lastMaint.IsZero() && now.Sub(w.lastMaint) < maintenanceGap) {
		return nil
	}
	if w.once || w.lastRepair.IsZero() || now.Sub(w.lastRepair) >= repairGap {
		next, err := unit(w, ctx, func(ctx context.Context) (string, error) {
			repairCtx, cancel := context.WithTimeout(ctx, repairBudget)
			defer cancel()
			return w.repair(repairCtx, w.repairCursor, repairLimit)
		})
		if errors.Is(err, errUnitTimeout) {
			return err
		}
		// The ledger returns progress even when a day was busy or the
		// budget ran out. Do not let a single bad day starve later ones.
		w.repairCursor, w.lastRepair = next, w.env.Clock.Now()
		if err != nil {
			w.env.Log.Warn("AI usage pending day repair incomplete", core.Fields{"worker": "ai_usage_receipts", "error": fmt.Sprintf("%T", err)})
		}
		if w.stopped() || ctx.Err() != nil {
			return ctx.Err()
		}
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
	w.lastMaint = w.env.Clock.Now()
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
