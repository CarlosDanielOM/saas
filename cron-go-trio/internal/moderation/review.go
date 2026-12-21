package moderation

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var errReviewProviderFailed = errors.New("moderation review provider failed")

func isProviderFailure(status string) bool {
	switch status {
	case "timeout", "rate_limited", "unavailable", "invalid_response", "invalid_configuration":
		return true
	default:
		return false
	}
}

func (c *Client) balance(ctx context.Context, owner any, channel string) (bool, string) {
	const unavailable = "credits_unavailable"
	if !Paid(doc.String(owner, "plan_tier")) || doc.String(owner, "polar_sh_customer_id") == "" {
		return false, unavailable
	}
	exhausted, err := c.billing.Exhausted(ctx, channel)
	if err != nil {
		return false, unavailable
	}
	if exhausted {
		return false, "quota_exhausted"
	}
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	id := doc.String(owner, "_id")
	if oid, ok := doc.Get(owner, "_id").(bson.ObjectID); ok {
		id = oid.Hex()
	}
	user := billing.User{CustomerID: doc.String(owner, "polar_sh_customer_id"), PlanTier: doc.String(owner, "plan_tier"), ExternalID: id}
	credits, err := c.billing.GetCredits(ctx, user, channel, true)
	if err != nil {
		return false, unavailable
	}
	if credits.Status == "exhausted" {
		return false, "quota_exhausted"
	}
	return credits.Available && credits.Status == "available" && credits.Balance > 0, unavailable
}

func (c *Client) review(ctx context.Context, d, owner, settings any) (Result, bson.M) {
	spam := IsSpamDecision(d)
	source := doc.String(d, "reviewSource")
	included := spam && source == "first_message"
	tier := doc.String(owner, "plan_tier")
	channel := doc.String(d, "channelID")
	model := SemanticModel
	result := fallback("policy_changed", model)
	var credits bool
	if PolicyActive(settings, d) {
		if !spam && !Paid(tier) {
			result = fallback("plan_required", model)
		} else {
			var status string
			if !included {
				credits, status = c.balance(ctx, owner, channel)
			}
			if spam {
				model = reviewModel(source, tier, credits)
			}
			if !spam && !credits {
				result = fallback(status, model)
			} else {
				broadcaster := ""
				for _, account := range doc.Array(owner, "accounts") {
					if doc.String(account, "type") == "twitch" && doc.String(account, "id") == channel {
						broadcaster = doc.String(account, "name")
						break
					}
				}
				result = c.evaluate(ctx, d, model, broadcaster)
			}
		}
	}
	reviewed := result.Status == "completed" || result.Status == "uncertain"
	billable := credits && !included && (model == ClassifierModel || !spam) && reviewed
	customer := doc.String(owner, "polar_sh_customer_id")
	tracked := included && reviewed && result.Cost > 0 && customer != ""
	tokens := 0
	if billable {
		tokens = result.InputTokens
	} else if !tracked {
		customer = ""
	}
	price := charge(doc.String(d, "_id"), customer, tokens, tracked)
	// The logo banner discount is decided now, when the review ran; the charge
	// is sent later at list price with this flag.
	price["brandBannerEligible"] = c.brandBanner(ctx, channel, doc.Float(price, "credits"))
	return result, price
}

// brandBanner reads the logo banner discount only for a price the rounded-up
// discount can lower.
func (c *Client) brandBanner(ctx context.Context, channel string, credits float64) bool {
	if credits <= 0 || !billing.DiscountCanSave(credits) {
		return false
	}
	if reader, ok := c.billing.(interface {
		BrandBannerEligible(context.Context, string) bool
	}); ok {
		return reader.BrandBannerEligible(ctx, channel)
	}
	return false
}

func audit(result Result, latency int64) bson.M {
	var scores any
	if result.Scores != nil {
		scores = result.Scores
	}
	return bson.M{"scores": scores, "model": result.Model, "provider": result.Provider, "providerRequestID": result.RequestID,
		"inputTokens": doc.NumberValue(float64(result.InputTokens)), "cost": doc.NumberValue(result.Cost), "latencyMs": doc.NumberValue(float64(latency))}
}

func (c *Client) finish(ctx context.Context, d bson.D, start time.Time) error {
	_, err := c.finishResult(ctx, d, start)
	return err
}

func (c *Client) finishResult(ctx context.Context, d bson.D, start time.Time) (Result, error) {
	channel := doc.String(d, "channelID")
	owner, err := c.owner(ctx, channel)
	if err != nil {
		return Result{}, err
	}
	settings, err := decode(c.db.Collection("channel_moderation_settings").FindOne(ctx, bson.M{"channelID": channel}))
	if err != nil {
		return Result{}, err
	}
	result, price := c.review(ctx, d, owner, settings)
	id := doc.Get(d, "_id")
	now := c.now()
	fields := audit(result, now.Sub(start).Milliseconds())
	fields["verdict"], fields["status"], fields["charge"], fields["state"] = result.Verdict, result.Status, price, "completed"
	update, err := c.decisions().UpdateOne(ctx, bson.M{"_id": id, "state": "processing", "deadline": bson.M{"$gt": now}}, bson.M{"$set": fields})
	if err != nil {
		return result, err
	}
	if update.ModifiedCount == 0 {
		// A late answer is audit-only. Do not overwrite a timeout or add a charge.
		_, err = c.decisions().UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": audit(result, c.now().Sub(start).Milliseconds())})
	}
	return result, err
}

func (c *Client) NextDecision(ctx context.Context) error {
	d, err := c.claim(ctx, c.decisions())
	if err != nil || d == nil {
		return err
	}
	endItem := core.BeginWorkerItem(c.env, doc.Time(d, "createdAt"))
	start := c.now()
	result, finishErr := c.finishResult(ctx, d, start)
	if finishErr != nil {
		_, err = c.decisions().UpdateOne(ctx, bson.M{"_id": doc.Get(d, "_id"), "state": "processing"},
			bson.M{"$set": bson.M{"state": "completed", "verdict": "uncertain", "status": "unavailable", "latencyMs": doc.NumberValue(float64(c.now().Sub(start).Milliseconds()))}})
		endItem(finishErr)
		return err
	}
	if isProviderFailure(result.Status) {
		endItem(errReviewProviderFailed)
	} else {
		endItem(nil)
	}
	return nil
}
