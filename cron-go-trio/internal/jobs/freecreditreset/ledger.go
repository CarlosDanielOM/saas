package freecreditreset

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/freereset"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type account struct {
	Type string `bson:"type"`
	ID   string `bson:"id"`
}

type user struct {
	ID       bson.ObjectID     `bson:"_id"`
	Tier     string            `bson:"plan_tier"`
	Customer string            `bson:"polar_sh_customer_id"`
	Created  time.Time         `bson:"created_at"`
	Accounts []account         `bson:"accounts"`
	Previous *freereset.Record `bson:"free_credit_reset"`
}

func (u user) channel() string {
	for _, a := range u.Accounts {
		if a.Type == "twitch" && a.ID != "" {
			return a.ID
		}
	}
	return ""
}

type ledger interface {
	list(context.Context, *bson.ObjectID, int, time.Time) ([]user, error)
	claim(context.Context, user, freereset.Record) (bool, error)
	eligible(context.Context, user, string) (bool, error)
	complete(context.Context, user, string, bool, time.Time) (bool, error)
}

type mongoLedger struct{ users *mongo.Collection }

func (l mongoLedger) list(ctx context.Context, last *bson.ObjectID, size int, now time.Time) ([]user, error) {
	query := bson.M{
		"plan_tier":            billing.Free,
		"polar_sh_customer_id": bson.M{"$exists": true, "$nin": bson.A{nil, ""}},
		"created_at":           bson.M{"$lte": now},
	}
	if last != nil {
		query["_id"] = bson.M{"$gt": *last}
	}
	cursor, err := l.users.Find(ctx, query, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(size)).
		SetProjection(bson.M{"_id": 1, "plan_tier": 1, "polar_sh_customer_id": 1, "created_at": 1, "accounts.type": 1, "accounts.id": 1, "free_credit_reset": 1}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var page []user
	if err = cursor.All(ctx, &page); err != nil {
		return nil, err
	}
	return page, nil
}

func (l mongoLedger) set(ctx context.Context, filter, fields bson.M) (bool, error) {
	result, err := l.users.UpdateOne(ctx, filter, bson.M{"$set": fields})
	return err == nil && result.ModifiedCount == 1, err
}

func (l mongoLedger) claim(ctx context.Context, u user, record freereset.Record) (bool, error) {
	filter := bson.M{"_id": u.ID, "plan_tier": billing.Free}
	if record.Status == "initialized" {
		filter["free_credit_reset"] = bson.M{"$exists": false}
	} else {
		filter["polar_sh_customer_id"] = u.Customer
		filter["free_credit_reset.periodStart"] = bson.M{"$lt": record.PeriodStart}
		filter["free_credit_reset.status"] = bson.M{"$ne": "pending"}
	}
	return l.set(ctx, filter, bson.M{"free_credit_reset": record, "updated_at": record.UpdatedAt})
}

func pending(u user, id string) bson.M {
	return bson.M{"_id": u.ID, "free_credit_reset.status": "pending", "free_credit_reset.externalId": id}
}

func (l mongoLedger) eligible(ctx context.Context, u user, id string) (bool, error) {
	filter := pending(u, id)
	filter["plan_tier"] = billing.Free
	filter["polar_sh_customer_id"] = u.Customer
	err := l.users.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (l mongoLedger) complete(ctx context.Context, u user, id string, zero bool, at time.Time) (bool, error) {
	filter := pending(u, id)
	// An accepted financial event must be acknowledged even after a plan change.
	if zero {
		filter["plan_tier"] = billing.Free
	}
	return l.set(ctx, filter, bson.M{"free_credit_reset.status": "completed", "free_credit_reset.updatedAt": at,
		"free_credit_reset.completedAt": at, "updated_at": at})
}
