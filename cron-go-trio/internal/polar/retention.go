package polar

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// AI usage collections (mongoose pluralized model names).
const (
	UsageDashboardsCollection = "ai_usage_dashboards"
	UsageLedgerStates         = "ai_usage_ledger_states"
	UsageReceipts             = "ai_usage_receipts"
	UsageDailies              = "ai_usage_dailies"
)

// RetentionDays mirrors getAiUsageRetentionDays with validTier.
func RetentionDays(tier string) int {
	switch tier {
	case billing.Pro:
		return 90
	case billing.Premium:
		return 60
	}
	return 30
}

func validTier(tier string) string {
	if tier == billing.Premium || tier == billing.Pro {
		return tier
	}
	return billing.Free
}

// RetentionPipeline recomputes expiry from a document date; mongoose appends
// its updated_at stage to pipeline updates.
func RetentionPipeline(tier, startField string, days int, now time.Time) bson.A {
	return bson.A{
		bson.M{"$set": bson.D{
			{Key: "retentionTier", Value: tier},
			{Key: "expiresAt", Value: bson.D{{Key: "$dateAdd", Value: bson.D{{Key: "startDate", Value: startField}, {Key: "unit", Value: "day"}, {Key: "amount", Value: int32(days)}}}}},
		}},
		bson.M{"$set": bson.M{"updated_at": now}},
	}
}

// AdjustUsageRetention ports adjustAiUsageRetention for a plan change.
func AdjustUsageRetention(ctx context.Context, database func(context.Context) (*mongo.Database, error), now time.Time, channelIDs []string, tierInput string) error {
	if len(channelIDs) == 0 {
		return nil
	}
	db, err := database(ctx)
	if err != nil {
		return err
	}
	now = Millis(now)
	tier := validTier(tierInput)
	days := RetentionDays(tier)
	in := bson.M{"channelID": bson.M{"$in": channelIDs}}
	if _, err := db.Collection(UsageDashboardsCollection).DeleteMany(ctx, in); err != nil {
		return err
	}
	floor := now.Add(-time.Duration(days) * 24 * time.Hour)
	if _, err := db.Collection(UsageLedgerStates).UpdateMany(ctx, in, bson.M{"$max": bson.M{"coverageStart": floor}, "$set": bson.M{"updated_at": now}}); err != nil {
		return err
	}
	if _, err := db.Collection(UsageReceipts).UpdateMany(ctx, in, RetentionPipeline(tier, "$occurredAt", days, now)); err != nil {
		return err
	}
	if _, err := db.Collection(UsageDailies).UpdateMany(ctx, in, RetentionPipeline(tier, "$dayStart", days+1, now)); err != nil {
		return err
	}
	expired := bson.M{"channelID": bson.M{"$in": channelIDs}, "expiresAt": bson.M{"$lte": now}}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, name := range []string{UsageReceipts, UsageDailies} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = db.Collection(name).DeleteMany(ctx, expired)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
