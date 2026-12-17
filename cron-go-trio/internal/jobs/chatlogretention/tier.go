package chatlogretention

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const userLookupTimeout = 5 * time.Second

// UserLookup fetches a channel owner's billing fields from MongoDB.
type UserLookup interface {
	FindByTwitchChannelID(ctx context.Context, channelID string) (billing.User, bool, error)
}

// TierClient is the shared billing.Client method used to compute retention tier.
type TierClient interface {
	ChatRetentionPlanTier(ctx context.Context, user billing.User, now time.Time) (string, error)
}

type mongoUserLookup struct {
	users *mongo.Collection
}

func newMongoUserLookup(db *mongo.Database) UserLookup {
	return &mongoUserLookup{users: db.Collection("users")}
}

// ChannelOwnerFilter matches the Mongo query in chat_log_retention_tier.ts.
func ChannelOwnerFilter(channelID string) bson.D {
	return bson.D{
		{Key: "accounts", Value: bson.D{
			{Key: "$elemMatch", Value: bson.D{
				{Key: "type", Value: "twitch"},
				{Key: "id", Value: channelID},
			}},
		}},
	}
}

func (l *mongoUserLookup) FindByTwitchChannelID(ctx context.Context, channelID string) (billing.User, bool, error) {
	lookupCtx, cancel := context.WithTimeout(ctx, userLookupTimeout)
	defer cancel()

	opts := options.FindOne().SetProjection(bson.D{
		{Key: "_id", Value: 1},
		{Key: "plan_tier", Value: 1},
		{Key: "plan_tier_until", Value: 1},
		{Key: "polar_sh_customer_id", Value: 1},
		{Key: "polar_plan_event_key", Value: 1},
	})
	var raw bson.M
	err := l.users.FindOne(lookupCtx, ChannelOwnerFilter(channelID), opts).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return billing.User{}, false, nil
	}
	if err != nil {
		return billing.User{}, false, err
	}
	return parseBillingUser(raw), true, nil
}

func parseBillingUser(raw bson.M) billing.User {
	return billing.User{
		ExternalID:   shared.FormatDocumentID(raw["_id"]),
		CustomerID:   doc.String(raw, "polar_sh_customer_id"),
		PlanTier:     doc.String(raw, "plan_tier"),
		PlanEventKey: doc.String(raw, "polar_plan_event_key"),
		PlanUntil:    doc.Time(raw, "plan_tier_until"),
	}
}

// ResolveChannelRetentionTier looks up the channel owner in Mongo and delegates
// live subscription & tier resolution to shared billing.Client. A channel with
// no known user is free; any Mongo or Polar error is returned so the channel is skipped.
func ResolveChannelRetentionTier(ctx context.Context, lookup UserLookup, billingClient TierClient, channelID string, now time.Time) (string, error) {
	user, found, err := lookup.FindByTwitchChannelID(ctx, channelID)
	if err != nil {
		return "", err
	}
	if !found {
		return billing.Free, nil
	}
	return billingClient.ChatRetentionPlanTier(ctx, user, now)
}
