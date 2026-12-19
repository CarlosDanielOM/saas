// Package aiusagebackfill ports ai_usage_backfill.worker.ts: one consumer
// (Valkey lease) syncs channel ledgers from Polar history, one job at a time,
// with a startup sweep and a daily sweep at UTC midnight.
package aiusagebackfill

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/usage"
)

const (
	consumerKey     = "worker:ai-usage-backfill:consumer"
	consumerRetry   = time.Second
	consumerBeat    = 30 * time.Second
	sweepLockKey    = "worker:ai-usage-backfill:daily-sweep"
	releaseDeadline = 5 * time.Second

	reclaimScript = `
local moved = 0
while true do
  local item = redis.call('LPOP', KEYS[1])
  if not item then return moved end
  redis.call('LPUSH', KEYS[2], item)
  moved = moved + 1
end
`
)

var (
	errLeaseLost  = errors.New("AI usage backfill consumer lease lost")
	errInvalidJob = errors.New("invalid AI usage backfill job")
)

type config struct {
	enabled, runOnStart bool
	requestDelayMS      float64
	maxAttempts         float64
	queueWaitSeconds    float64
	sweepLockSeconds    float64
	sync                usage.BackfillConfig
}

func loadConfig(vars core.Vars) config {
	return config{
		enabled:          vars.Get("AI_USAGE_BACKFILL_ENABLED") != "false",
		runOnStart:       vars.Get("AI_USAGE_BACKFILL_RUN_ON_START") != "false",
		requestDelayMS:   max(250, usage.EnvNumber(vars, "AI_USAGE_BACKFILL_REQUEST_DELAY_MS", 1_000)),
		maxAttempts:      max(1, usage.EnvNumber(vars, "AI_USAGE_BACKFILL_MAX_ATTEMPTS", 3)),
		queueWaitSeconds: max(1, usage.EnvNumber(vars, "AI_USAGE_BACKFILL_QUEUE_WAIT_SECONDS", 5)),
		sweepLockSeconds: max(300, usage.EnvNumber(vars, "AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS", 86_400)),
		sync:             usage.LoadBackfillConfig(vars),
	}
}

// timerDelay is setTimeout's delay: NaN, negative and sub-millisecond waits
// become 1 ms.
func timerDelay(ms float64) time.Duration {
	if math.IsNaN(ms) || ms < 1 {
		return time.Millisecond
	}
	if ms > math.MaxInt32 {
		return time.Millisecond
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func (c config) dryRun() string {
	return usage.StringifyJSON(usage.Object{
		{Key: "worker", Value: "ai_usage_backfill"},
		{Key: "message", Value: "Dry run mode - resolved configuration"},
		{Key: "config", Value: usage.Object{
			{Key: "runOnStart", Value: c.runOnStart}, {Key: "requestDelayMs", Value: c.requestDelayMS}, {Key: "maxAttempts", Value: c.maxAttempts},
		}},
	})
}

const disabledLine = `{"worker":"ai_usage_backfill","message":"AI usage backfill worker disabled"}`

// Run is the ai-usage-backfill worker.
func Run(ctx context.Context, env *core.Env) error {
	cfg := loadConfig(env.Vars)
	if !cfg.enabled {
		_, err := fmt.Fprintln(env.Stdout, disabledLine)
		return err
	}
	if env.HasArg("--dry-run") {
		_, err := fmt.Fprintln(env.Stdout, cfg.dryRun())
		return err
	}
	err := run(ctx, env, cfg)
	if err != nil && env.Log != nil {
		env.Log.Error("AI usage backfill worker stopped after a failure", core.Fields{"worker": "ai_usage_backfill", "error": err.Error()})
	}
	return err
}

func run(ctx context.Context, env *core.Env, cfg config) error {
	db, err := env.Mongo.Database(ctx, "AiUsageBackfillWorker")
	if err != nil {
		return err
	}
	client, err := env.Redis.Client(ctx, "AiUsageBackfillWorker")
	if err != nil {
		return err
	}
	ledger := usage.NewLedger(db, client, env.Clock)
	history := usage.NewHistory(env)
	c := &consumer{
		env: env, cfg: cfg, cache: client, once: env.HasArg("--once"),
		lookupUser: func(ctx context.Context, channelID string) (*usage.BillingUser, error) {
			return usage.FindChannelUser(ctx, db, channelID)
		},
		eachUser: func(ctx context.Context, visit func(usage.BillingUser) error) (int, error) {
			return usage.EachBillingUser(ctx, db, visit)
		},
		sync: func(ctx context.Context, job usage.BackfillJob) (usage.BackfillResult, error) {
			return usage.SyncBackfillJob(ctx, job, ledger, history, client, cfg.sync, env.Clock.Now())
		},
	}
	return c.run(ctx)
}

type consumer struct {
	env   *core.Env
	cfg   config
	cache usage.Cache
	once  bool

	lookupUser func(context.Context, string) (*usage.BillingUser, error)
	eachUser   func(context.Context, func(usage.BillingUser) error) (int, error)
	sync       func(context.Context, usage.BackfillJob) (usage.BackfillResult, error)
}

func owner(now time.Time) string { return fmt.Sprintf("%d-%d", os.Getpid(), now.UnixMilli()) }

// run holds the consumer lease for the whole process. Stopping (ctx) ends
// the loop after the job in flight; a lost lease ends it at once, leaving
// the claimed job for the next consumer's reclaim.
func (c *consumer) run(ctx context.Context) (err error) {
	leaseOwner := owner(c.env.Clock.Now())
	for {
		acquired, err := usage.SetNX(ctx, c.cache, consumerKey, leaseOwner, 120)
		if err != nil {
			return err
		}
		if acquired {
			break
		}
		if c.once || ctx.Err() != nil {
			return nil
		}
		if c.env.Clock.Sleep(ctx, consumerRetry) != nil {
			return nil
		}
	}
	work, cancelWork := context.WithCancelCause(context.WithoutCancel(ctx))
	idle, cancelIdle := context.WithCancel(ctx)
	var background sync.WaitGroup
	background.Go(func() {
		for {
			select {
			case <-work.Done():
				return
			case <-c.env.Clock.After(consumerBeat):
				ok, err := usage.RenewLease(work, c.cache, consumerKey, leaseOwner)
				if err != nil || !ok {
					cancelWork(errLeaseLost)
					cancelIdle()
					return
				}
			}
		}
	})
	defer func() {
		cancelIdle()
		cancelWork(nil)
		background.Wait()
		if context.Cause(work) == errLeaseLost {
			err = errLeaseLost
		}
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseDeadline)
		defer cancel()
		if _, releaseErr := usage.ReleaseLock(releaseCtx, c.cache, consumerKey, leaseOwner); err == nil {
			err = releaseErr
		}
	}()
	if err := c.cache.Eval(work, reclaimScript, []string{usage.BackfillProcessingKey, usage.BackfillQueueKey}).Err(); err != nil {
		return err
	}
	if c.once || c.cfg.runOnStart {
		if _, err := c.sweep(work, usage.ReasonStartupSweep); err != nil {
			return err
		}
	}
	if !c.once {
		// Arm the first timer before starting a potentially blocking provider job.
		first := c.env.Clock.After(delayToNextUTCMidnight(c.env.Clock.Now()))
		background.Go(func() { c.dailySweeps(idle, first) })
	}
	for idle.Err() == nil {
		processed, err := c.processOne(work, idle)
		if err != nil {
			return err
		}
		if !processed {
			if c.once {
				break
			}
			_ = c.env.Clock.Sleep(idle, timerDelay(c.cfg.queueWaitSeconds*1000))
		}
	}
	return nil
}

// Like scheduleSweep in the worker, rearm only once the previous sweep
// (including its lock release) finishes, even if it failed or crossed midnight.
func (c *consumer) dailySweeps(ctx context.Context, next <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-next:
		}
		if ctx.Err() != nil {
			return
		}
		_, err := c.sweep(ctx, usage.ReasonDailySweep)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.env.Log.Error("Daily AI usage sweep failed", core.Fields{"worker": "ai_usage_backfill", "error": err.Error()})
		}
		next = c.env.Clock.After(delayToNextUTCMidnight(c.env.Clock.Now()))
	}
}

func delayToNextUTCMidnight(now time.Time) time.Duration {
	now = now.UTC().Truncate(time.Millisecond)
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	return max(time.Second, next.Sub(now))
}

// sweep queues one job per billed Twitch channel, at most once per lock
// period across processes.
func (c *consumer) sweep(ctx context.Context, reason string) (int, error) {
	endPass := core.BeginWorkerPass(c.env)
	sweepOwner := owner(c.env.Clock.Now())
	acquired, err := usage.SetNX(ctx, c.cache, sweepLockKey, sweepOwner, c.cfg.sweepLockSeconds)
	if err != nil || !acquired {
		endPass(0, err)
		return 0, err
	}
	enqueued := 0
	users, err := c.eachUser(ctx, func(user usage.BillingUser) error {
		customerID, _ := user.CustomerID.(string)
		for _, channelID := range user.TwitchChannelIDs() {
			if err := ctx.Err(); err != nil {
				return err
			}
			queued, _, err := usage.EnqueueBackfill(ctx, c.cache, c.env.Vars, c.env.Clock, usage.EnqueueInput{
				ChannelID: channelID, CustomerID: customerID, PlanTier: user.PlanTier, Reason: reason,
			})
			if err != nil {
				return err
			}
			if queued {
				enqueued++
			}
		}
		return nil
	})
	if err == nil {
		c.env.Log.Info("AI usage backfill sweep queued", core.Fields{"worker": "ai_usage_backfill", "reason": reason, "users": users, "jobs": enqueued})
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseDeadline)
	defer cancel()
	if _, releaseErr := usage.ReleaseLock(releaseCtx, c.cache, sweepLockKey, sweepOwner); releaseErr != nil {
		err = releaseErr // a failed release in the finally block replaces the outcome
	}
	if err != nil {
		endPass(0, err)
		return 0, err
	}
	// A sweep is busy when it schedules work. Only processOne completes jobs.
	if enqueued > 0 {
		endPass(-1, nil)
	} else {
		endPass(0, nil)
	}
	return enqueued, nil
}

func userCustomer(user *usage.BillingUser) (string, bool) {
	if user == nil {
		return "", false
	}
	s, ok := user.CustomerID.(string)
	return s, ok
}

// processOne returns false when the queue is empty. Jobs run on work (not
// cancelled by stopping); pacing sleeps on idle.
func (c *consumer) processOne(work, idle context.Context) (bool, error) {
	endPass := core.BeginWorkerPass(c.env)
	raw, ok, err := usage.ClaimJob(work, c.cache, usage.BackfillsQueue, c.env.Clock.Now())
	if err != nil {
		endPass(0, err)
		return false, err
	}
	if !ok || raw == "" {
		endPass(0, nil)
		return false, nil
	}
	job, valid := usage.ParseBackfillJob(raw)
	if !valid {
		endItem := core.BeginWorkerItem(c.env, time.Time{})
		outcome, err := usage.FailJob(work, c.cache, usage.BackfillsQueue, raw, true, c.cfg.maxAttempts)
		if err != nil {
			endItem(err)
			endPass(0, err)
			return false, err
		}
		if outcome == usage.FailDead {
			core.WorkerDeadAdded(c.env, 1)
		}
		endItem(errInvalidJob)
		endPass(0, errInvalidJob)
		c.env.Log.Warn("Invalid backfill job moved to dead-letter queue", core.Fields{"worker": "ai_usage_backfill"})
		return true, nil
	}
	queuedAt, _ := time.Parse(time.RFC3339Nano, job.RequestedAt)
	endItem := core.BeginWorkerItem(c.env, queuedAt)
	skipped := false
	cause := c.handleOrSkip(work, raw, job, &skipped)
	if cause != nil {
		if work.Err() != nil {
			endItem(errLeaseLost)
			endPass(0, errLeaseLost)
			return false, errLeaseLost
		}
		outcome, err := usage.FailJob(work, c.cache, usage.BackfillsQueue, raw, false, c.cfg.maxAttempts)
		if err != nil {
			endItem(err)
			endPass(0, err)
			return false, err
		}
		message := "AI usage backfill requeued after failure"
		if outcome == usage.FailRequeued {
			core.WorkerRetry(c.env)
		}
		if outcome == usage.FailDead {
			core.WorkerDeadAdded(c.env, 1)
			if _, err := usage.ReleaseLock(work, c.cache, job.DedupeKey, job.ID); err != nil {
				endItem(err)
				endPass(0, err)
				return false, err
			}
			message = "AI usage backfill exhausted retries"
		}
		endItem(cause)
		endPass(0, cause)
		c.env.Log.Error(message, core.Fields{"worker": "ai_usage_backfill", "channelID": job.ChannelID, "error": cause.Error()})
	} else {
		endItem(nil)
		endPass(1, nil)
	}
	if skipped {
		return true, nil
	}
	_ = c.env.Clock.Sleep(idle, timerDelay(c.cfg.requestDelayMS))
	return true, nil
}

// handleOrSkip marks the owner-change path, which returns without pacing.
func (c *consumer) handleOrSkip(ctx context.Context, raw string, job usage.BackfillJob, skipped *bool) error {
	user, err := c.lookupUser(ctx, job.ChannelID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if customerID, _ := userCustomer(user); user == nil || customerID != job.CustomerID {
		if err := usage.CompleteJob(ctx, c.cache, usage.BackfillsQueue, raw); err != nil {
			return err
		}
		if _, err := usage.ReleaseLock(ctx, c.cache, job.DedupeKey, job.ID); err != nil {
			return err
		}
		*skipped = true
		return nil
	}
	return c.syncJob(ctx, raw, job, user)
}

func (c *consumer) syncJob(ctx context.Context, raw string, job usage.BackfillJob, user *usage.BillingUser) error {
	job.PlanTier = usage.TierFree
	if tier, ok := user.PlanTier.(string); ok && tier != "" {
		job.PlanTier = tier
	}
	result, err := c.sync(ctx, job)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := usage.CompleteJob(ctx, c.cache, usage.BackfillsQueue, raw); err != nil {
		return err
	}
	if _, err := usage.ReleaseLock(ctx, c.cache, job.DedupeKey, job.ID); err != nil {
		return err
	}
	fields := result.Fields()
	fields["worker"], fields["jobID"], fields["reason"] = "ai_usage_backfill", job.ID, job.Reason
	c.env.Log.Info("AI usage ledger sync completed", fields)
	return nil
}
