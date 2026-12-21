package domain

import (
	"context"
	"errors"
	"sync"
	"time"

	"dimacron/internal/core"
	docutil "dimacron/internal/doc"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	errDeliveryRetry = errors.New("domain event delivery retry")
	errDeliveryDead  = errors.New("domain event delivery dead-lettered")
)

type Lease struct {
	EventKey string `json:"eventKey"`
	Token    string `json:"leaseToken"`
	Until    int64  `json:"lockedUntil"`
}

// Runtime belongs to a single supervised consumer. Lost must immediately
// terminate that process: cancellation cannot recall an in-flight effect.
type Runtime interface {
	Report(kind string, lease *Lease)
	Lost(error)
}

func available(id bson.ObjectID, now time.Time) bson.M {
	return bson.M{"_id": id, "status": bson.M{"$in": bson.A{"pending", "processing", "retry"}},
		"$and": bson.A{bson.M{"$or": shared.DueOrUnset("lockedUntil", now)}, bson.M{"$or": shared.DueOrUnset("nextAttemptAt", now)}}}
}
func fence(id bson.ObjectID, token string, now time.Time) bson.M {
	return bson.M{"_id": id, "status": "processing", "leaseToken": token, "lockedUntil": bson.M{"$gt": now}}
}

// guard is the precondition of a delivery write. The legacy store sends it to
// Mongo as a filter. The queue checks it against its snapshot, and the write
// then only applies if that is still the stored state.
type guard struct {
	id    bson.ObjectID
	now   time.Time
	token string // a live lease. Without it, the delivery must be available.
	below int    // attempts still allowed
	spent int    // attempts used up
	exact *delivery
}

func (g guard) filter() bson.M {
	if g.token != "" {
		return fence(g.id, g.token, g.now)
	}
	f := available(g.id, g.now)
	if g.below > 0 {
		f["attempts"] = bson.M{"$lt": g.below}
	}
	if g.spent > 0 {
		f["attempts"] = bson.M{"$gte": g.spent}
	}
	if g.exact != nil {
		f["status"], f["leaseToken"] = g.exact.Status, g.exact.Token
	}
	return f
}

// The cutoff stays at the time of the decision, even if a deadline has passed
// since. A lease must also still be live when the write is sent.
func (g guard) allows(d delivery, now time.Time) bool {
	if g.id != d.ID {
		return false
	}
	if g.token != "" {
		return d.Status == "processing" && d.Token != nil && *d.Token == g.token &&
			d.LockedUntil.After(g.now) && d.LockedUntil.After(now)
	}
	if !oneOf(d.Status, "pending", "processing", "retry") || d.LockedUntil.After(g.now) || d.NextAttempt.After(g.now) ||
		g.below > 0 && d.Attempts >= g.below || g.spent > 0 && d.Attempts < g.spent {
		return false
	}
	if g.exact == nil {
		return true
	}
	a, b := g.exact.Token, d.Token
	return g.exact.Status == d.Status && (a == nil && b == nil || a != nil && b != nil && *a == *b)
}

func (s *Store) update(ctx context.Context, g guard, set bson.M, refund bool) (bool, error) {
	inc := 0
	if refund {
		inc = -1
	}
	var ok bool
	var err error
	if s.queue != nil {
		ok, err = s.queue.mutate(ctx, g, set, inc, s.env.Clock.Now())
	} else {
		update := bson.M{"$set": set}
		if refund {
			update["$inc"] = bson.M{"attempts": inc}
		}
		var result *mongo.UpdateResult
		result, err = s.deliveries.UpdateOne(ctx, g.filter(), update)
		ok = err == nil && result != nil && result.ModifiedCount > 0
	}
	if ok && str(set["status"]) == "dead" {
		core.WorkerDeadAdded(s.env, 1)
	}
	return ok, err
}

func (s *Store) lease(d delivery, now time.Time) (guard, bson.M) {
	first := now
	if d.FirstAttempt != nil {
		first = *d.FirstAttempt
	}
	return guard{id: d.ID, now: now, below: s.MaxAttempts}, bson.M{"status": "processing", "lockedUntil": now.Add(s.Lease),
		"leaseToken": docutil.NewUUID(), "nextAttemptAt": nil, "firstAttemptAt": first, "updatedAt": now}
}

func (s *Store) claim(ctx context.Context, d delivery, now time.Time) (delivery, error) {
	if s.queue != nil {
		return s.claimQueued(ctx, d, now)
	}
	g, set := s.lease(d, now)
	update := bson.M{"$set": set, "$inc": bson.M{"attempts": 1}}
	var claimed delivery
	err := s.deliveries.FindOneAndUpdate(ctx, g.filter(), update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&claimed)
	return claimed, err
}

func (s *Store) process(stop context.Context, def Definition, rt Runtime, e Event) (string, error) {
	if stop.Err() != nil {
		s.release(stop)
		return "deferred", nil
	}
	rt.Report("beforeClaim", nil)
	defer rt.Report("finished", nil)
	ctx := context.WithoutCancel(stop)
	d, err := s.ensure(ctx, def.ID, e)
	if err != nil {
		return "", err
	}
	if oneOf(d.Status, "succeeded", "dead", "skipped") {
		return "already-complete", nil
	}
	now := s.env.Clock.Now()
	status, reason := def.policy(e, now)
	// A delivery claimed with the previous completion passed these checks a
	// moment ago. The checks that follow every claim still apply to it.
	held := claimedAhead(ctx)
	if !held && (status != "" || d.Attempts >= s.MaxAttempts) {
		g := guard{id: d.ID, now: now}
		var set bson.M
		if status != "" {
			set = policyResult(status, reason, now, nil)
		} else {
			status = "dead"
			g.spent = s.MaxAttempts
			set = deadResult("interrupted", "Attempt limit exhausted after interrupted execution", now)
		}
		ok, err := s.update(ctx, g, set, false)
		if !ok {
			return "deferred", err
		}
		return status, nil
	}
	if stop.Err() != nil || !held && d.Status == "processing" && d.LockedUntil.After(now) {
		s.release(stop)
		return "deferred", nil
	}
	if !held && d.Status == "retry" && d.NextAttempt.After(now) {
		return "retry-scheduled", nil
	}
	claimed, err := s.claim(ctx, d, now)
	if errors.Is(err, mongo.ErrNoDocuments) {
		if d.Status == "retry" {
			return "retry-scheduled", nil
		}
		return "deferred", nil
	}
	if err != nil {
		return "", err
	}
	if claimed.Token == nil || *claimed.Token == "" {
		return "", errors.New("missing lease token on claim")
	}
	lease := Lease{EventKey: e.EventKey, Token: *claimed.Token, Until: claimed.LockedUntil.UnixMilli()}
	started := s.env.Clock.Now()
	if err = checkLease(rt, lease, started); err != nil {
		return "", err
	}
	rt.Report("claimed", &lease)
	if stop.Err() != nil {
		s.release(stop)
		return "deferred", nil
	}
	now = s.env.Clock.Now()
	if err = checkLease(rt, lease, now); err != nil {
		return "", err
	}
	var due time.Time
	switch {
	case d.Status == "retry" && !d.NextAttempt.IsZero():
		due = d.NextAttempt
	case d.Status == "processing" && !d.LockedUntil.IsZero():
		due = d.LockedUntil
	default:
		due = e.JournaledAt
	}
	endItem := core.BeginWorkerItem(s.env, due)
	var itemErr error
	defer func() { endItem(itemErr) }()

	var set bson.M
	var handlerErr error
	var successDuration int64
	refund := false
	if status, reason = def.policy(e, now); status != "" {
		set = policyResult(status, reason, now, elapsed(started, now))
		refund = true
	} else {
		var finish func(error)
		handlerErr = Validate(e)
		if handlerErr == nil {
			queued := e.JournaledAt
			if def.ID == "stream-analytics-v1" && e.Type == "channel.follow.received" {
				queued = due // Exclude the scheduled grace period from queue latency.
			}
			var handlerCtx context.Context
			handlerCtx, finish = core.BeginQueue(ctx, s.env, def.ID, e.ChannelID, queued, core.Fields(doc(e.Metadata["observability"])))
			handlerErr, err = s.execute(handlerCtx, rt, def, e, claimed.ID, &lease)
			if err != nil {
				finish(err)
				itemErr = err
				return "", err
			}
		}
		now = s.env.Clock.Now()
		if handlerErr == nil && s.queue != nil {
			status = "succeeded"
			successDuration = elapsed(started, now)
		} else {
			set, refund = outcome(e, handlerErr, claimed.Attempts, s.MaxAttempts, now, elapsed(started, now))
			status = str(set["status"])
		}
		if finish != nil {
			switch {
			case status == "retry" && set["lastErrorCode"] == "":
				finish(core.ErrQueueDeferred)
			case status == "skipped" && set["lastErrorCode"] == "":
				finish(nil)
			default:
				finish(handlerErr)
			}
		}
	}
	completedAt := now
	now = s.env.Clock.Now()
	if err = checkLease(rt, lease, now); err != nil {
		itemErr = err
		return "", err
	}
	write, cancel := finishWrite(stop)
	defer cancel()
	g := guard{id: claimed.ID, now: now, token: lease.Token}
	var ok bool
	if status == "succeeded" && s.queue != nil {
		item, readErr := currentItem(write)
		if readErr != nil {
			err = readErr
		} else {
			ok, err = s.queue.commit(write, item, g, item.succeeded(completedAt, successDuration), s.env.Clock.Now())
		}
	} else {
		ok, err = s.update(write, g, set, refund)
	}
	if err != nil && status == "succeeded" {
		// If the completion response was lost, the same fence makes this
		// failure write a no-op on an already completed receipt.
		now = s.env.Clock.Now()
		if lost := checkLease(rt, lease, now); lost != nil {
			itemErr = lost
			return "", lost
		}
		set, refund = outcome(e, errors.New("domain event completion write failed"), claimed.Attempts, s.MaxAttempts, now, elapsed(started, now))
		status = str(set["status"])
		ok, err = s.update(write, guard{id: claimed.ID, now: now, token: lease.Token}, set, refund)
	}
	if err != nil {
		itemErr = err
		return "", err
	}
	if !ok {
		err = errors.New("domain event completion lost ownership")
		itemErr = err
		rt.Lost(err)
		return "", err
	}
	switch status {
	case "retry":
		// A scheduled session check uses the durable retry queue without
		// recording a handler failure or consuming the retry budget.
		if refund && set["lastErrorCode"] == "" {
			return "retry-scheduled", nil
		}
		core.WorkerRetry(s.env)
		if handlerErr != nil {
			itemErr = handlerErr
		} else {
			itemErr = errDeliveryRetry
		}
	case "dead":
		if handlerErr != nil {
			itemErr = handlerErr
		} else {
			itemErr = errDeliveryDead
		}
	}
	if status != "succeeded" {
		fields := core.Fields{"consumer": def.ID, "worker": def.ID, "function": "processDomainEventDelivery",
			"exhausted": status == "dead" || status == "skipped", "eventKey": e.EventKey, "eventType": e.Type, "status": status, "attempts": claimed.Attempts,
			"maxAttempts": s.MaxAttempts, "errorCode": set["lastErrorCode"], "prerequisiteKind": set["lastPrerequisiteKind"], "durationMs": set["lastAttemptDurationMs"], "leaseExpiresAt": lease.Until}
		switch status {
		case "dead":
			s.env.Log.Error("Domain event dead letter", fields)
		case "skipped":
			s.env.Log.Info("Domain event skipped", fields)
		default:
			s.env.Log.Warn("Domain event retry", fields)
		}
	}
	if refund && status == "retry" {
		return "retry-scheduled", nil
	}
	return status, nil
}

func elapsed(start, end time.Time) int64 {
	return max(0, end.Sub(start).Round(time.Millisecond).Milliseconds())
}
func checkLease(rt Runtime, l Lease, now time.Time) error {
	if now.UnixMilli() < l.Until {
		return nil
	}
	err := errors.New("domain event execution lease expired")
	rt.Lost(err)
	return err
}

func (s *Store) renew(ctx context.Context, id bson.ObjectID, l Lease, now time.Time) (time.Time, error) {
	until := now.Add(s.Lease)
	ok, err := s.update(ctx, guard{id: id, now: now, token: l.Token}, bson.M{"lockedUntil": until, "updatedAt": now}, false)
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		return time.Time{}, errors.New("domain event renewal lost ownership")
	}
	return until, nil
}

// Do not leak a panic value (which can include provider data) on stderr.
// Normal handler errors retain their typed prerequisite or contract outcome.
func invoke(ctx context.Context, env *core.Env, handler Handler, e Event) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("domain event handler panicked")
		}
	}()
	return handler(ctx, env, e)
}

// execute runs the handler in place, and renews its lease beside it once it
// takes long. The lock keeps a late renewal from reviving an expired lease or
// racing the terminal update. Losing the lease ends the process at once,
// whatever the handler is doing: see Runtime.
func (s *Store) execute(ctx context.Context, rt Runtime, def Definition, e Event, id bson.ObjectID, l *Lease) (handlerErr, err error) {
	every := max(time.Second, s.Lease/3)
	var mu sync.Mutex
	var timer *time.Timer
	finished := false
	mu.Lock()
	timer = time.AfterFunc(every, func() {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return
		}
		if err = s.extend(ctx, rt, id, l); err == nil {
			timer.Reset(every)
		}
	})
	mu.Unlock()
	handlerErr = invoke(ctx, s.env, def.Handler, e)
	mu.Lock()
	defer mu.Unlock()
	finished = true
	timer.Stop()
	return handlerErr, err
}

func (s *Store) extend(ctx context.Context, rt Runtime, id bson.ObjectID, l *Lease) error {
	now := s.env.Clock.Now()
	if err := checkLease(rt, *l, now); err != nil {
		return err
	}
	until, err := s.renew(ctx, id, *l, now)
	if err != nil {
		rt.Lost(err)
		return err
	}
	if err = checkLease(rt, *l, s.env.Clock.Now()); err != nil {
		return err
	}
	l.Until = until.UnixMilli()
	rt.Report("renewed", l)
	return nil
}
