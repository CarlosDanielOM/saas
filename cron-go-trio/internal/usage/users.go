package usage

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// BillingUser is the users document subset the usage workers read.
type BillingUser struct {
	PlanTier   any `bson:"plan_tier"`
	CustomerID any `bson:"polar_sh_customer_id"`
	Accounts   []struct {
		Type any `bson:"type"`
		ID   any `bson:"id"`
	} `bson:"accounts"`
}

func twitchAccount(channelID string) bson.D {
	return bson.D{{Key: "accounts", Value: bson.D{{Key: "$elemMatch", Value: bson.D{{Key: "type", Value: "twitch"}, {Key: "id", Value: channelID}}}}}}
}

// FindChannelUser returns the user owning a Twitch channel, or nil.
func FindChannelUser(ctx context.Context, db *mongo.Database, channelID string) (*BillingUser, error) {
	var user BillingUser
	err := db.Collection(UsersCollection).FindOne(ctx, twitchAccount(channelID),
		options.FindOne().SetProjection(bson.D{{Key: "plan_tier", Value: 1}, {Key: "polar_sh_customer_id", Value: 1}})).Decode(&user)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// ChannelPlanTier is the receipts worker's plan lookup: pro, premium or free
// (also free when no user owns the channel).
func ChannelPlanTier(ctx context.Context, db *mongo.Database, channelID string) (string, error) {
	user, err := FindChannelUser(ctx, db, channelID)
	if err != nil || user == nil {
		return TierFree, err
	}
	return ValidTier(user.PlanTier), nil
}

// TwitchChannelIDs are the user's distinct Twitch account IDs, in order.
func (u BillingUser) TwitchChannelIDs() []string {
	var out []string
	seen := map[string]bool{}
	for _, account := range u.Accounts {
		if account.Type != "twitch" || !jsTruthy(account.ID, true) {
			continue
		}
		id := jsToString(account.ID)
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// EachBillingUser visits every user with a Polar customer and a Twitch
// account (the backfill sweep population). It returns the number visited.
func EachBillingUser(ctx context.Context, db *mongo.Database, visit func(BillingUser) error) (int, error) {
	nonEmptyString := bson.D{{Key: "$type", Value: "string"}, {Key: "$ne", Value: ""}}
	cursor, err := db.Collection(UsersCollection).Find(ctx, bson.D{
		{Key: "polar_sh_customer_id", Value: nonEmptyString},
		{Key: "accounts", Value: bson.D{{Key: "$elemMatch", Value: bson.D{{Key: "type", Value: "twitch"}, {Key: "id", Value: nonEmptyString}}}}},
	}, options.Find().SetProjection(bson.D{{Key: "accounts", Value: 1}, {Key: "polar_sh_customer_id", Value: 1}, {Key: "plan_tier", Value: 1}}))
	if err != nil {
		return 0, err
	}
	defer cursor.Close(context.WithoutCancel(ctx))
	count := 0
	for cursor.Next(ctx) {
		var user BillingUser
		if err := cursor.Decode(&user); err != nil {
			return count, err
		}
		count++
		if err := visit(user); err != nil {
			return count, err
		}
	}
	return count, cursor.Err()
}
