package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/polar"
	"dimacron/internal/usage"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Only expose the suite's disposable stores to the production plan projection.
type receiptStores struct{ billingCase }

func (s receiptStores) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	return s.DB, ctx.Err()
}
func (s receiptStores) Client(ctx context.Context, _ string) (*redis.Client, error) {
	return s.Redis, ctx.Err()
}

func (b billingCase) receiptRecovery() error {
	ctx := b.ctx
	now := time.Now().UTC().Truncate(time.Millisecond)
	const ch = "604"
	if _, err := b.DB.Collection("users").InsertOne(ctx, billingUser(bson.NewObjectID(), ch, billingCustomer, "free", now.Add(-7*billingDay))); err != nil {
		return err
	}
	enqueue := func(id string, at time.Time, credits float64) string {
		data, _ := json.Marshal(bson.M{"id": id, "channelID": ch, "customerId": billingCustomer, "occurredAt": at, "credits": credits, "category": "tts", "provider": "fish", "source": "ast", "itemized": true})
		return string(data)
	}
	// Cross both the 200-item queue boundary and midnight, then replay everything.
	previous := now.Add(-billingDay)
	var rows []any
	for i := range 401 {
		row := enqueue(fmt.Sprint(i), previous, 0.125)
		rows = append(rows, row)
		if i%40 == 0 {
			rows = append(rows, row)
		}
	}
	rows = append(rows, enqueue("today", now, 0.5))
	for range 2 {
		if err := b.Redis.RPush(ctx, billingReceiptQ, rows...).Err(); err != nil {
			return err
		}
		if err := b.Once(ctx, map[string]string{"AI_USAGE_RECEIPTS_BATCH_SIZE": "500"}); err != nil {
			return err
		}
		if err := errors.Join(
			b.absent(billingReceiptQ, usage.ReceiptProcessingKey),
			b.count(usage.ReceiptsCollection, bson.M{"channelID": ch}, 402),
			b.count(usage.ReceiptsCollection, bson.M{"aggPending": bson.M{"$exists": true}}, 0),
			b.count(usage.DailyCollection, bson.M{"channelID": ch, "date": previous.Format(time.DateOnly), "spentCredits": 50.125, "transactionCount": 401}, 1),
			b.count(usage.DailyCollection, bson.M{"channelID": ch, "date": now.Format(time.DateOnly), "spentCredits": 0.5}, 1),
		); err != nil {
			return fmt.Errorf("cross-day replay: %w", err)
		}
	}
	// Fail after insertion but before publishing a daily summary. A quiet queue
	// must still repair the day, even with no later receipt to trigger a rebuild.
	validator := func(rule bson.M) error {
		return b.DB.RunCommand(ctx, bson.D{{Key: "collMod", Value: usage.DailyCollection}, {Key: "validator", Value: rule}}).Err()
	}
	if err := validator(bson.M{"channelID": bson.M{"$ne": ch}}); err != nil {
		return err
	}
	input := usage.BackfillInput{ChannelID: ch, CustomerID: billingCustomer, PlanTier: "free", Now: now, CoverageStart: previous.Add(-billingDay), RebuildStart: now, Transactions: []usage.Transaction{{ID: "out-of-range", OccurredAt: usage.ISO(previous), Credits: 0.375, Category: "tts", EntryKind: "usage"}}}
	ledger := usage.NewLedger(b.DB, b.Redis, core.RealClock{})
	if err := ledger.Backfill(ctx, input); err == nil {
		return errors.New("expected failed rollup")
	}
	if err := validator(bson.M{}); err != nil {
		return err
	}
	if err := b.count(usage.ReceiptsCollection, bson.M{"entryId": "out-of-range", "aggPending": bson.M{"$type": "string"}}, 1); err != nil {
		return err
	}
	if err := b.Injected(ctx, nil, nil, func(e *core.Env) { e.Clock = billingClock{e.Clock, now.Add(time.Minute)} }); err != nil {
		return err
	}
	for range 2 {
		if err := errors.Join(
			b.count(usage.ReceiptsCollection, bson.M{"aggPending": bson.M{"$exists": true}}, 0),
			b.count(usage.DailyCollection, bson.M{"channelID": ch, "date": previous.Format(time.DateOnly), "spentCredits": 50.5, "transactionCount": 402}, 1),
		); err != nil {
			return fmt.Errorf("silent repair: %w", err)
		}
		if err := ledger.Backfill(ctx, input); err != nil {
			return err
		}
	}
	if err := b.verifyRollup(ledger, now); err != nil {
		return err
	}
	return b.retentionBoundary()
}

func (b billingCase) retentionBoundary() error {
	ctx := b.ctx
	// Place the simulated cutoff ahead of the server clock so the TTL monitor
	// cannot remove the fixtures before the projection does.
	now := time.Now().UTC().Truncate(billingDay).Add(36 * time.Hour)
	cutoff := now.Add(-30 * billingDay)
	stores := receiptStores{b}
	clock := billingClock{core.RealClock{}, now}
	deps := polar.New(&core.Env{Clock: clock, Mongo: stores, Redis: stores, Vars: core.MapVars{}}, "PolarPlanProjection")
	const ch = "605"
	if _, err := b.DB.Collection("users").InsertOne(ctx, billingUser(bson.NewObjectID(), ch, billingCustomer, "premium", cutoff)); err != nil {
		return err
	}
	ledger := usage.NewLedger(b.DB, b.Redis, clock)
	for i, customer := range []string{billingCustomer, "previous-customer"} {
		for j := 0; j < 2-i; j++ {
			at := cutoff.Add(time.Duration(j) * time.Hour)
			row := usage.QueuedReceipt{ChannelID: ch, CustomerID: customer, Transaction: usage.Transaction{ID: fmt.Sprint(j), OccurredAt: usage.ISO(at), Credits: 3, EntryKind: "usage", Category: "tts"}}
			if _, err := ledger.PersistReceipt(ctx, row, "premium"); err != nil {
				return err
			}
		}
	}
	if _, err := b.DB.Collection("users").UpdateOne(ctx, bson.M{"accounts.id": ch}, bson.M{"$set": bson.M{"plan_tier": "free"}}); err != nil {
		return err
	}
	for range 2 {
		if err := deps.AdjustRetention(ctx, []string{ch}, "free"); err != nil {
			return err
		}
		if err := errors.Join(
			b.count(usage.ReceiptsCollection, bson.M{"channelID": ch}, 1),
			b.count(usage.DailyCollection, bson.M{"channelID": ch}, 1),
			b.count(usage.DailyCollection, bson.M{"channelID": ch, "customerId": billingCustomer, "spentCredits": 3, "transactionCount": 1, "retentionTier": "free", "expiresAt": now.Add(time.Hour)}, 1),
		); err != nil {
			return fmt.Errorf("retention boundary: %w", err)
		}
	}
	return nil
}

// Verify both sides of the trust boundary in one process. A prior worker
// may have stopped between an unmarked legacy insert and its daily rebuild.
func (b billingCase) verifyRollup(ledger *usage.Ledger, now time.Time) error {
	const ch = "606"
	day := now.Format(time.DateOnly)
	key := bson.M{"channelID": ch, "customerId": billingCustomer, "date": day}
	ctx := b.ctx
	daily := b.DB.Collection(usage.DailyCollection)
	makeReceipt := func(id string, credits float64, kind string) usage.QueuedReceipt {
		return usage.QueuedReceipt{ChannelID: ch, CustomerID: billingCustomer, Transaction: usage.Transaction{
			ID: id, OccurredAt: usage.ISO(now), Credits: credits, Category: "tts", EntryKind: kind,
		}}
	}
	if _, err := ledger.PersistReceipt(ctx, makeReceipt("one", 0.1, "usage"), "free"); err != nil {
		return err
	}
	if _, err := daily.UpdateOne(ctx, key, bson.M{"$set": bson.M{"aggVer": "prior-process", "spentCredits": 999}}); err != nil {
		return err
	}
	rows := []usage.QueuedReceipt{
		makeReceipt("two", 0.2, "usage"), makeReceipt("two", 900, "usage"), makeReceipt("zero", 0, "usage"),
		makeReceipt("debit", 2, "adjustment"), makeReceipt("grant", -5, "adjustment"),
	}
	check := func(want float64, n int) error {
		var row struct {
			Spent      float64                              `bson:"spentCredits"`
			Granted    float64                              `bson:"grantedCredits"`
			Net        float64                              `bson:"netConsumedCredits"`
			Count      int                                  `bson:"transactionCount"`
			Categories map[string]struct{ Credits float64 } `bson:"categories"`
		}
		if err := daily.FindOne(ctx, key).Decode(&row); err != nil {
			return err
		}
		if row.Count != n || row.Granted != 5 || math.Abs(row.Spent-want) > 1e-12 || math.Abs(row.Net-(want-3)) > 1e-12 || math.Abs(row.Categories["tts"].Credits-want) > 1e-12 {
			return errors.New("wrong mixed credit totals")
		}
		return nil
	}
	for range 2 {
		results, err := ledger.PersistReceipts(ctx, ch, billingCustomer, "free", rows)
		if err != nil {
			return err
		}
		if len(results) != len(rows) || results[1].Result != usage.Duplicate {
			return errors.New("duplicate ordering")
		}
		for _, result := range results {
			if result.Err != nil {
				return result.Err
			}
		}
		if err := check(0.3, 2); err != nil {
			return err
		}
	}
	// Reject any replacement with a different document id on the warm update.
	var before struct {
		ID bson.ObjectID `bson:"_id"`
	}
	if err := daily.FindOne(ctx, key).Decode(&before); err != nil {
		return err
	}
	if _, err := ledger.PersistReceipt(ctx, makeReceipt("three", 0.3, "usage"), "free"); err != nil {
		return err
	}
	if err := b.count(usage.DailyCollection, bson.M{"_id": before.ID}, 1); err != nil {
		return err
	}
	return check(0.6, 3)
}
