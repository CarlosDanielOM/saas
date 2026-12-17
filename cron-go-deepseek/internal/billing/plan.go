// Package billing holds shared Polar billing constants, account plan lookup
// and Free monthly credit reset calculations ported from dimabot's billing.ts,
// free_credit_reset.ts and free_credit_reset_usage.ts.
package billing

import (
	"context"
	"errors"

	"dimacron/internal/doc"
	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// AI credit limits and meter ID from billing.ts / referral.ts.
const (
	AICreditsMeterID      = "5103e79b-fd74-4ba8-a287-f95574f9addf"
	AICreditsFreeLimit    = 25_000
	AICreditsPremiumLimit = 200_000
	AICreditsProLimit     = 800_000

	ProductFreeID    = "fccf0669-adab-447d-89c8-d77d8b83bea5"
	ProductPremiumID = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	ProductProID     = "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"

	usersCollection = "users"
	planCaller      = "billing.Plan"
)

// Plan returns a channel owner's current plan tier ("free", "premium" or
// "pro") from the users collection, matching the TS direction:
//
//	UsersSchema.findOne({ accounts: { $elemMatch: { type: 'twitch', id } } })
//	  .select('plan_tier').lean()
//
// A missing user or unknown tier is free; database errors are returned and
// never downgraded to free.
func Plan(ctx context.Context, env *platform.Env, channelID string) (string, error) {
	if env == nil || env.Mongo == nil {
		return "", errors.New("billing: Mongo client is not configured")
	}
	db, err := env.Mongo.Database(ctx, planCaller)
	if err != nil {
		return "", err
	}
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{
		"type": "twitch",
		"id":   channelID,
	}}}
	var raw bson.M
	err = db.Collection(usersCollection).FindOne(
		ctx,
		filter,
		options.FindOne().SetProjection(bson.M{"plan_tier": 1}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return "free", nil
		}
		return "", err
	}
	return NormalizePlanTier(doc.Get(raw, "plan_tier")), nil
}

// NormalizePlanTier maps any stored value to the three plan tiers; only an
// exact pro or premium string keeps a paid plan, everything else is free.
func NormalizePlanTier(value any) string {
	plan, _ := value.(string)
	switch plan {
	case "pro":
		return "pro"
	case "premium":
		return "premium"
	default:
		return "free"
	}
}

// CreditLimitForPlan returns AI_CREDIT_LIMITS[tier], defaulting to free.
func CreditLimitForPlan(plan string) int64 {
	switch plan {
	case "premium":
		return AICreditsPremiumLimit
	case "pro":
		return AICreditsProLimit
	default:
		return AICreditsFreeLimit
	}
}

// IncludesPolarPlanCredits mirrors includesPolarPlanCredits. A missing list
// returns true (baseline optional chaining with ?? true); any Free, Premium or
// Pro product subscription means Polar already cycles the plan allowance.
func IncludesPolarPlanCredits(subscriptions []any) bool {
	if subscriptions == nil {
		return true
	}
	for _, subscription := range subscriptions {
		product := doc.Get(subscription, "product_id")
		if product == nil {
			product = doc.Get(subscription, "productId")
		}
		id, ok := product.(string)
		if !ok {
			continue
		}
		switch id {
		case ProductFreeID, ProductPremiumID, ProductProID:
			return true
		}
	}
	return false
}
