package vodcliprecommender

import (
	"context"
	"slices"
	"testing"
	"time"

	"dimacron/internal/clips"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/queue"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fixedClock struct {
	core.RealClock
	t time.Time
}

func (c *fixedClock) Now() time.Time { return c.t }

type delivery struct {
	queue.IntentStore
	t                  *testing.T
	clock              *fixedClock
	intent             queue.Intent
	events             []string
	conflict, lockLost bool
	raw, published     string
	onActive           func(context.Context)
}

func newDelivery(t *testing.T, now time.Time, canonical queue.Job, raw string) (*worker, *delivery, context.Context) {
	t.Helper()
	d := &delivery{t: t, raw: raw, clock: &fixedClock{t: now}, intent: queue.Intent{
		ID: bson.NewObjectID(), JobID: canonical.ID, QueueKey: queue.ClipQueueKey,
		Status: queue.StatusQueued, AutomaticKey: queue.AutomaticKey(canonical), DueAt: now, NextPublishAt: now,
	}}
	d.apply(bson.M{"$set": bson.M{"payload": canonical}})
	env := core.NewEnv(nil)
	env.Vars, env.Clock = core.MapVars{}, d.clock
	q := queue.New(queue.Deps{
		Now:     d.clock.Now,
		Redis:   func(context.Context) (queue.Redis, error) { return deliveryRedis{state: d}, nil },
		Intents: func(context.Context) (queue.IntentStore, error) { return d, nil },
	})
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	lease := q.Lock("lock", "owner", time.Minute)
	w := &worker{config: settings(env.Vars), env: env, q: q, service: clips.New(env, nil, nil), lease: lease, stop: cancel,
		transport: q.Transport(queue.ClipQueueKey, queue.ClipProcessingKey, queue.ClipDeadLetterKey, lease)}
	return w, d, ctx
}

type deliveryRedis struct {
	queue.Redis
	state *delivery
}

func (r deliveryRedis) Eval(ctx context.Context, s *queue.Script, keys []string, args ...string) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d := r.state
	if s == queue.PublishDurable {
		if keys[0] != queue.ClipQueueKey || (d.intent.AutomaticKey != "" && (len(keys) != 2 || keys[1] != d.intent.AutomaticKey)) {
			d.t.Fatal("wrong publication keys", keys)
		}
		d.published = args[0]
		return int64(1), nil
	}
	if keys[0] != "lock" || args[0] != "owner" {
		d.t.Fatal("no fence")
	}
	if s == queue.ExtendLock {
		if d.lockLost {
			return int64(0), nil
		}
		return int64(1), nil
	}
	if s != queue.AcknowledgeClaim || len(keys) != 2 || keys[1] != queue.ClipProcessingKey || len(args) != 2 || args[1] != d.raw {
		d.t.Fatal("wrong physical acknowledgement", s.Name, keys, args)
	}
	if d.lockLost {
		d.events = append(d.events, "ack rejected")
		return int64(-1), nil
	}
	d.events = append(d.events, "ack")
	return int64(1), nil
}

func (r deliveryRedis) RPush(_ context.Context, key, payload string) error {
	d := r.state
	if key != queue.ClipDeadLetterKey || payload != queue.Serialize(d.intent.Payload) || d.intent.Status != queue.StatusDead {
		d.t.Fatal("wrong mirror", key, payload)
	}
	d.events = append(d.events, "mirror")
	return nil
}

func (*delivery) EnsureIndexes(context.Context) error { return nil }

func (d *delivery) FindOne(_ context.Context, filter bson.M) (*queue.Intent, error) {
	if filter["queueKey"] != d.intent.QueueKey {
		d.t.Fatal("wrong queue", filter)
	}
	predicates, _ := filter["$or"].(bson.A)
	for _, p := range predicates {
		if doc.String(p, "jobID") == d.intent.JobID ||
			(d.intent.AutomaticKey != "" && doc.String(p, "automaticKey") == d.intent.AutomaticKey) {
			return &d.intent, nil
		}
	}
	d.t.Fatal("no matching delivery identity", filter)
	return nil, nil
}

// Decode the actual Mongo $set document into the stored intent. This exercises
// the same ordered Mixed payload and BSON dates that a subsequent read sees.
func (d *delivery) apply(update bson.M) {
	d.t.Helper()
	b, err := bson.Marshal(update["$set"])
	if err != nil {
		d.t.Fatal(err)
	}
	if err := bson.Unmarshal(b, &d.intent); err != nil {
		d.t.Fatal(err)
	}
}

func (d *delivery) FindOneAndUpdate(_ context.Context, _ bson.M, update bson.M, _ bson.D) (*queue.Intent, error) {
	d.apply(update)
	return &d.intent, nil
}

func (d *delivery) matchesClaim(filter bson.M) bool {
	d.t.Helper()
	at, ok := doc.Get(filter, "leaseUntil.$gt").(time.Time)
	if filter["_id"] != d.intent.ID || filter["queueKey"] != d.intent.QueueKey || filter["token"] != d.intent.Token ||
		d.intent.Token == "" || filter["owner"] != "owner" || d.intent.Owner != "owner" ||
		filter["status"] != queue.StatusProcessing || d.intent.Status != queue.StatusProcessing ||
		!ok || !at.Equal(d.clock.Now()) {
		d.t.Fatal("missing durable fence", filter)
	}
	return d.intent.LeaseUntil.After(at)
}

func (d *delivery) Exists(ctx context.Context, filter bson.M) (bool, error) {
	if d.onActive != nil {
		d.onActive(ctx)
	}
	return d.matchesClaim(filter), ctx.Err()
}

func (d *delivery) UpdateOne(ctx context.Context, filter, update bson.M) (int64, int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	active := d.matchesClaim(filter)
	if doc.Get(update, "$set.status") == queue.StatusQueued {
		payload := doc.Get(update, "$set.payload")
		if _, ok := payload.(bson.D); !ok {
			d.t.Fatalf("retry payload type = %T, want ordered bson.D", payload)
		}
		j := d.intent.Payload
		for field, want := range map[string]string{"payload.id": j.ID, "payload.job": j.Job, "payload.channelID": j.ChannelID, "automaticKey": d.intent.AutomaticKey} {
			var value any = want
			if want == "" {
				value = nil
			}
			if got, ok := filter[field]; !ok || got != value {
				d.t.Fatalf("retry changed identity %s: %v, want %v", field, filter, value)
			}
		}
	}
	d.events = append(d.events, "transition")
	if !active || d.conflict {
		return 0, 0, nil
	}
	d.apply(update)
	for _, field := range []string{"owner", "token", "leaseUntil"} {
		if _, ok := doc.Lookup(update, "$unset", field); !ok {
			d.t.Fatal("transition retained lease field", field)
		}
	}
	d.intent.Owner, d.intent.Token, d.intent.LeaseUntil = "", "", time.Time{}
	return 1, 1, nil
}

func (d *delivery) checkRetry(ctx context.Context, w *worker, due time.Time, want string) {
	d.t.Helper()
	if d.intent.Status != queue.StatusQueued || !d.intent.DueAt.Equal(due) || !d.intent.NextPublishAt.Equal(due) {
		d.t.Fatalf("retry status = %s, due = %v, next publish = %v, want queued at %v", d.intent.Status, d.intent.DueAt, d.intent.NextPublishAt, due)
	}
	j := d.intent.Payload
	if attempt, exists := doc.Lookup(j.Data, "attempt"); exists && attempt != int32(2) {
		d.t.Fatalf("attempt = %v (%T), want BSON int32(2)", attempt, attempt)
	}
	d.clock.t = due.Add(-time.Millisecond)
	if pushed, err := w.q.Publish(ctx, j, queue.ClipQueueKey); err != nil || pushed || d.published != "" {
		d.t.Fatalf("early publication = %v, %v, %q", pushed, err, d.published)
	}
	d.clock.t = due
	if pushed, err := w.q.Publish(ctx, j, queue.ClipQueueKey); err != nil || !pushed || d.published != want {
		d.t.Fatalf("publication = %v, %v, %s, want %s", pushed, err, d.published, want)
	}
}

func TestShutdownRechecksFencesBeforeUncertainAndAck(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	j := queue.Job{ID: "shutdown", Job: queue.ClipAnalysisJob, ChannelID: "42", RequestedAt: doc.ISOTime(now)}
	raw := queue.Serialize(j)
	for _, tc := range []struct {
		name               string
		lockLost, conflict bool
		wantErr            error
		events             []string
	}{
		{name: "confirmed", events: []string{"transition", "ack"}},
		{name: "worker lost", lockLost: true, wantErr: queue.ErrLeaseLost},
		{name: "token lost", conflict: true, wantErr: queue.ErrClaimLost, events: []string{"transition"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, d, ctx := newDelivery(t, now, j, raw)
			d.conflict = tc.conflict
			checks := 0
			d.onActive = func(check context.Context) {
				checks++
				if checks == 1 {
					// Abort while Process is checking permission for its next effect.
					w.stop(context.Canceled)
					d.lockLost = tc.lockLost
					return
				}
				if _, ok := check.Deadline(); !ok || check.Err() != nil {
					t.Fatal("missing bounded detached check")
				}
			}
			if _, err := w.receive(ctx, raw); err != tc.wantErr || !slices.Equal(d.events, tc.events) {
				t.Fatal(err, d.events)
			}
			if tc.wantErr != nil {
				if d.intent.Status != queue.StatusProcessing || d.intent.Token == "" {
					t.Fatal("lost fence changed intent", d.intent)
				}
				return
			}
			if d.intent.Status != queue.StatusUncertain || checks != 2 {
				t.Fatal(d.intent, checks)
			}
			if _, err := w.receive(t.Context(), raw); err != nil || checks != 2 || !slices.Equal(d.events, []string{"transition", "ack", "ack"}) {
				t.Fatal("replayed uncertain delivery", err, d.events)
			}
		})
	}
}
