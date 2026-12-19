package streammemory

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/memory"
	"dimacron/internal/queue"
)

var (
	errWorkflowInterrupted = errors.New("stream memory workflow interrupted")
	errWorkflowUncertain   = errors.New("stream memory workflow uncertain")
	errWorkflowFailed      = errors.New("stream memory workflow failed")
	errWorkflowDead        = errors.New("stream memory workflow dead")
)

func jobDue(job queue.Job) time.Time {
	if requested, ok := job.RequestedTime(); ok {
		return queue.DueAt(job, requested)
	}
	if nb := job.NotBeforeUnix(); nb > 0 {
		return time.Unix(int64(nb), 0).UTC()
	}
	return time.Time{}
}

type durable interface {
	Claim(context.Context, queue.Job, string, string) (queue.ClaimResult, error)
	Active(context.Context, queue.Claim) (bool, error)
	Renew(context.Context, queue.Claim) (bool, error)
	Complete(context.Context, queue.Claim) (bool, error)
	Uncertain(context.Context, queue.Claim, string) (bool, error)
	Dead(context.Context, queue.Claim, string) (bool, error)
	Retry(context.Context, queue.Claim, queue.Job, time.Time) (bool, error)
	Recover(context.Context, string, int) (queue.RecoverResult, error)
}

type lock interface {
	Acquire(context.Context) (bool, error)
	Extend(context.Context) (bool, error)
	Release(context.Context) (bool, error)
}

type consumer struct {
	env          *core.Env
	config       config
	owner        string
	lease        lock
	channelLock  func(key, owner string, ttl time.Duration) lock
	transport    *queue.Transport
	intents      durable
	workflow     func(context.Context, memory.Input) (memory.Result, error)
	nextRecovery time.Time
}

func source(name string) string {
	switch name {
	case queue.StreamMemorySummaryJob:
		return memory.Offline
	case queue.StreamMemoryWeeklyJob:
		return memory.Weekly
	case queue.StreamMemoryMonthlyJob:
		return memory.Monthly
	default:
		return ""
	}
}

// Claim adoption is complete. Only a confirmed, token-fenced write may
// consume this delivery. Never try another write after an ambiguous reply.
func (c *consumer) process(work context.Context, raw string, r queue.ClaimResult) error {
	job, claim := r.Job, r.Claim
	ch := job.Channel()
	finish := func(record func(context.Context) error) error {
		return c.transport.Finish(work, raw, func(ctx context.Context) error {
			if err := queue.RequireLease(c.lease.Extend(ctx)); err != nil {
				return err
			}
			return record(ctx)
		})
	}
	if ch == "" {
		return finish(func(ctx context.Context) error {
			if err := queue.RequireClaim(c.intents.Dead(ctx, claim, "Missing channel ID")); err != nil {
				return err
			}
			core.WorkerDeadAdded(c.env, 1)
			return nil
		})
	}
	now := c.env.Clock.Now()
	if due := queue.DueAt(job, now); due.After(now) {
		return finish(func(ctx context.Context) error {
			return queue.RequireClaim(c.intents.Retry(ctx, claim, job, due))
		})
	}
	channel := c.channelLock(c.config.channelPrefix+":"+ch, c.owner+":"+claim.Token, c.config.channelTTL)
	held, err := channel.Acquire(work)
	if err != nil || !held {
		finishErr := finish(func(ctx context.Context) error {
			if err != nil {
				return queue.RequireClaim(c.intents.Uncertain(ctx, claim, "Stream memory channel lock failed"))
			}
			return queue.RequireClaim(c.intents.Retry(ctx, claim, job, c.env.Clock.Now().Add(c.config.requeue)))
		})
		if finishErr == nil && err == nil {
			core.WorkerRetry(c.env)
		}
		return finishErr
	}
	defer release(channel)

	// The shortest configured channel TTL is one minute. Renew all three
	// fences together, well before even that lease could expire.
	interval := min(time.Minute, c.config.lockTTL/3, c.config.channelTTL/3)
	heartbeat := queue.StartRenewal(work, c.env.Clock, interval, func(ctx context.Context) (bool, error) {
		if ok, err := c.lease.Extend(ctx); !ok || err != nil {
			return false, err
		}
		if ok, err := channel.Extend(ctx); !ok || err != nil {
			return false, err
		}
		return c.intents.Renew(ctx, claim)
	})
	defer heartbeat.Stop()
	active := func(ctx context.Context) error {
		if heartbeat.Lost() || ctx.Err() != nil {
			return queue.ErrClaimLost
		}
		if err := queue.RequireLease(c.lease.Extend(ctx)); err != nil {
			return err
		}
		if err := queue.RequireClaim(c.intents.Active(ctx, claim)); err != nil {
			return err
		}
		return queue.RequireClaim(channel.Extend(ctx))
	}
	in := memory.Input{ChannelID: ch, SessionID: doc.Trimmed(job.Data, "sessionID"), StreamID: doc.Trimmed(job.Data, "streamID"), Source: source(job.Job), Reason: doc.Trimmed(job.Data, "reason"), Active: active}
	endItem := core.BeginWorkerItem(c.env, jobDue(job))
	started := c.env.Clock.Now()
	var result memory.Result
	workflowErr := active(work)
	if workflowErr == nil {
		result, workflowErr = c.workflow(work, in)
	}
	heartbeat.Stop()
	interrupted := workflowErr != nil || work.Err() != nil || heartbeat.Lost()
	var itemErr error
	retried := false
	err = finish(func(ctx context.Context) error {
		if err := queue.RequireClaim(c.intents.Active(ctx, claim)); err != nil {
			return err
		}
		if !interrupted {
			held, err := channel.Extend(ctx)
			interrupted = err != nil || !held
		}
		if interrupted {
			itemErr = workflowErr
			if itemErr == nil {
				itemErr = errWorkflowInterrupted
			}
			c.env.Log.Error("Stream memory job outcome uncertain", nil)
			return queue.RequireClaim(c.intents.Uncertain(ctx, claim, "Stream memory workflow interrupted"))
		}
		switch {
		case result.Uncertain:
			itemErr = errWorkflowUncertain
			return queue.RequireClaim(c.intents.Uncertain(ctx, claim, result.Message))
		case !result.Failed:
			return queue.RequireClaim(c.intents.Complete(ctx, claim))
		case queue.Attempt(job) < c.config.attempts:
			retried = true
			itemErr = errWorkflowFailed
			return queue.RequireClaim(c.intents.Retry(ctx, claim, queue.WithNextAttempt(job), c.env.Clock.Now().Add(c.config.requeue)))
		default:
			itemErr = errWorkflowDead
			if err := queue.RequireClaim(c.intents.Dead(ctx, claim, result.Message)); err != nil {
				return err
			}
			core.WorkerDeadAdded(c.env, 1)
			if err := c.transport.MirrorDeadLetter(ctx, queue.Serialize(job)); err != nil {
				c.env.Log.Warn("Memory dead-letter mirror failed", nil)
			}
			return nil
		}
	})
	if err != nil {
		endItem(err)
	} else {
		if retried {
			core.WorkerRetry(c.env)
		}
		endItem(itemErr)
	}
	// Best-effort metrics must not consume the receipt budget.
	if work.Err() == nil {
		if len(result.Actions) > 0 {
			c.actionMetrics(work, in, result.Actions)
		}
		if err == nil && !interrupted {
			c.jobMetrics(work, in, job.Job, result, c.env.Clock.Now().Sub(started))
		}
	}
	return err
}

func (c *consumer) recover(ctx context.Context) error {
	if c.env.Clock.Now().Before(c.nextRecovery) {
		return nil
	}
	const limit = 100
	moved, err := c.transport.RecoverInterrupted(ctx, limit)
	if err != nil {
		return err
	}
	result, err := c.intents.Recover(ctx, queue.StreamMemoryQueueKey, limit)
	if err != nil {
		return err
	}
	c.nextRecovery = time.Time{}
	if moved < limit && !result.Full(limit) {
		c.nextRecovery = c.env.Clock.Now().Add(30 * time.Second)
	}
	return nil
}

func (c *consumer) pass(stop, work context.Context) error {
	if err := queue.RequireLease(c.lease.Extend(stop)); err != nil {
		return err
	}
	if err := c.recover(stop); err != nil {
		return err
	}
	raw, ok, err := c.transport.TakeWhileRunning(stop, work, queue.Left, queue.Right, c.config.block)
	if err != nil || !ok {
		return err
	}
	physical, valid := queue.Parse(raw, c.env.Clock.Now, doc.NewUUID)
	if !valid {
		c.env.Log.Warn("Discarding invalid stream memory payload", nil)
		_, err = c.transport.Acknowledge(work, raw)
		return err
	}
	if source(physical.Job) == "" {
		moved, err := c.transport.DeadLetter(work, raw, queue.Serialize(physical))
		if err == nil && moved {
			core.WorkerDeadAdded(c.env, 1)
		}
		return err
	}
	r, err := c.intents.Claim(work, physical, queue.StreamMemoryQueueKey, c.owner)
	if err != nil {
		// Before adoption Redis may hold the only copy of a legacy job.
		requeueErr := c.transport.ReturnUnclaimed(work, raw)
		return errors.Join(err, requeueErr)
	}
	if r.Status != queue.Claimed {
		return c.transport.Finish(work, raw, nil)
	}
	return c.process(work, raw, r)
}

func (c *consumer) loop(stop, work context.Context) error {
	for stop.Err() == nil {
		err := c.pass(stop, work)
		if errors.Is(err, queue.ErrLeaseLost) {
			return nil
		}
		if err != nil && stop.Err() == nil {
			c.env.Log.Error("Stream memory queue consumer error", nil)
			if err := c.env.Clock.Sleep(stop, time.Second); err != nil && stop.Err() == nil {
				return err
			}
		}
	}
	return nil
}
