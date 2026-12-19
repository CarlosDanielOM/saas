// Package followledger runs the independent Redis consumer and UTC sweep.
package followledger

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/ledger"
	"dimacron/internal/queue"
	"dimacron/internal/twitch"
)

var (
	errSyncFailed   = errors.New("follow-ledger channel sync failed")
	errDailyPartial = errors.New("daily follow-ledger sync had channel failures")
)

type runner struct {
	config
	env         *core.Env
	q           *queue.Queue
	jobs        *queue.Transport
	channels    func(context.Context) ([]string, error)
	syncChannel func(context.Context, string) ledger.Result
}

func Run(ctx context.Context, env *core.Env) error {
	cfg := configure(env)
	if env.HasArg("--dry-run") {
		return cfg.dryRun(env)
	}
	if _, err := env.Redis.Client(ctx, caller); err != nil {
		return err
	}
	db, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return err
	}
	api := twitch.New(env).WithCaller(caller)
	client := ledger.New(db, api, env.Clock, cfg.batch, cfg.requestDelay)
	q := queue.FromEnv(env, caller)
	r := runner{config: cfg, env: env, q: q, jobs: q.Transport(queue.JobsQueueKey, "", queue.JobsDeadLetterKey, nil),
		channels: func(ctx context.Context) ([]string, error) {
			// The cache warm-up is best effort. Mongo determines eligibility.
			_, _ = api.SyncAccountsFromDB(ctx)
			return ledger.EligibleIDs(ctx, db)
		}, syncChannel: client.Sync}
	env.Log.Info("Follow-ledger worker initialized", core.Fields{"worker": worker, "mode": cfg.mode(), "runOnStart": cfg.start, "requestDelayMs": cfg.requestDelay.Milliseconds(), "writeBatchSize": cfg.batch, "queueBlockTimeoutSeconds": cfg.block.Seconds(), "channelLockSeconds": cfg.channelTTL.Seconds()})
	return r.run(ctx)
}

func (r *runner) run(ctx context.Context) error {
	if r.once {
		return r.daily(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); r.consume(ctx) }()
	defer func() { cancel(); <-done }()
	for runNow := r.start; ctx.Err() == nil; runNow = true {
		if runNow {
			if err := r.daily(ctx); err != nil && ctx.Err() == nil {
				r.env.Log.Error("Unexpected error during daily follow-ledger sync", core.Fields{"worker": worker})
			}
		} else {
			r.env.Log.Info("Run-on-start is disabled. Worker will process queued jobs and wait for 00:00 UTC sweep.", core.Fields{"worker": worker})
		}
		now := r.env.Clock.Now().UTC()
		next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		r.env.Log.Info("Scheduled next daily follow-ledger sync", core.Fields{"worker": worker, "delayMs": next.Sub(now).Milliseconds(), "nextRunAtUtc": doc.ISOTime(next)})
		if err := r.env.Clock.Sleep(ctx, next.Sub(now)); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	return nil
}

// Keep long scans fenced even on channels with more pages than the original
// TTL allows. Cancel both scans on loss and never delete a successor's lock.
func (r *runner) locked(ctx context.Context, l *queue.Lock, work func(context.Context) error) (acquired bool, err error) {
	ok, err := l.Acquire(ctx)
	if err != nil || !ok {
		return ok, err
	}
	run, cancel := context.WithCancel(ctx)
	renew := queue.StartRenewal(run, r.env.Clock, l.TTL/3, func(ctx context.Context) (bool, error) {
		ok, err := l.Extend(ctx)
		if !ok || err != nil {
			cancel()
		}
		return ok, err
	})
	defer func() {
		renew.Stop()
		cancel()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		released, releaseErr := l.Release(cleanup)
		if renew.Lost() || (!released && releaseErr == nil) {
			err = queue.ErrLeaseLost
		} else if releaseErr != nil {
			err = releaseErr
		}
	}()
	return true, work(run)
}

func (r *runner) channelLock(id, reason string) *queue.Lock {
	owner, _ := doc.MarshalString(struct {
		Reason string `json:"reason"`
		At     string `json:"at"`
	}{reason, doc.ISOTime(r.env.Clock.Now())})
	return r.q.Lock(channelPrefix+":"+doc.TrimSpace(id), owner, r.channelTTL)
}

func (r *runner) sync(ctx context.Context, id string, queued bool) bool {
	result := r.syncChannel(ctx, id)
	fields := core.Fields{"worker": worker, "channelID": id, "totalFromApi": result.TotalFromAPI, "requests": result.Requests, "pages": result.Pages, "activeUpserts": result.ActiveUpserts, "endedCount": result.EndedCount}
	prefix := "Channel follow-ledger sync"
	if queued {
		prefix = "Queued follow-ledger sync job"
	}
	if result.Error {
		r.env.Log.Warn(prefix+" failed", fields)
	} else {
		r.env.Log.Info(prefix+" completed", fields)
	}
	return result.Error
}

func (r *runner) daily(ctx context.Context) error {
	endPass := core.BeginWorkerPass(r.env)
	processed, failed := 0, 0
	lock := r.q.Lock(dailyKey, strconv.FormatInt(r.env.Clock.Now().UnixMilli(), 10), r.dailyTTL)
	ok, err := r.locked(ctx, lock, func(ctx context.Context) error {
		start := r.env.Clock.Now()
		ids, err := r.channels(ctx)
		if err != nil {
			return err
		}
		r.env.Log.Info("Starting daily follow-ledger sync queue", core.Fields{"worker": worker, "channels": len(ids), "requestDelayMs": r.requestDelay.Milliseconds(), "writeBatchSize": r.batch})
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			acquired, err := r.locked(ctx, r.channelLock(id, "daily_utc_sweep"), func(ctx context.Context) error {
				endItem := core.BeginWorkerItem(r.env, time.Time{})
				if r.sync(ctx, id, false) {
					failed++
					endItem(errSyncFailed)
				} else {
					endItem(ctx.Err())
				}
				processed++
				return ctx.Err()
			})
			if err != nil {
				return err
			}
			if !acquired {
				r.env.Log.Warn("Skipping daily follow-ledger sync because channel lock is busy", core.Fields{"worker": worker, "channelID": id})
			}
		}
		r.env.Log.Info("Daily follow-ledger sync queue finished", core.Fields{"worker": worker, "channels": len(ids), "processed": processed, "failed": failed, "durationMs": r.env.Clock.Now().Sub(start).Milliseconds()})
		return nil
	})
	if !ok && err == nil {
		r.env.Log.Warn("Daily follow-ledger sync already running. Skipping duplicate run.", core.Fields{"worker": worker})
	}
	switch {
	case err != nil:
		endPass(0, err)
	case failed > 0:
		endPass(0, errDailyPartial)
	default:
		endPass(processed, nil)
	}
	return err
}

func (r *runner) consume(ctx context.Context) {
	for ctx.Err() == nil {
		raw, ok, err := r.jobs.Pop(ctx, r.block)
		if err == nil && ok {
			err = r.handle(ctx, raw)
		}
		if err != nil && ctx.Err() == nil {
			r.env.Log.Error("Queue consumer loop error", core.Fields{"worker": worker})
			if r.env.Clock.Sleep(ctx, time.Second) != nil {
				return
			}
		}
	}
}

func (r *runner) handle(ctx context.Context, raw string) error {
	job, ok := queue.Parse(raw, r.env.Clock.Now, doc.NewUUID)
	if !ok {
		r.env.Log.Warn("Discarding invalid cron queue payload", core.Fields{"worker": worker})
		return nil
	}
	if job.Job != queue.FollowLedgerJob {
		if err := r.jobs.MirrorDeadLetter(ctx, queue.Serialize(job)); err != nil {
			return err
		}
		core.WorkerDeadAdded(r.env, 1)
		r.env.Log.Info("Moved unsupported cron job to dead-letter queue", core.Fields{"worker": worker})
		return r.q.ClearDedupe(ctx, job.DedupeKey)
	}
	id := cmp.Or(job.ChannelID, job.AccountID, job.UserID, doc.Trimmed(job.Data, "channelID"))
	if id == "" {
		r.env.Log.Warn("Discarding follow-ledger cron job without channel ID", core.Fields{"worker": worker})
		return r.q.ClearDedupe(ctx, job.DedupeKey)
	}
	reason := cmp.Or(doc.String(job.Data, "reason"), "queued_request")
	queuedAt, _ := job.RequestedTime()
	acquired, err := r.locked(ctx, r.channelLock(id, "queue:"+reason), func(ctx context.Context) error {
		endItem := core.BeginWorkerItem(r.env, queuedAt)
		r.env.Log.Info("Processing queued follow-ledger sync job", core.Fields{"worker": worker, "channelID": id})
		if r.sync(ctx, id, true) {
			endItem(errSyncFailed)
		} else {
			endItem(ctx.Err())
		}
		return ctx.Err()
	})
	// BLPOP has no processing list. Restore an interrupted delivery just like a
	// busy channel, retaining the producer's dedupe key until it actually runs.
	if !acquired || err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		if pushErr := r.jobs.PushBack(cleanup, queue.Serialize(job)); pushErr != nil {
			return errors.Join(err, pushErr)
		}
		core.WorkerRetry(r.env)
		if err != nil {
			return err
		}
		return r.env.Clock.Sleep(ctx, 1500*time.Millisecond)
	}
	return r.q.ClearDedupe(ctx, job.DedupeKey)
}
