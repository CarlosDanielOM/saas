package growth

import (
	"context"
	"errors"
	"slices"
	"time"

	"dimacron/internal/core"
)

type drain struct {
	env                                                             *core.Env
	store                                                           queueStore
	now                                                             func() time.Time
	stopping                                                        context.Context
	deadline                                                        time.Time
	deliver                                                         sender
	counts                                                          *queueCounts
	sent, rejected, retried, exhausted, deferred, requests, claimed int
	stalled, delivered, halted                                      bool
}

func (d *drain) ready(top bool) bool {
	return !d.halted && !(top && d.stalled) && d.requests < 50 && d.now().Before(d.deadline) && d.stopping.Err() == nil
}

func repeated(rows []row) bool {
	return slices.ContainsFunc(rows, func(r row) bool { return r.Attempts > 1 })
}

func (d *drain) send(ctx context.Context, rows []row, v map[string]string, top bool) {
	if !d.ready(top) {
		return
	}
	bodies := make([]string, len(rows))
	for i, r := range rows {
		bodies[i] = r.Body
	}
	d.requests++
	res := d.deliver(ctx, bodies)
	switch res.kind {
	case "ok":
		d.counts.accepted += res.accepted
		d.counts.duplicates += res.duplicates
		d.delivered = true
		for _, r := range rows {
			v[r.ID] = "ok"
		}
		return
	case "halt":
		d.halted = true
		for _, r := range rows {
			delete(v, r.ID)
		}
		return
	case "retry":
		for _, r := range rows {
			v[r.ID] = "retry"
		}
		if !d.delivered {
			d.stalled = true
			return
		}
	case "rejected":
		if len(rows) == 1 {
			v[rows[0].ID] = "rejected"
			return
		}
	}
	if len(rows) > 1 && (res.kind == "rejected" || repeated(rows)) {
		mid := (len(rows) + 1) / 2
		d.send(ctx, rows[:mid], v, false)
		d.send(ctx, rows[mid:], v, false)
	}
}

func (d *drain) run(ctx context.Context) error {
	d.deadline = d.now().Add(12 * time.Second)
	for i := 0; i < 10 && d.ready(true); i++ {
		token := randomToken()
		rows, err := d.store.claim(ctx, token, d.now())
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		d.claimed += len(rows)
		v := map[string]string{}
		for _, batch := range chunks(rows, func(r row) string { return r.Body }) {
			if !d.ready(true) {
				break
			}
			// Probe both halves of a previously failed batch. Revisit the first
			// only when the second half proves the engine is responding.
			if len(batch) > 1 && repeated(batch) {
				mid := (len(batch) + 1) / 2
				left := batch[:mid]
				d.send(ctx, left, v, false)
				revisit := !d.delivered && len(left) > 1
				for _, r := range left {
					if v[r.ID] != "retry" {
						revisit = false
					}
				}
				d.send(ctx, batch[mid:], v, false)
				if revisit && d.delivered {
					d.send(ctx, left, v, false)
				}
			} else {
				d.send(ctx, batch, v, true)
			}
		}
		if err := d.finish(ctx, token, rows, v); err != nil {
			return err
		}
		if len(rows) < 100 {
			break
		}
	}
	return nil
}

func (d *drain) finish(ctx context.Context, token string, rows []row, v map[string]string) error {
	at := d.now()
	var ok, rejected, exhausted, unsent []string
	waits := map[time.Duration][]string{}
	var order []time.Duration
	for _, r := range rows {
		switch {
		case v[r.ID] == "ok":
			ok = append(ok, r.ID)
			d.sent++
		case v[r.ID] == "rejected":
			rejected = append(rejected, r.ID)
			d.rejected++
		case v[r.ID] != "retry" || d.halted:
			unsent = append(unsent, r.ID)
			d.deferred++
		case r.Attempts >= 100:
			exhausted = append(exhausted, r.ID)
			d.exhausted++
		default:
			wait := min(2*time.Hour, 5*time.Second<<min(11, max(0, r.Attempts-1)))
			if waits[wait] == nil {
				order = append(order, wait)
			}
			waits[wait] = append(waits[wait], r.ID)
			d.retried++
		}
	}
	settle := func(ids []string, u M) (int64, error) {
		if len(ids) == 0 {
			return 0, nil
		}
		return d.store.settle(ctx, token, ids, u)
	}
	if _, err := settle(ok, nil); err != nil {
		return err
	}
	for _, dead := range []struct {
		name string
		ids  []string
	}{{"rejected", rejected}, {"attempts", exhausted}} {
		n, err := settle(dead.ids, M{"$set": M{"lease": nil, "next_at": never, "dead": dead.name}})
		if err != nil {
			return err
		}
		if n > 0 {
			core.WorkerDeadAdded(d.env, n)
		}
	}
	for _, wait := range order {
		if _, err := settle(waits[wait], M{"$set": M{"lease": nil, "next_at": at.Add(wait)}}); err != nil {
			return err
		}
	}
	if d.halted {
		at = at.Add(5 * time.Minute)
	}
	_, err := settle(unsent, M{"$set": M{"lease": nil, "next_at": at}, "$inc": M{"attempts": -1}})
	return err
}

func Delivery(stopping context.Context, env *core.Env) (core.Runtime, error) {
	token, _, err := credentials(env.Vars, false)
	if err != nil {
		return core.Runtime{}, err
	}
	if token == "" {
		return inactive(), nil
	}
	db, err := env.Mongo.Database(stopping, "growth-delivery")
	if err != nil {
		return core.Runtime{}, err
	}
	if initialize(stopping, db) != nil {
		return core.Runtime{}, errors.New("growth queue initialization failed")
	}
	q := mongoQueue{db.Collection(queueName)}
	idle := core.IdleBackoff()
	h := heartbeat{env: env}
	counts := queueCounts{}
	send := provider(env.HTTP, token, false)
	return core.Runtime{
		Pass: func(ctx context.Context) (core.Outcome, error) {
			h.beat(ctx, db, false)
			if !bearer.MatchString(token) {
				return core.Outcome{}, errors.New("growth ingest key is invalid")
			}
			d := drain{env: env, store: q, now: env.Clock.Now, stopping: stopping, deliver: send, counts: &counts}
			err := d.run(ctx)
			if err == nil {
				for range d.retried {
					core.WorkerRetry(env)
				}
				counts.rejected += d.rejected
				counts.exhausted += d.exhausted
			}
			counts.settle(ctx, db, env.Clock.Now())
			if err != nil {
				return core.Outcome{}, errors.New("growth outbox operation failed")
			}
			failed := d.halted || d.retried+d.rejected+d.exhausted > 0
			if failed {
				env.Log.Warn("[growth] delivery pass", core.Fields{"claimed": d.claimed, "sent": d.sent, "retried": d.retried, "rejected": d.rejected, "exhausted": d.exhausted, "deferred": d.deferred, "requests": d.requests, "halted": d.halted})
			}
			return core.Outcome{Events: d.sent, Failed: failed}, nil
		},
		Delay: func(o *core.Outcome) time.Duration {
			if o == nil || o.Failed && o.Events == 0 {
				return 5 * time.Second
			}
			return idle(o.Events > 0)
		},
		Health: func(ctx context.Context) (core.Health, error) { return q.health(ctx, env.Clock.Now()) },
	}, nil
}
