package polarevents

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/domain"
	"dimacron/internal/usage"
	"dimacron/internal/wire"
)

// Exact INVALIDATE_PLAN_SCRIPT from polar_billing_events.ts. The plan-version
// key is persistent; computed credit/account caches are deleted atomically
// only when the version is not older than the stored fence.
const invalidatePlanCacheScript = `
local previous = redis.call('GET', KEYS[1])
if previous and previous > ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[1])
redis.call('DEL', KEYS[2], KEYS[3], KEYS[4], KEYS[5])
return 1
`

// creditPackBillingContextCacheKey mirrors creditPackBillingContextCacheKey
// in billing.ts: sha256(customerId) first 20 hex characters.
func creditPackBillingContextCacheKey(customerID string) string {
	return "billing:credit-packs:context:v1:" + wire.SHA256Hex([]byte(customerID))[:20]
}

func (c *Client) GetCustomerState(ctx context.Context, customerID string) (domain.PolarEntitlementState, error) {
	return c.api().GetCustomerState(ctx, customerID)
}

func (c *Client) GetGraceSubscriptions(
	ctx context.Context,
	customerID string,
	grants []domain.PolarEntitlementGrant,
) ([]domain.PolarEntitlementSubscription, error) {
	return c.api().GetGraceSubscriptions(ctx, customerID, grants)
}

func (c *Client) WritePolarPlan(
	ctx context.Context,
	input domain.PolarPlanWrite,
) (domain.PolarPlanWriteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	store := c.plans()
	updated, found, err := store.ProjectPlan(ctx, input)
	if err != nil {
		return domain.PolarPlanWriteResult{}, err
	}
	if found && updated != nil {
		return domain.PolarPlanWriteResult{
			Applied:        true,
			EffectsPending: updated.PlanEffectsPending,
		}, nil
	}
	current, fallbackFound, err := store.FindOwnerFallback(ctx, input.OwnerID)
	if err != nil {
		return domain.PolarPlanWriteResult{}, err
	}
	if !fallbackFound || current == nil || current.PolarCustomerID != input.PinnedCustomerID {
		return domain.PolarPlanWriteResult{}, &domain.PrerequisiteMissingError{
			Prerequisite: "owner:Polar owner disappeared or customer link changed before plan update",
		}
	}
	if current.PlanTier != input.PlanTier ||
		!sameTimeMillis(current.PlanTierUntil, input.PlanUntil) ||
		current.PlanEffectsPending {
		return domain.PolarPlanWriteResult{}, errors.New(
			"Polar plan projection lost ordering race to divergent or unfinished entitlement; retry fresh state")
	}
	return domain.PolarPlanWriteResult{Applied: false}, nil
}

func sameTimeMillis(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.UnixMilli() == b.UnixMilli()
}

func (c *Client) AdjustUsageRetention(ctx context.Context, channelIDs []string, planTier string) error {
	if c != nil && c.retentionImpl != nil {
		return c.retentionImpl(ctx, channelIDs, planTier)
	}
	if len(channelIDs) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.env == nil || c.env.Mongo == nil {
		return errors.New("Polar Mongo client is not configured")
	}
	db, err := c.env.Mongo.Database(ctx, planProjectionCaller)
	if err != nil {
		return err
	}
	store := usage.NewMongoStore(db)
	return usage.AdjustAiUsageRetention(ctx, store, channelIDs, planTier, c.Now())
}

func (c *Client) InvalidatePolarPlanCache(
	ctx context.Context,
	customerID string,
	twitchAccountIDs []string,
	version string,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.env == nil || c.env.Cache == nil {
		return errors.New("Polar cache client is not configured")
	}
	cache, err := c.env.Cache.Client(ctx, planProjectionCaller)
	if err != nil {
		return err
	}
	if cache == nil {
		return errors.New("Polar cache client is not configured")
	}
	if len(twitchAccountIDs) == 0 {
		return cache.Del(ctx, creditPackBillingContextCacheKey(customerID)).Err()
	}
	billingContextKey := creditPackBillingContextCacheKey(customerID)
	for _, accountID := range twitchAccountIDs {
		keys := []string{
			"twitch:" + accountID + ":ai:credits:plan-version",
			"twitch:" + accountID + ":ai:credits",
			"accounts:twitch:" + accountID + ":data",
			"twitch:accounts",
			billingContextKey,
		}
		if evalErr := cache.Eval(ctx, invalidatePlanCacheScript, keys, version).Err(); evalErr != nil {
			return evalErr
		}
	}
	return nil
}

func (c *Client) ClearPolarPlanEffectsPending(ctx context.Context, ownerID, eventKey string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.plans().ClearPlanEffectsPending(ctx, ownerID, eventKey)
}
