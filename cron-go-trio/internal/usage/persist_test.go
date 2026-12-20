package usage

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/usage/usagetest"
)

func TestReceiptBatchPreparation(t *testing.T) {
	now := time.Date(2026, 12, 19, 23, 0, 0, 0, time.UTC)
	r := QueuedReceipt{ChannelID: "c", CustomerID: "u", Transaction: Transaction{ID: "first", OccurredAt: ISO(now), Credits: 0.125, Category: "tts"}}
	items := []QueuedReceipt{r, r, r, r, r}
	items[1].OccurredAt = ISO(now.AddDate(0, 0, -30))
	items[2].CustomerID = "other"
	items[3].OccurredAt = "bad"
	items[4].OccurredAt = ISO(now.Add(time.Hour))
	out := make([]ReceiptOutcome, len(items))
	active := prepareReceipts("c", "u", TierFree, "token", now, items, out)
	if len(active) != 2 || active[0].index != 0 || active[1].index != 4 ||
		out[1].Result != Expired || out[2].Err == nil || !errors.Is(out[3].Err, errInvalidTime) {
		t.Fatalf("wrong item alignment %v, %v", active, out)
	}
	for i, date := range []string{"2026-12-19", "2026-12-20"} {
		row := active[i].document
		if doc.Get(row, "aggPending") != "token" || doc.Get(row, "aggDay") != date || doc.Get(row, "credits") != 0.125 {
			t.Fatalf("invalid pending receipt %v", row)
		}
	}
	models, err := backfillModels([]QueuedReceipt{r, items[4]}, TierFree, now)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range models {
		update := m.(*mongo.UpdateOneModel).Update
		if doc.Get(update, "$setOnInsert.aggDay") != active[i].date || doc.String(update, "$setOnInsert.aggPending") == "" ||
			doc.Get(update, "$set.aggPending") != nil || doc.Get(update, "$set.credits") != nil {
			t.Fatalf("backfill overwrites duplicate or misses marker: %v", update)
		}
	}
}

func TestOrderedResultsAfterPartialFailure(t *testing.T) {
	out := make([]ReceiptOutcome, 6)
	out[1].Result = Expired
	indices := []int{0, 2, 3, 4, 5}
	failure := mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Index: 2, Code: 121}}}}
	result := &mongo.BulkWriteResult{UpsertedIDs: map[int64]any{0: bson.NewObjectID()}}
	done, err := recordUpdates(result, failure, indices, out)
	if err != nil || done != 3 || out[0].Result != Inserted || out[1].Result != Expired || out[2].Result != Duplicate || out[3].Err == nil || out[4].Result != "" {
		t.Fatalf("ordered prefix = %v, %v %v", out, done, err)
	}
	if n, err := recordUpdates(result, nil, indices[done:], out); err != nil || n != 2 || out[4].Result != Inserted || out[5].Result != Duplicate {
		t.Fatalf("ordered suffix = %v, %v %v", out, n, err)
	}
	failure.WriteConcernError = &mongo.WriteConcernError{Code: 64}
	for _, e := range []error{failure, context.DeadlineExceeded, mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Index: 9}}}}} {
		out = make([]ReceiptOutcome, 6)
		if n, err := recordUpdates(result, e, indices, out); n != 0 || err == nil || out[0].Result != "" {
			t.Fatalf("accepted ambiguous result: %v %v", n, err)
		}
	}
}

func TestIncrementAndRebuildAccounting(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	var delta dailyTotals
	var groups []DailyGroup
	add := func(category, kind string, credits float64, n int, expiry time.Time) {
		for range n {
			delta.add(QueuedReceipt{Transaction: Transaction{Category: category, EntryKind: kind, Credits: credits}}, expiry)
		}
		g := classifyDaily(category, kind == "adjustment", credits*float64(n), float64(n), expiry)
		g.ID.Date = "2026-12-19"
		groups = append(groups, g)
	}
	add("tts", "usage", 0.1, 100, now.Add(time.Hour))
	add("ai_chat", "usage", 0.125, 1, now.Add(2*time.Hour))
	add("other", "adjustment", 0.25, 1, now.Add(3*time.Hour))
	add("other", "adjustment", -1.5, 1, now.Add(4*time.Hour))
	add("other", "usage", 0, 1, now)
	update := delta.increment(now)
	inc := update["$inc"].(bson.M)
	row := BuildDailyRows(groups)[0]
	document, err := row.document("c", "u", TierPro, now)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"spentCredits": 10.125, "grantedCredits": 1.5, "netConsumedCredits": 8.875, "transactionCount": int32(101),
		"categories.tts.credits": int32(10), "categories.tts.transactionCount": int32(100), "categories.ai_chat.credits": 0.125,
	} {
		if inc[key] != want || doc.Get(document, key) != want {
			t.Errorf("%s increment %v, rebuilt %v, want %v", key, inc[key], doc.Get(document, key), want)
		}
	}
	if inc["aggRev"] != int64(1) || doc.Time(update, "$min.aggMinExpiresAt") != now || doc.Time(update, "$max.expiresAt") != now.Add(4*time.Hour) {
		t.Fatal(update)
	}
}

func TestIncrementRequiresCurrentProcessAndUnexpiredDay(t *testing.T) {
	day := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	now := day.Add(time.Hour)
	tier, rev := TierFree, int64(7)
	first := expiryFor(day, tier)
	last := first.Add(time.Hour)
	end := first.AddDate(0, 0, 1)
	h := dailyHeader{ID: bson.NewObjectID(), Version: aggVer, Revision: &rev, Tier: &tier, MinExpiry: &first, Expiry: &last, Updated: &now}
	if !h.canIncrement(day, now, tier) || h.canIncrement(day, first, tier) || h.canIncrement(day, now, TierPremium) {
		t.Fatal("incorrect tier or day boundary guard")
	}
	for _, change := range []func(*dailyHeader){
		func(x *dailyHeader) { x.Version = NewUUID() }, func(x *dailyHeader) { x.Version = int32(1) }, func(x *dailyHeader) { x.Revision = nil },
		func(x *dailyHeader) { x.Expiry = &end }, func(x *dailyHeader) { x.MinExpiry = &now }, func(x *dailyHeader) { x.MinExpiry = nil },
	} {
		copy := h
		change(&copy)
		if copy.canIncrement(day, now, tier) {
			t.Fatalf("trusted stale header %+v", copy)
		}
	}
	raw, err := bson.Marshal(h.guard())
	if err != nil {
		t.Fatal(err)
	}
	var guard bson.M
	if err := bson.Unmarshal(raw, &guard); err != nil {
		t.Fatal(err)
	}
	if guard["_id"] != h.ID || guard["aggVer"] != aggVer || guard["aggRev"] != rev || guard["retentionTier"] != tier || !doc.Time(guard, "aggMinExpiresAt").Equal(first) {
		t.Fatal(guard)
	}
}

func TestLedgerLockCancelsWorkAndSkipsBusyCustomer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := usagetest.NewCache()
		key := LockKey("c", "u")
		_, err := WithLock(t.Context(), cache, core.RealClock{}, "c", "u", func(ctx context.Context) (int, error) {
			if err := cache.Do(ctx, "SET", key, "other").Err(); err != nil {
				return 0, err
			}
			select {
			case <-ctx.Done():
				if !errors.Is(context.Cause(ctx), ErrLeaseLost) {
					t.Fatalf("cause %v", context.Cause(ctx))
				}
			case <-time.After(2 * lockHeartbeat):
				t.Fatal("work did not stop on lost ownership")
			}
			return 0, ctx.Err()
		})
		if !errors.Is(err, ErrLeaseLost) || cache.KV[key] != "other" {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = withLedgerLock(t.Context(), cache, core.RealClock{}, "c", "u", 0, func(context.Context) (int, error) { t.Fatal("busy lock acquired"); return 0, nil })
		if !errors.Is(err, ErrLedgerBusy) || !start.Equal(time.Now()) {
			t.Fatal("maintenance waited on a busy lock")
		}
	})
}

func TestIndependentInsertFailures(t *testing.T) {
	out := make([]ReceiptOutcome, 6)
	res := &mongo.InsertManyResult{InsertedIDs: []any{"a", "b"}}
	bulk := mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{
		{WriteError: mongo.WriteError{Index: 0, Code: 11000}},
		{WriteError: mongo.WriteError{Index: 2, Code: 121}},
	}}
	if err := recordInserts(res, bulk, []int{0, 2, 4, 5}, out); err != nil {
		t.Fatal(err)
	}
	if out[0] != (ReceiptOutcome{}) || out[2].Result != Inserted || out[4].Err == nil || out[5].Result != Inserted {
		t.Fatal(out)
	}
	bulk.WriteConcernError = &mongo.WriteConcernError{Code: 64}
	if err := recordInserts(res, bulk, []int{0, 2, 4, 5}, out); err == nil {
		t.Fatal("accepted uncertain insert")
	}
}
