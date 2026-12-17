package goals

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Script only the Mongo responses. All filters, updates, BSON conversions,
// duplicate-key handling and action calls are made by the real projector.
type scripted struct {
	collection
	find   func(bson.M) (any, error)
	change func(bson.M, bson.M) (any, error)
	update func(bson.M, bson.M) (int64, error)
	insert func(any) error
	total  func(bson.M) (int64, error)
	count  func(bson.M) (int64, error)
}

func single(row any, err error) *mongo.SingleResult {
	if row == nil {
		row = bson.M{}
		if err == nil {
			err = mongo.ErrNoDocuments
		}
	}
	return mongo.NewSingleResultFromDocument(row, err, nil)
}
func (s scripted) FindOne(_ context.Context, f any, _ ...options.Lister[options.FindOneOptions]) *mongo.SingleResult {
	return single(s.find(f.(bson.M)))
}
func (s scripted) FindOneAndUpdate(_ context.Context, f, u any, _ ...options.Lister[options.FindOneAndUpdateOptions]) *mongo.SingleResult {
	return single(s.change(f.(bson.M), u.(bson.M)))
}
func (s scripted) UpdateOne(_ context.Context, f, u any, _ ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error) {
	n, err := s.update(f.(bson.M), u.(bson.M))
	return &mongo.UpdateResult{ModifiedCount: n}, err
}
func (s scripted) InsertOne(_ context.Context, v any, _ ...options.Lister[options.InsertOneOptions]) (*mongo.InsertOneResult, error) {
	return nil, s.insert(v)
}
func (s scripted) Aggregate(_ context.Context, p any, _ ...options.Lister[options.AggregateOptions]) (*mongo.Cursor, error) {
	n, err := s.total(p.(mongo.Pipeline)[0][0].Value.(bson.M))
	if err != nil {
		return nil, err
	}
	return mongo.NewCursorFromDocuments([]any{bson.M{"total": number(n)}}, nil, nil)
}
func (s scripted) CountDocuments(_ context.Context, f any, _ ...options.Lister[options.CountOptions]) (int64, error) {
	return s.count(f.(bson.M))
}

type clock struct {
	core.Clock
	at time.Time
}

func (c clock) Now() time.Time { return c.at }

type logSink struct{ core.Logger }

func (logSink) Error(string, core.Fields) {}
func offline() *core.Env {
	return &core.Env{Clock: clock{at: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}, Log: logSink{}}
}
func dup() error { return mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000}}} }

func TestWeightedAndEligibility(t *testing.T) {
	for _, test := range []struct{ unit, qty, fee, want int64 }{
		{1, 3, 5000, 2}, {250, 3, 1000, 675}, {1e9, 1e9, 9999, 100000000000000}, {1e9, 1e9, 10000, 0},
	} {
		if n, err := weighted(test.unit, test.qty, test.fee); err != nil || n != test.want {
			t.Fatalf("%v = %d, %v", test, n, err)
		}
	}
	if _, err := weighted(1e9, 1e9, 0); err == nil {
		t.Fatal("unsafe amount accepted")
	}
	if _, err := integer("2", 1, 1e9); err == nil {
		t.Fatal("string contribution accepted")
	}
	g := goal{Metric: "bits", Mode: "rolling", StartsAt: 10, CreatedAt: 9, WindowSeconds: 1}
	for _, at := range []int64{9, 10, 11, 1010, 1011} {
		n, err := g.delta(input{metric: "bits", qty: 4, occurred: at, journaled: 10}, 1010)
		if err != nil || (n == 4) != (at > 10 && at <= 1010) {
			t.Fatalf("rolling boundary %d = %d", at, n)
		}
	}
	g.Mode, g.EndsAt = "fixed", 20
	for _, at := range []int64{9, 10, 19, 20} {
		n, _ := g.delta(input{metric: "bits", qty: 4, occurred: at, journaled: 10}, 1010)
		if (n == 4) != (at >= 10 && at < 20) {
			t.Fatalf("fixed boundary %d = %d", at, n)
		}
	}
}

func TestPermanentReceiptAndContributionRace(t *testing.T) {
	env := offline()
	now := env.Clock.Now()
	old := now.Add(-time.Minute).UnixMilli()
	e := domain.Event{ChannelID: "42", EventKey: "sale:🎟️", OccurredAt: now, JournaledAt: now}
	fp := pairID("ticket", 3)
	receipt := bson.M{"fingerprint": fp, "occurredAt": number(old), "journaledAt": number(old)}
	currency := bson.M{"items": bson.A{bson.M{"key": "ticket", "unitAmount": 250, "feeBasisPoints": 1000}}}
	written := 0
	var row bson.M
	s := store{env: env, receipts: scripted{
		change: func(f, u bson.M) (any, error) {
			if f["_id"] != pairID("42", e.EventKey) || doc.Get(u, "$setOnInsert.journaledAt") != number(now.UnixMilli()) {
				t.Fatalf("bad fence %v %v", f, u)
			}
			return nil, dup()
		},
		find: func(bson.M) (any, error) { return receipt, nil }},
		sets: scripted{find: func(bson.M) (any, error) {
			return bson.M{"goals": bson.A{
				bson.M{"id": "old", "mode": "rolling", "windowSeconds": 120, "metric": "currency", "currency": currency},
				bson.M{"id": "new", "createdAt": number(old + 1), "mode": "total", "metric": "currency", "currency": currency},
			}}, nil
		}},
		contributions: scripted{
			update: func(f, u bson.M) (int64, error) {
				row = doc.Map(u, "$setOnInsert")
				if f["_id"] != digest("old:"+e.EventKey) || row["amount"] != int32(675) || row["occurredAt"] != float64(old) || doc.Time(row, "expiresAt").UnixMilli() != old+120000 {
					t.Fatalf("bad projection %v %v", f, row)
				}
				written++
				return 0, dup()
			},
			find: func(bson.M) (any, error) { return row, nil }},
	}
	for range 2 {
		if err := s.custom(t.Context(), e, "ticket", 3); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.custom(t.Context(), e, "ticket", 4); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict = %v", err)
	}
	if written != 2 {
		t.Fatalf("backfilled %d contributions", written)
	}
	row["amount"] = 1
	s.contributions = scripted{update: func(bson.M, bson.M) (int64, error) { return 0, dup() }, find: func(bson.M) (any, error) { return row, nil }}
	if err := s.insert(t.Context(), "x", bson.M{"amount": 2, "occurredAt": number(old)}); err == nil {
		t.Fatal("different concurrent insert accepted")
	}
}

func TestChannelCanonicalBitsAndGiftDedup(t *testing.T) {
	env := offline()
	now := env.Clock.Now()
	e := domain.Event{ChannelID: "123", OccurredAt: now, JournaledAt: now, Type: "channel.bits.received", Metadata: bson.M{"originalEventType": "channel.cheer"},
		Payload: bson.M{"event": bson.M{"bits": 250, "total": 3, "is_gift": true}}}
	created := doc.ISOTime(now)
	var amount int64
	s := store{env: env, subs: scripted{find: func(f bson.M) (any, error) {
		if f["enabled"] != true || f["type"] != "channel.bits.use" {
			t.Fatal(f)
		}
		return bson.M{"created_at": created}, nil
	}},
		sets: scripted{find: func(bson.M) (any, error) {
			return bson.M{"goals": bson.A{bson.M{"id": "goal", "metric": "currency", "currency": bson.M{"bitValue": 1, "subscriptionValue": 175}}}}, nil
		}},
		contributions: scripted{update: func(_, u bson.M) (int64, error) { amount += doc.Int(u, "$setOnInsert.amount"); return 1, nil }}}
	for _, created = range []string{doc.ISOTime(now), "invalid", doc.ISOTime(now.Add(time.Millisecond))} {
		if err := s.channel(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"channel.subscription.received", "channel.subscription.gifted"} {
		e.Type = kind
		if err := s.channel(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if amount != 775 {
		t.Fatal(amount)
	}
}

func TestJournalDuplicateAndProviderFailure(t *testing.T) {
	env := offline()
	j := NewJournal(env)
	c := Contribution{Channel: "42", Identity: "購入🎉<&>", Item: "ticket", Quantity: 2, OccurredAt: env.Clock.Now().Add(-time.Hour)}
	var saved bson.M
	var failure error
	s := &store{env: env, receipts: scripted{find: func(bson.M) (any, error) { return nil, nil }},
		events: scripted{insert: func(v any) error {
			if failure != nil {
				return failure
			}
			if saved != nil {
				return dup()
			}
			data, err := bson.Marshal(v)
			if err != nil {
				return err
			}
			return bson.Unmarshal(data, &saved)
		}, find: func(f bson.M) (any, error) {
			if f["eventKey"] != saved["eventKey"] {
				t.Fatal(f)
			}
			return saved, nil
		}}}
	for range 2 {
		if err := j.append(t.Context(), s, c); err != nil {
			t.Fatal(err)
		}
	}
	if saved["dispatchPending"] != true || doc.Get(saved, "payload.quantity") != int32(2) || doc.Time(saved, "expiresAt").Sub(doc.Time(saved, "journaledAt")) != 90*24*time.Hour ||
		saved["sourceEventId"] != digest("[\"42\",\"購入🎉<&>\"]") {
		t.Fatalf("wire %v", saved)
	}
	c.Quantity = 3
	if err := j.append(t.Context(), s, c); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict %v", err)
	}
	failure = errors.New("journal unavailable")
	if err := j.append(t.Context(), s, c); !errors.Is(err, failure) {
		t.Fatalf("lost journal failure %v", err)
	}
}

func TestExpiredOrForeignEventsDoNoIO(t *testing.T) {
	env := offline()
	e := domain.Event{Source: "goals-custom", ChannelID: "42", Topic: "domain", Type: "goal.item.added", ExpiresAt: env.Clock.Now()}
	if err := Custom(t.Context(), env, e); err != nil {
		t.Fatal(err)
	}
	e.ExpiresAt = e.ExpiresAt.Add(time.Minute)
	if err := Channel(t.Context(), env, e); err != nil {
		t.Fatal(err)
	}
	if err := Custom(t.Context(), env, e); !errors.Is(err, ErrInvalidContribution) {
		t.Fatal(err)
	}
	e.Source = "twitch-eventsub"
	e.ExpiresAt = env.Clock.Now()
	if err := Channel(t.Context(), env, e); err != nil {
		t.Fatal(err)
	}
}
