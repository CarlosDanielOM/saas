package domain

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type polarPlanHandler struct {
	deps PolarBillingDeps
}

type polarCreditsHandler struct {
	deps PolarBillingDeps
}

type polarRewardsHandler struct {
	deps PolarBillingDeps
}

// NewPolarPlanHandler ports the polar-plan-v1 consumer handler from
// polar_billing_events.ts (applyPolarPlanDomainEvent).
func NewPolarPlanHandler(deps PolarBillingDeps) Handler {
	return &polarPlanHandler{deps: deps}
}

// NewPolarCreditsHandler ports the polar-credits-v1 consumer handler from
// polar_billing_events.ts (applyPolarCreditsDomainEvent).
func NewPolarCreditsHandler(deps PolarBillingDeps) Handler {
	return &polarCreditsHandler{deps: deps}
}

// NewPolarRewardsHandler ports the polar-rewards-v1 consumer handler from
// polar_billing_events.ts (applyPolarRewardDomainEvent).
func NewPolarRewardsHandler(deps PolarBillingDeps) Handler {
	return &polarRewardsHandler{deps: deps}
}

func (h *polarPlanHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "polar-webhook" || !polarPlanEventType(event.Type) {
		return nil
	}
	if event.Type == "billing.order.paid" {
		productValue, _ := lookupField(event.Payload, "productId")
		if !polarKnownPlanProduct(productValue) {
			return nil
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil || h.deps == nil {
		return errors.New("Polar billing dependencies are unavailable")
	}
	owner, err := h.deps.GetOwner(ctx, event)
	if err != nil {
		return err
	}
	customerID, ok := polarPayloadCustomerID(event)
	if !ok || customerID == "" || (owner.PolarCustomerID != "" && owner.PolarCustomerID != customerID) {
		return errors.New("Polar plan customer does not match its pinned owner")
	}
	observedAt := h.deps.Now()
	if event.Type == "billing.customer.state.changed" {
		activeRaw, activeExists := lookupField(event.Payload, "activeSubscriptions")
		grantedRaw, grantedExists := lookupField(event.Payload, "grantedBenefits")
		active, activeOK := arrayValues(activeRaw)
		grants, grantsOK := arrayValues(grantedRaw)
		if activeExists && grantedExists && activeOK && grantsOK &&
			!owner.PlanEffectsPending &&
			(owner.PlanTierUntil == nil || polarTimeAfterMillis(owner.PlanTierUntil, observedAt)) {
			fingerprint, fingerprintErr := polarEntitlementFingerprintPayloadValues(active, grants)
			if fingerprintErr != nil {
				return fingerprintErr
			}
			if owner.PlanEntitlementFingerprint == fingerprint {
				return nil
			}
		}
	}
	state, err := h.deps.GetCustomerState(ctx, customerID)
	if err != nil {
		return err
	}
	plan, err := ResolvePolarEntitledPlan(ctx, state, customerID, observedAt, h.deps.GetGraceSubscriptions)
	if err != nil {
		return err
	}
	// A meter-only snapshot does not establish that a legacy/manual paid tier
	// was Polar-managed. Actual subscription lifecycle events still reconcile
	// and revoke it.
	if event.Type == "billing.customer.state.changed" && owner.PlanTier != "free" &&
		owner.PlanEventKey == "" && plan.PlanTier == "free" {
		return nil
	}
	_, err = polarProjectPlan(ctx, h.deps, owner, plan, observedAt, event.EventKey, customerID,
		PolarEntitlementFingerprint(state))
	return err
}

func polarProjectPlan(
	ctx context.Context,
	deps PolarBillingDeps,
	owner PolarOwner,
	plan PolarPlan,
	observedAt time.Time,
	eventKey string,
	customerID string,
	fingerprint string,
) (bool, error) {
	needsEffects := owner.PlanEffectsPending || owner.PlanTier != plan.PlanTier ||
		!polarEqualTimeMillis(owner.PlanTierUntil, plan.Until)
	result, err := deps.WritePolarPlan(ctx, PolarPlanWrite{
		OwnerID:          owner.ID,
		PinnedCustomerID: owner.PolarCustomerID,
		PlanTier:         plan.PlanTier,
		PlanUntil:        plan.Until,
		ObservedAt:       observedAt,
		EventKey:         eventKey,
		Fingerprint:      fingerprint,
		NeedsEffects:     needsEffects,
	})
	if err != nil {
		return false, err
	}
	if !result.Applied {
		return false, nil
	}
	if !needsEffects && !result.EffectsPending {
		return true, nil
	}
	twitchAccounts := owner.TwitchAccountIDs()
	if len(twitchAccounts) > 0 {
		if err := deps.AdjustUsageRetention(ctx, twitchAccounts, plan.PlanTier); err != nil {
			return true, err
		}
	}
	version := PolarPlanCacheVersion(&observedAt, eventKey)
	if err := deps.InvalidatePolarPlanCache(ctx, customerID, twitchAccounts, version); err != nil {
		return true, err
	}
	if err := deps.ClearPolarPlanEffectsPending(ctx, owner.ID, eventKey); err != nil {
		return true, err
	}
	return true, nil
}

func (h *polarCreditsHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "polar-webhook" || event.Type != "billing.customer.state.changed" {
		return nil
	}
	metersValue, exists := lookupField(event.Payload, "meters")
	if !exists {
		return errors.New("Polar credit snapshot is missing meters")
	}
	if _, metersOK := arrayValues(metersValue); !metersOK {
		return errors.New("Polar credit snapshot is missing meters")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil || h.deps == nil {
		return errors.New("Polar billing dependencies are unavailable")
	}
	owner, err := h.deps.GetOwner(ctx, event)
	if err != nil {
		return err
	}
	return h.deps.ApplyPolarCreditsProjection(ctx, PolarCreditsProjectionInput{
		Owner:      owner,
		OccurredAt: event.OccurredAt,
		EventKey:   event.EventKey,
		Payload:    event.Payload,
	})
}

func (h *polarRewardsHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "polar-webhook" || event.Type != "billing.order.paid" {
		return nil
	}
	payload := event.Payload
	paid, paidOK := payloadFieldBool(payload, "paid")
	if !paidOK || !paid {
		return errors.New("Polar rewards require a confirmed paid order")
	}
	orderID, orderOK := payloadFieldString(payload, "orderId")
	if !orderOK || orderID == "" {
		return errors.New("Polar rewards require a confirmed paid order")
	}
	subscriptionID, subscriptionOK := payloadFieldString(payload, "subscriptionId")
	if !subscriptionOK || subscriptionID == "" {
		return nil
	}
	totalValue, totalExists := lookupField(payload, "totalAmount")
	if !totalExists || totalValue == nil {
		return nil
	}
	total, totalOK := polarToFiniteNumber(totalValue)
	if !totalOK || total == 0 || total <= 0 {
		return nil
	}
	productValue, _ := lookupField(payload, "productId")
	productID, productOK := productValue.(string)
	if !productOK || (productID != PolarProductPremiumID && productID != PolarProductProID) {
		return nil
	}
	cadenceValue, cadenceExists := lookupField(payload, "cadence")
	cadence, cadenceOK := cadenceValue.(string)
	if !cadenceExists || !cadenceOK || cadence == "" {
		return errors.New("Polar paid order is missing its billing cadence")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil || h.deps == nil {
		return errors.New("Polar billing dependencies are unavailable")
	}
	owner, err := h.deps.GetOwner(ctx, event)
	if err != nil {
		return err
	}
	return h.deps.ApplyPaidOrderReward(ctx, PolarRewardInput{
		OwnerUserID: owner.ID,
		OrderID:     orderID,
		ProductID:   productID,
		Cadence:     cadence,
	})
}

func payloadFieldString(payload bson.M, key string) (string, bool) {
	value, exists := lookupField(payload, key)
	if !exists || value == nil {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func payloadFieldBool(payload bson.M, key string) (bool, bool) {
	value, exists := lookupField(payload, key)
	if !exists || value == nil {
		return false, false
	}
	boolean, ok := value.(bool)
	return boolean, ok
}
