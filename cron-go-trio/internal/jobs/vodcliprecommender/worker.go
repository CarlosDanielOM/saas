// Package vodcliprecommender consumes the dedicated fenced Redis transport.
// As in the original worker, reconciliation and lease renewals continue
// concurrently while a single long VOD is processed.
package vodcliprecommender

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"dimacron/internal/clips"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/queue"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type config struct {
	lock                                       string
	ttl, lockRetry, block, delay, interval     time.Duration
	attempts, heartbeatFailures, batch, maxAge int
}

func settings(vars core.Vars) config {
	read := func(name string, minValue, fallback int, zeroDefault bool) int {
		raw := vars.Get("CLIP_RECOMMENDATIONS_" + name)
		n := doc.StringToNumber(raw)
		if raw == "" || !doc.IsFinite(n) || zeroDefault && n == 0 {
			return fallback
		}
		return max(minValue, int(n))
	}
	return config{
		lock:      cmp.Or(vars.Get("CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY"), "worker:clip-recommendations:lock"),
		ttl:       time.Duration(read("WORKER_LOCK_TTL_SECONDS", 120, 1800, false)) * time.Second,
		lockRetry: time.Duration(read("WORKER_LOCK_RETRY_MS", 2000, 10000, false)) * time.Millisecond,
		block:     time.Duration(read("QUEUE_BLOCK_TIMEOUT_SECONDS", 1, 5, false)) * time.Second,
		delay:     time.Duration(read("REQUEUE_DELAY_MS", 800, 5000, false)) * time.Millisecond,
		interval:  time.Duration(read("RECONCILIATION_INTERVAL_MS", 60000, 900000, true)) * time.Millisecond,
		attempts:  read("JOB_MAX_ATTEMPTS", 1, 2, false), heartbeatFailures: read("HEARTBEAT_FAILURE_LIMIT", 2, 3, true),
		batch: read("RECONCILIATION_BATCH_SIZE", 1, 25, true), maxAge: read("JOB_MAX_AGE_SECONDS", 300, 86400, true),
	}
}
func (c config) dryRun(env *core.Env) error {
	b, err := doc.MarshalIndent(bson.D{
		{Key: "worker", Value: "clip_recommendations"}, {Key: "queueKey", Value: queue.ClipQueueKey}, {Key: "processingKey", Value: queue.ClipProcessingKey},
		{Key: "deadLetterKey", Value: queue.ClipDeadLetterKey}, {Key: "lockKey", Value: c.lock}, {Key: "job", Value: queue.ClipAnalysisJob},
		{Key: "maxJobAgeSeconds", Value: c.maxAge}, {Key: "reconciliationIntervalMs", Value: c.interval.Milliseconds()}, {Key: "reconciliationBatchSize", Value: c.batch},
	}, "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(env.Stdout, string(b))
	return err
}

type worker struct {
	config
	env       *core.Env
	transport *queue.Transport
	q         *queue.Queue
	service   *clips.Service
	lease     *queue.Lock
	stop      context.CancelCauseFunc
}

const caller = "ClipRecommendationsWorker"

func Run(stopping context.Context, env *core.Env) error {
	cfg := settings(env.Vars)
	if env.HasArg("--dry-run") {
		return cfg.dryRun(env)
	}
	redis, err := env.Redis.Client(stopping, caller)
	if err != nil {
		return err
	}
	db, err := env.Mongo.Database(stopping, caller)
	if err != nil {
		return err
	}
	q := queue.FromEnv(env, caller)
	lease := q.Lock(cfg.lock, fmt.Sprintf("%d-%d", os.Getpid(), env.Clock.Now().UnixMilli()), cfg.ttl)
	w := &worker{config: cfg, env: env, q: q, service: clips.New(env, db, redis), lease: lease,
		transport: q.Transport(queue.ClipQueueKey, queue.ClipProcessingKey, queue.ClipDeadLetterKey, lease)}
	for {
		ok, err := w.lease.Acquire(stopping)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		env.Log.Warn("Another clip worker is active. Waiting for lock.", core.Fields{"retryInMs": w.lockRetry.Milliseconds()})
		if env.Clock.Sleep(stopping, w.lockRetry) != nil {
			return nil
		}
	}
	ctx, stop := context.WithCancelCause(context.WithoutCancel(stopping))
	w.stop = stop
	var wg sync.WaitGroup
	defer func() {
		stop(nil)
		wg.Wait()
		release, cancel := context.WithTimeout(context.WithoutCancel(stopping), 3*time.Second)
		defer cancel()
		if _, err := w.lease.Release(release); err != nil {
			env.Log.Warn("Clip worker lock release failed", nil)
		}
	}()
	wg.Go(func() { w.heartbeat(ctx) })
	// Let an active item finish within the supervisor's shutdown grace period.
	wg.Go(func() { queue.AbortAfterGrace(stopping, ctx, stop, env.Clock, 18*time.Second) })
	if err = w.service.EnsureIndexes(ctx); err != nil {
		return err
	}
	if _, err = w.transport.RecoverInterrupted(ctx, 100); err != nil {
		return err
	}
	reconcileCtx, cancelReconcile := context.WithCancel(ctx)
	stopReconcile := context.AfterFunc(stopping, cancelReconcile)
	defer stopReconcile()
	defer cancelReconcile()
	if _, err = w.reconcile(reconcileCtx); err != nil {
		if stopping.Err() != nil {
			return nil
		}
		return err
	}
	wg.Go(func() {
		for env.Clock.Sleep(reconcileCtx, w.interval) == nil && stopping.Err() == nil {
			n, err := w.reconcile(reconcileCtx)
			if err != nil && reconcileCtx.Err() == nil {
				env.Log.Error("Clip recommendation reconciliation failed", nil)
			}
			if n > 0 {
				env.Log.Info("Queued clip recommendation recovery jobs", core.Fields{"enqueued": n})
			}
		}
	})
	err = w.consume(ctx, stopping)
	if stopping.Err() != nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func (w *worker) reconcile(ctx context.Context) (int, error) {
	endPass := core.BeginWorkerPass(w.env)
	n, err := w.service.Reconcile(ctx, w.q, w.batch, w.interval, w.active)
	if err != nil {
		endPass(0, err)
	} else {
		endPass(n, nil)
	}
	return n, err
}

func (w *worker) refresh(ctx context.Context) error {
	return queue.RequireLease(w.lease.Extend(ctx))
}
func (w *worker) active(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := w.refresh(ctx); err != nil {
		if errors.Is(err, queue.ErrLeaseLost) {
			w.stop(queue.ErrLeaseLost)
		}
		return err
	}
	return ctx.Err()
}
func (w *worker) heartbeat(ctx context.Context) {
	interval := max(5*time.Second, time.Duration(w.ttl.Milliseconds()/int64(w.heartbeatFailures+1))*time.Millisecond)
	failures := 0
	for w.env.Clock.Sleep(ctx, interval) == nil {
		err := w.refresh(ctx)
		if err == nil {
			failures = 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		failures++
		w.env.Log.Warn("Clip worker lock heartbeat failed", core.Fields{"consecutiveFailures": failures, "failureLimit": w.heartbeatFailures})
		if errors.Is(err, queue.ErrLeaseLost) || queue.HeartbeatLimitReached(failures, w.heartbeatFailures) {
			w.stop(queue.ErrLeaseLost)
			return
		}
	}
}

func (w *worker) consume(ctx, stopping context.Context) error {
	var next time.Time
	once := w.env.HasArg("--once")
	for ctx.Err() == nil && stopping.Err() == nil {
		if !w.env.Clock.Now().Before(next) {
			n, err := w.transport.RecoverInterrupted(ctx, 100)
			if err != nil {
				return err
			}
			recovered, err := w.q.Recover(ctx, queue.ClipQueueKey, 100)
			if err != nil {
				return err
			}
			if n < 100 && !recovered.Full(100) {
				next = w.env.Clock.Now().Add(30 * time.Second)
			}
		}
		raw, ok, err := w.transport.TakeWhileRunning(stopping, ctx, queue.Right, queue.Left, w.block)
		if err != nil {
			return err
		}
		if ok {
			retry, err := w.receive(ctx, raw)
			if err != nil {
				return err
			}
			if retry {
				continue
			}
		}
		if once {
			return nil
		}
	}
	return nil
}
