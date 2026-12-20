package usage

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// AdjustRetention runs after the owner's tier is written. Include prior customer
// links and days whose last receipt was already removed by Mongo's TTL monitor.
// The plan projection keeps its pending flag until every lock and write succeeds.
func (l *Ledger) AdjustRetention(ctx context.Context, channels []string, tier string) error {
	tier = ValidTier(tier)
	for _, channel := range channels {
		customers := make(map[string]bool)
		owner, err := FindChannelUser(ctx, l.DB, channel)
		if err != nil {
			return err
		}
		if owner != nil {
			if id, ok := owner.CustomerID.(string); ok && id != "" {
				customers[id] = true
			}
		}
		for _, name := range []string{ReceiptsCollection, DailyCollection, LedgerStatesCollection, DashboardsCollection} {
			var ids []string
			if err := l.coll(name).Distinct(ctx, "customerId", bson.M{"channelID": channel}).Decode(&ids); err != nil {
				return err
			}
			for _, id := range ids {
				customers[id] = true
			}
		}
		for customer := range customers {
			_, err := WithLock(ctx, l.Cache, l.Clock, channel, customer, func(ctx context.Context) (struct{}, error) {
				return struct{}{}, l.retainCustomer(ctx, channel, customer, tier)
			})
			if err != nil {
				return err
			}
		}
		if err := BumpGeneration(ctx, l.Cache, channel); err != nil {
			return err
		}
	}
	return nil
}

func (l *Ledger) retainCustomer(ctx context.Context, channel, customer, tier string) error {
	// A newer projection may have changed the plan while we waited for the lock.
	owner, err := FindChannelUser(ctx, l.DB, channel)
	if err != nil {
		return err
	}
	if owner != nil && ValidTier(owner.PlanTier) != tier {
		return errors.New("retention tier changed during plan projection")
	}
	now := l.now()
	days := RetentionDays(tier)
	floor := now.AddDate(0, 0, -days)
	key := bson.M{"channelID": channel, "customerId": customer}
	if _, err := l.coll(DashboardsCollection).DeleteMany(ctx, key); err != nil {
		return err
	}
	if _, err := l.coll(LedgerStatesCollection).UpdateMany(ctx, key, bson.M{"$max": bson.M{"coverageStart": floor}, "$set": bson.M{"updated_at": now}}); err != nil {
		return err
	}

	retention := func(start string, n int) bson.M {
		expiry := bson.M{"$dateAdd": bson.M{"startDate": start, "unit": "day", "amount": n}}
		return bson.M{"$set": bson.M{"retentionTier": tier, "expiresAt": expiry, "updated_at": now}}
	}
	// Revoke trust before touching receipts. Keep the revision so an interrupted
	// update from before this plan change cannot match a later rebuild.
	daily := l.coll(DailyCollection)
	receipts := l.coll(ReceiptsCollection)
	if _, err := daily.UpdateMany(ctx, key, bson.A{retention("$dayStart", days+1), bson.M{"$unset": bson.A{"aggVer", "aggMinExpiresAt"}}}); err != nil {
		return err
	}
	if _, err := receipts.UpdateMany(ctx, key, bson.A{retention("$occurredAt", days)}); err != nil {
		return err
	}
	expired := bson.M{"channelID": channel, "customerId": customer, "expiresAt": bson.M{"$lte": now}}
	if _, err := receipts.DeleteMany(ctx, expired); err != nil {
		return err
	}
	if _, err := daily.DeleteMany(ctx, expired); err != nil {
		return err
	}
	// The UTC day straddling the cutoff may now have fewer or zero receipts.
	return l.rebuildDay(ctx, channel, customer, tier, utcDayStart(floor))
}
