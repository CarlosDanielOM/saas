package polar

import (
	"context"
	"errors"
	"slices"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
)

const stateChanged = "billing.customer.state.changed"

var planProducts = []string{billing.FreeProductID, billing.PremiumProductID, billing.ProProductID}

func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.UnixMilli() == b.UnixMilli()
}

// Plan ports applyPolarPlanDomainEvent.
func (d *Deps) Plan(ctx context.Context, e domain.Event) error {
	if e.Source != Source || !slices.Contains(PlanEventTypes, e.Type) {
		return nil
	}
	p := e.Payload
	// One-time credit/gift orders are not subscription entitlement signals.
	if e.Type == "billing.order.paid" && !slices.Contains(planProducts, str(p["productId"])) {
		return nil
	}
	owner, err := d.Owner(ctx, e)
	if err != nil {
		return err
	}
	customerID := str(p["customerId"])
	if v, ok := p["customerId"]; !ok || v == nil {
		if e.Subject["kind"] == "customer" {
			customerID = str(e.Subject["id"])
		}
	}
	if customerID == "" || owner.CustomerID != "" && owner.CustomerID != customerID {
		return errors.New("Polar plan customer does not match its pinned owner")
	}
	// Version by lookup start, not delivery time: an old webhook reads current
	// authority and an older in-flight lookup cannot overwrite a later one.
	observedAt := Millis(d.Now())
	if e.Type == stateChanged && !owner.PlanEffectsPending && (owner.PlanUntil == nil || owner.PlanUntil.After(observedAt)) {
		if subs, grants, ok := PayloadEntitlements(p); ok {
			fp, err := Fingerprint(subs, grants)
			if err != nil {
				return err
			}
			if owner.Fingerprint != nil && *owner.Fingerprint == fp {
				return nil
			}
		}
	}
	state, err := d.CustomerState(ctx, customerID)
	if err != nil {
		return err
	}
	plan, err := ResolvePlan(ctx, state, customerID, observedAt, d.Grace)
	if err != nil {
		return err
	}
	// A meter-only snapshot does not prove that a legacy/manual paid tier was
	// Polar-managed; subscription lifecycle events still reconcile or revoke it.
	if e.Type == stateChanged && owner.PlanTier != billing.Free && owner.PlanEventKey == "" && plan.Tier == billing.Free {
		return nil
	}
	fp, err := Fingerprint(state.Subscriptions, state.Grants)
	if err != nil {
		return err
	}
	_, err = d.projectPlan(ctx, owner, plan, observedAt, e.EventKey, customerID, fp)
	return err
}

func (d *Deps) projectPlan(ctx context.Context, owner *User, plan Entitlement, observedAt time.Time, eventKey, customerID, fingerprint string) (bool, error) {
	needsEffects := owner.PlanEffectsPending || owner.PlanTier != plan.Tier || !sameInstant(owner.PlanUntil, plan.Until)
	updated, err := d.Users.ProjectPlan(ctx, PlanWrite{OwnerID: owner.ID, CustomerID: owner.CustomerID, ObservedAt: observedAt,
		EventKey: eventKey, Tier: plan.Tier, Until: plan.Until, Fingerprint: fingerprint, SetPending: needsEffects})
	if err != nil {
		return false, err
	}
	if updated == nil {
		current, err := d.Users.FindByID(ctx, owner.ID, false)
		if err != nil {
			return false, err
		}
		if current == nil || current.CustomerID != owner.CustomerID {
			return false, domain.Missing("owner:Polar owner disappeared or customer link changed before plan update")
		}
		if current.PlanTier != plan.Tier || !sameInstant(current.PlanUntil, plan.Until) || current.PlanEffectsPending {
			return false, errors.New("Polar plan projection lost ordering race to divergent or unfinished entitlement; retry fresh state")
		}
		return false, nil
	}
	// Keep the pending bit until retention and every cache invalidation succeed.
	if !needsEffects && !updated.PlanEffectsPending {
		return true, nil
	}
	channels := owner.TwitchAccountIDs()
	if len(channels) > 0 {
		if err := d.AdjustRetention(ctx, channels, plan.Tier); err != nil {
			return false, err
		}
	}
	if len(channels) == 0 {
		if err := d.PlanCache.Del(ctx, billing.CreditPackBillingContextCacheKey(customerID)); err != nil {
			return false, err
		}
	}
	version := billing.PlanCacheVersion(observedAt, eventKey)
	for _, id := range channels {
		keys := []string{billing.PlanCacheFenceKey(id), CreditsKey(id), AccountDataKey(id), AccountsListKey, billing.CreditPackBillingContextCacheKey(customerID)}
		if _, err := d.PlanCache.Eval(ctx, InvalidatePlanScript, keys, version); err != nil {
			return false, err
		}
	}
	if err := d.Users.ClearPending(ctx, owner.ID, eventKey); err != nil {
		return false, err
	}
	return true, nil
}
