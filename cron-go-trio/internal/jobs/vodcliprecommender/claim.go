package vodcliprecommender

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/clips"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/queue"
)

var (
	errClipDead  = errors.New("clip job moved to dead letter")
	errClipRetry = errors.New("clip job retried")
)

func (w *worker) receive(ctx context.Context, raw string) (bool, error) {
	job, ok := queue.Parse(raw, w.env.Clock.Now, doc.NewUUID)
	if !ok || job.Job != queue.ClipAnalysisJob {
		payload := raw
		if ok {
			payload = queue.Serialize(job)
		}
		moved, err := w.transport.DeadLetter(ctx, raw, payload)
		if err == nil && moved {
			core.WorkerDeadAdded(w.env, 1)
		}
		return false, err
	}
	result, err := w.q.Claim(ctx, job, queue.ClipQueueKey, w.lease.Owner)
	if err != nil {
		// Before a claim, keep the hint. A lost claim response is resolved by
		// Mongo on redelivery, never by blindly executing the physical payload.
		if e := w.transport.ReturnUnclaimed(ctx, raw); e != nil {
			return false, e
		}
		w.env.Log.Error("Clip durable claim failed. Transport requeued.", nil)
		return true, w.env.Clock.Sleep(ctx, time.Second)
	}
	if result.Status != queue.Claimed {
		return false, w.transport.Finish(ctx, raw, nil)
	}
	return false, w.process(ctx, raw, result.Claim, result.Job)
}

func (w *worker) process(ctx context.Context, raw string, claim queue.Claim, j queue.Job) error {
	renewal := queue.StartRenewal(ctx, w.env.Clock, time.Minute, func(ctx context.Context) (bool, error) {
		ok, err := w.q.Renew(ctx, claim)
		if err != nil && ctx.Err() != nil {
			// Interrupted I/O is inconclusive. Finish checks ownership afresh.
			return true, nil
		}
		if !ok || err != nil {
			w.stop(queue.ErrClaimLost)
		}
		return ok, err
	})
	defer renewal.Stop()
	active := func(ctx context.Context) error {
		if err := w.active(ctx); err != nil {
			return err
		}
		ok, err := w.q.Active(ctx, claim)
		if err != nil || !ok {
			w.stop(queue.ErrClaimLost)
			return queue.ErrClaimLost
		}
		return ctx.Err()
	}
	now := w.env.Clock.Now()
	requested, valid := j.RequestedTime()
	var decision clips.Disposition
	var workflowErr error
	var endItem func(error)
	switch {
	case !valid || now.Unix()-requested.Unix() > int64(w.maxAge) || j.Channel() == "":
		decision = clips.Dead
	case j.NotBeforeUnix() > float64(now.Unix()):
		decision = clips.Retry
	default:
		endItem = core.BeginWorkerItem(w.env, queue.DueAt(j, requested))
		decision, workflowErr = w.service.Process(ctx, j, active)
		if workflowErr == nil && decision == clips.Retry {
			failure := queue.FailureDisposition(j, int64(w.attempts))
			j = failure.Job
			if !failure.Requeue {
				decision = clips.Dead
			}
		}
	}
	// Join before the final ownership check and CAS. A concurrent renewal
	// must never see a successful transition as a lost claim.
	renewal.Stop()
	finishErr := w.transport.Finish(ctx, raw, func(receipt context.Context) error {
		if renewal.Lost() {
			return queue.ErrClaimLost
		}
		if err := active(receipt); err != nil {
			return err
		}
		switch {
		case workflowErr != nil || ctx.Err() != nil:
			w.env.Log.Error("Clip job outcome uncertain", core.Fields{"jobID": j.ID})
			return queue.RequireClaim(w.q.Uncertain(receipt, claim, "Clip job outcome uncertain"))
		case decision == clips.Dead:
			if err := queue.RequireClaim(w.q.Dead(receipt, claim, "Clip job failed or expired")); err != nil {
				return err
			}
			core.WorkerDeadAdded(w.env, 1)
			if err := w.transport.MirrorDeadLetter(receipt, queue.Serialize(j)); err != nil {
				w.env.Log.Warn("Clip dead-letter mirror failed", nil)
			}
			w.env.Log.Warn("Clip job moved to dead letter", core.Fields{"jobID": j.ID})
			return nil
		case decision == clips.Retry:
			due := queue.DueAt(j, w.env.Clock.Now().Add(w.delay))
			return queue.RequireClaim(w.q.Retry(receipt, claim, j, due))
		default:
			return queue.RequireClaim(w.q.Complete(receipt, claim))
		}
	})
	if endItem != nil {
		switch {
		case finishErr != nil:
			endItem(finishErr)
		case workflowErr != nil:
			endItem(workflowErr)
		case ctx.Err() != nil:
			endItem(ctx.Err())
		case decision == clips.Dead:
			endItem(errClipDead)
		case decision == clips.Retry:
			core.WorkerRetry(w.env)
			endItem(errClipRetry)
		default:
			endItem(nil)
		}
	}
	return finishErr
}
