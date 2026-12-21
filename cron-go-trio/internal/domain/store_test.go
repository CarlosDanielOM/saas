package domain

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
	docutil "dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Use real BSON decoding and the production query builder. Only the server
// responses are supplied by these tests.
type scriptedCollection struct {
	collection
	find   func(bson.M) []any
	one    func(bson.M) any
	change func(bson.M, bson.M) (any, error)
	update func(bson.M, bson.M) (int64, error)
	many   func(bson.M, bson.M)
}

func (c scriptedCollection) Find(_ context.Context, f any, _ ...options.Lister[options.FindOptions]) (*mongo.Cursor, error) {
	return mongo.NewCursorFromDocuments(c.find(doc(f)), nil, nil)
}
func (c scriptedCollection) FindOne(_ context.Context, f any, _ ...options.Lister[options.FindOneOptions]) *mongo.SingleResult {
	v := c.one(doc(f))
	if v == nil {
		return mongo.NewSingleResultFromDocument(bson.M{}, mongo.ErrNoDocuments, nil)
	}
	return mongo.NewSingleResultFromDocument(v, nil, nil)
}
func (c scriptedCollection) FindOneAndUpdate(_ context.Context, f, u any, _ ...options.Lister[options.FindOneAndUpdateOptions]) *mongo.SingleResult {
	v, err := c.change(doc(f), doc(u))
	if v == nil {
		v = bson.M{}
	}
	return mongo.NewSingleResultFromDocument(v, err, nil)
}
func (c scriptedCollection) UpdateOne(_ context.Context, f, u any, _ ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error) {
	n, err := c.update(doc(f), doc(u))
	return &mongo.UpdateResult{ModifiedCount: n}, err
}
func (c scriptedCollection) UpdateMany(_ context.Context, f, u any, _ ...options.Lister[options.UpdateManyOptions]) (*mongo.UpdateResult, error) {
	c.many(doc(f), doc(u))
	return &mongo.UpdateResult{ModifiedCount: 1}, nil
}

type testClock struct {
	core.Clock
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time                       { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) set(at time.Time)                     { c.mu.Lock(); defer c.mu.Unlock(); c.now = at }
func (c *testClock) After(time.Duration) <-chan time.Time { return nil }

type observer struct {
	reports []string
	lost    error
}

func (o *observer) Report(k string, _ *Lease)             { o.reports = append(o.reports, k) }
func (o *observer) Lost(err error)                        { o.lost = err }
func (*observer) Observe(string, string, float64, string) {}
func (*observer) Flush(context.Context) error             { return nil }
func (*observer) Warn(string, core.Fields)                {}
func (*observer) Info(string, core.Fields)                {}
func (*observer) Error(string, core.Fields)               {}

func TestDispatchPartialFanoutRecovery(t *testing.T) {
	e := followEvent()
	clock := &testClock{now: e.JournaledAt}
	defs := []Definition{{ID: "a", Topic: e.Topic, Filter: bson.M{"source": e.Source}}, {ID: "b", Topic: e.Topic, Filter: bson.M{"source": e.Source}}}
	receipts := map[string]bson.M{}
	pending := true
	failed := errors.New("response lost")
	fail := true
	s := Store{env: &core.Env{Clock: clock}, Batch: 10}
	s.journal = scriptedCollection{
		find: func(f bson.M) []any {
			if f["dispatchPending"] == true {
				return []any{e}
			}
			if f["source"] != e.Source || f["schemaVersion"] != 1 || f["topic"] != e.Topic || !reflect.DeepEqual(doc(f["_id"])["$in"], []bson.ObjectID{e.ID}) {
				t.Fatalf("incorrect admission %v", f)
			}
			return []any{eventRef{e.ID}}
		},
		many: func(f, u bson.M) {
			if len(receipts) != 2 || f["dispatchPending"] != true || doc(u["$set"])["dispatchPending"] != false {
				t.Fatalf("premature clear %v", u)
			}
			pending = false
		},
	}
	s.deliveries = scriptedCollection{change: func(f, u bson.M) (any, error) {
		id := str(f["consumer"])
		if f["eventKey"] != e.EventKey || len(f) != 2 || len(u) != 1 || doc(u["$setOnInsert"])["expiresAt"] != e.ExpiresAt {
			t.Fatalf("bad idempotency key or TTL %v %v", f, u)
		}
		if receipts[id] == nil {
			receipts[id] = doc(u["$setOnInsert"])
			receipts[id]["_id"] = bson.NewObjectID()
		}
		if id == "b" && fail {
			return nil, failed
		}
		return receipts[id], nil
	}}
	if _, err := s.Dispatch(t.Context(), defs); err == nil || !pending {
		t.Fatal("partial dispatch acknowledged")
	}
	first := receipts["a"]["_id"]
	fail = false
	if n, err := s.Dispatch(t.Context(), defs); err != nil || n != 1 || pending || receipts["a"]["_id"] != first {
		t.Fatal("recovery failed", n, err)
	}
}

func TestDrainClaimAndCheckpoint(t *testing.T) {
	for _, mode := range []string{"provider-error", "late-claim", "lost-ownership", "interrupted", "busy", "success"} {
		t.Run(mode, func(t *testing.T) {
			e := followEvent()
			clock := &testClock{now: e.JournaledAt}
			rt := &observer{}
			env := &core.Env{Clock: clock, Metrics: rt, Log: rt}
			s := Store{env: env, Batch: 1, Lease: time.Minute, MaxAttempts: 5}
			called := false
			def := Definition{ID: "test", Topic: "channel", MaxAge: 5 * time.Minute, Handler: func(ctx context.Context, env *core.Env, got Event) error {
				called = true
				if mode == "provider-error" {
					return errors.New("HTTP 503")
				}
				return nil
			}}
			s.journal = scriptedCollection{
				find: func(f bson.M) []any {
					if doc(f["_id"])["$gt"] != bson.NilObjectID {
						t.Fatal("missing initial checkpoint", f)
					}
					return []any{eventRef{e.ID}}
				},
				one: func(f bson.M) any { return e },
			}
			advanced := false
			s.checkpoints = scriptedCollection{one: func(bson.M) any { return nil }, update: func(f, u bson.M) (int64, error) {
				if f["consumer"] != "test" || f["topic"] != "channel" || doc(u["$max"])["lastEventID"] != e.ID {
					t.Fatalf("checkpoint %v %v", f, u)
				}
				advanced = true
				return 1, nil
			}}
			id := bson.NewObjectID()
			lease := ""
			var saved bson.M
			s.deliveries = scriptedCollection{
				find: func(f bson.M) []any {
					if len(array(f["$or"])) != 3 {
						t.Fatal("ready filter", f)
					}
					return []any{}
				},
				change: func(f, u bson.M) (any, error) {
					if has(u, "$setOnInsert") {
						row := doc(u["$setOnInsert"])
						row["_id"] = id
						if mode == "interrupted" {
							row["attempts"] = 5
						}
						if mode == "busy" {
							row["status"] = "processing"
							row["lockedUntil"] = clock.Now().Add(time.Second)
						}
						return row, nil
					}
					if doc(f["attempts"])["$lt"] != 5 || len(array(f["$and"])) != 2 || doc(u["$inc"])["attempts"] != 1 {
						t.Fatal("unguarded claim", f, u)
					}
					lease = str(doc(u["$set"])["leaseToken"])
					if mode == "late-claim" {
						clock.set(clock.Now().Add(5 * time.Minute))
					}
					return bson.M{"_id": id, "leaseToken": lease, "lockedUntil": clock.Now().Add(time.Minute), "attempts": 1, "status": "processing"}, nil
				},
				update: func(f, u bson.M) (int64, error) {
					if mode == "interrupted" {
						if doc(f["attempts"])["$gte"] != 5 {
							t.Fatal("unfenced final attempt", f)
						}
					} else if lease == "" || !reflect.DeepEqual(f, fence(id, lease, clock.Now())) {
						t.Fatal("missing lease fence", f)
					}
					if mode == "lost-ownership" {
						return 0, nil
					}
					saved = doc(u["$set"])
					if mode == "late-claim" && doc(u["$inc"])["attempts"] != -1 {
						t.Fatal("no attempt refund")
					}
					return 1, nil
				},
			}
			r, err := s.Drain(t.Context(), def, rt)
			if mode == "lost-ownership" {
				if err == nil || rt.lost == nil || advanced || r.Succeeded != 0 {
					t.Fatal("stale worker acknowledged", r, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "busy" {
				if advanced || called || r.Deferred != 1 {
					t.Fatal("checkpoint crossed active lease", r)
				}
				return
			}
			if !advanced || r.Scanned != 1 {
				t.Fatal("checkpoint missing", r)
			}
			switch mode {
			case "interrupted":
				if called || r.Dead != 1 || saved["lastErrorCode"] != "interrupted" {
					t.Fatal(saved)
				}
			case "late-claim":
				if called || r.Skipped != 1 || saved["status"] != "skipped" {
					t.Fatal(saved)
				}
			case "provider-error":
				if !called || r.Retried != 1 || saved["nextAttemptAt"] != clock.Now().Add(5*time.Second) {
					t.Fatal(saved)
				}
			case "success":
				if !called || r.Succeeded != 1 || !slices.Equal(rt.reports, []string{"beforeClaim", "claimed", "finished"}) {
					t.Fatal(rt.reports, r)
				}
			}
		})
	}
}

func TestRenewalFence(t *testing.T) {
	const length = 6 * time.Second
	for _, mode := range []string{"success", "database-error", "lost", "late"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := followEvent()
				rt := &observer{}
				id := bson.NewObjectID()
				start := time.Now()
				lease := Lease{EventKey: e.EventKey, Token: docutil.NewUUID(), Until: start.Add(length).UnixMilli()}
				def := Definition{ID: "test", Handler: func(context.Context, *core.Env, Event) error {
					time.Sleep(length / 2) // one renewal, after a third
					if mode == "late" {
						time.Sleep(length)
					}
					return errDeliveryRetry
				}}
				renewals := 0
				s := Store{env: &core.Env{Clock: core.RealClock{}, Metrics: rt}, Lease: length, deliveries: scriptedCollection{
					update: func(f, u bson.M) (int64, error) {
						renewals++
						now := time.Now()
						if now.Sub(start) != length/3 || !reflect.DeepEqual(f, fence(id, lease.Token, now)) || !doc(u["$set"])["lockedUntil"].(time.Time).Equal(now.Add(length)) {
							t.Error("renewal fence", f, u)
						}
						switch mode {
						case "database-error":
							return 0, errors.New("renewal unavailable")
						case "lost":
							return 0, nil
						case "late":
							time.Sleep(length)
						}
						return 1, nil
					},
				}}
				handlerErr, err := s.execute(t.Context(), rt, def, e, id, &lease)
				if handlerErr != errDeliveryRetry || renewals != 1 {
					t.Fatal(handlerErr, renewals)
				}
				reports := slices.Clone(rt.reports)
				switch mode {
				case "success":
					if err != nil || rt.lost != nil || !slices.Equal(reports, []string{"renewed"}) || lease.Until != start.Add(length/3+length).UnixMilli() {
						t.Fatal("valid renewal failed", err)
					}
				default:
					if err == nil || rt.lost == nil || len(reports) > 0 {
						t.Fatal("lease loss was not fatal", mode)
					}
				}
				time.Sleep(time.Hour)
				if renewals != 1 || len(rt.reports) != len(reports) {
					t.Fatal("renewed after the handler returned")
				}
			})
		})
	}
}

// What follows the handler relies on the lease that the renewal wrote.
func TestRenewalInProgressEndsFirst(t *testing.T) {
	e := followEvent()
	rt := &observer{}
	renewing := make(chan struct{})
	renewed := false
	s := Store{env: &core.Env{Clock: core.RealClock{}, Metrics: rt}, Lease: 2 * time.Second, deliveries: scriptedCollection{
		update: func(bson.M, bson.M) (int64, error) {
			close(renewing)
			time.Sleep(20 * time.Millisecond)
			renewed = true
			return 1, nil
		},
	}}
	def := Definition{ID: "test", Handler: func(context.Context, *core.Env, Event) error { <-renewing; return nil }}
	until := time.Now().Add(2 * time.Second).UnixMilli()
	lease := Lease{EventKey: e.EventKey, Token: docutil.NewUUID(), Until: until}
	if handlerErr, err := s.execute(t.Context(), rt, def, e, bson.NewObjectID(), &lease); handlerErr != nil || err != nil || !renewed || lease.Until <= until || rt.lost != nil {
		t.Fatal(handlerErr, err, renewed, lease.Until-until)
	}
}

func TestMissingJournalRetirement(t *testing.T) {
	e := followEvent()
	clock := &testClock{now: e.JournaledAt}
	old := docutil.NewUUID()
	d := delivery{ID: bson.NewObjectID(), EventID: e.ID, Status: "processing", Token: &old, LockedUntil: clock.Now().Add(-time.Second)}
	s := Store{Batch: 1, env: &core.Env{Clock: clock}}
	s.journal = scriptedCollection{one: func(bson.M) any { return nil }, find: func(bson.M) []any { return []any{} }}
	s.checkpoints = scriptedCollection{one: func(bson.M) any { return nil }}
	s.deliveries = scriptedCollection{
		find: func(bson.M) []any { return []any{d} },
		update: func(f, u bson.M) (int64, error) {
			set := doc(u["$set"])
			if f["_id"] != d.ID || f["status"] != "processing" || *f["leaseToken"].(*string) != old || set["lastErrorCode"] != "journal_missing" || set["status"] != "dead" {
				t.Fatal("unfenced or misclassified journal retirement")
			}
			return 1, nil
		},
	}
	r, err := s.Drain(t.Context(), Definition{ID: "test", Topic: "channel"}, &observer{})
	if err != nil || r.Ready != 1 || r.Dead != 1 {
		t.Fatal(r, err)
	}
}

func TestHandlerPanicIsSanitized(t *testing.T) {
	err := invoke(t.Context(), &core.Env{}, func(context.Context, *core.Env, Event) error { panic("sensitive provider data") }, followEvent())
	if err == nil || err.Error() != "domain event handler panicked" {
		t.Fatal("unexpected panic disclosure")
	}
}
