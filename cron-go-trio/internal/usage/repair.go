package usage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type pendingDay struct {
	Channel      string `bson:"channelID"`
	Customer     string `bson:"customerId"`
	Date         string `bson:"aggDay"`
	SkipCustomer bool   `bson:"-"`
}

func (p pendingDay) cursor() string {
	data, _ := json.Marshal(p)
	return string(data)
}

// Seek past the entire day, including when thousands of its receipts are
// still pending. The index prefix also supplies the sort order.
func (l *Ledger) nextPending(ctx context.Context, after pendingDay, cutoff time.Time) (pendingDay, error) {
	filter := bson.M{"aggPending": bson.M{"$type": "string"}, "updated_at": bson.M{"$lte": cutoff}}
	if after != (pendingDay{}) {
		later := bson.A{
			bson.M{"channelID": after.Channel, "customerId": bson.M{"$gt": after.Customer}},
			bson.M{"channelID": bson.M{"$gt": after.Channel}},
		}
		if !after.SkipCustomer {
			later = append(later, bson.M{"channelID": after.Channel, "customerId": after.Customer, "aggDay": bson.M{"$gt": after.Date}})
		}
		filter["$or"] = later
	}
	order := bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}, {Key: "aggDay", Value: 1}}
	var day pendingDay
	err := l.coll(ReceiptsCollection).FindOne(ctx, filter, options.FindOne().SetHint(pendingIndex).SetSort(order).
		SetProjection(bson.M{"_id": 0, "channelID": 1, "customerId": 1, "aggDay": 1})).Decode(&day)
	return day, err
}

// RepairPending visits at most limit stale days. Persist the returned cursor
// even on failure so a busy or broken customer cannot starve the next one.
func (l *Ledger) RepairPending(ctx context.Context, after string, limit int) (string, error) {
	if limit <= 0 {
		return after, nil
	}
	var pos pendingDay
	if after != "" {
		if err := json.Unmarshal([]byte(after), &pos); err != nil {
			return "", err
		}
	}
	cutoff := l.now().Add(-30 * time.Second)
	var firstErr error
	for visited := range limit {
		if err := ctx.Err(); err != nil {
			return after, err
		}
		target, err := l.nextPending(ctx, pos, cutoff)
		if visited == 0 && after != "" && errors.Is(err, mongo.ErrNoDocuments) {
			// Start a new rotation without wasting a maintenance interval.
			target, err = l.nextPending(ctx, pendingDay{}, cutoff)
		}
		if errors.Is(err, mongo.ErrNoDocuments) {
			return "", firstErr
		}
		if err != nil {
			return after, err
		}
		day, err := time.Parse(time.DateOnly, target.Date)
		if err == nil {
			_, err = withLedgerLock(ctx, l.Cache, l.Clock, target.Channel, target.Customer, 0, func(ctx context.Context) (struct{}, error) {
				tier, err := ChannelPlanTier(ctx, l.DB, target.Channel)
				if err != nil {
					return struct{}{}, err
				}
				if err := l.markDashboardsDirty(ctx, target.Channel, target.Customer); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, l.repairDay(ctx, target.Channel, target.Customer, tier, day, true)
			})
		}
		target.SkipCustomer = errors.Is(err, ErrLedgerBusy)
		pos, after = target, target.cursor()
		if err != nil && !target.SkipCustomer && firstErr == nil {
			firstErr = err
		}
	}
	return after, firstErr
}
