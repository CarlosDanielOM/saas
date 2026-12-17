package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakePolarDeps struct {
	now time.Time

	owner       PolarOwner
	ownerErr    error
	ownerEvents []Envelope

	state      PolarEntitlementState
	stateErr   error
	stateCalls []string

	grace      []PolarEntitlementSubscription
	graceErr   error
	graceCalls int

	planResult PolarPlanWriteResult
	planErr    error
	planWrites []PolarPlanWrite

	adjustErr   error
	adjustCalls []polarAdjustCall

	cacheErr   error
	cacheCalls []polarCacheCall

	clearErr   error
	clearCalls []polarClearCall

	creditsErr   error
	creditsCalls []PolarCreditsProjectionInput

	rewardErr   error
	rewardCalls []PolarRewardInput
}

type polarAdjustCall struct {
	channels []string
	tier     string
}

type polarCacheCall struct {
	customerID string
	channels   []string
	version    string
}

type polarClearCall struct {
	ownerID  string
	eventKey string
}

func (f *fakePolarDeps) Now() time.Time { return f.now }

func (f *fakePolarDeps) GetOwner(_ context.Context, event Envelope) (PolarOwner, error) {
	f.ownerEvents = append(f.ownerEvents, event)
	if f.ownerErr != nil {
		return PolarOwner{}, f.ownerErr
	}
	return f.owner, nil
}

func (f *fakePolarDeps) GetCustomerState(_ context.Context, customerID string) (PolarEntitlementState, error) {
	f.stateCalls = append(f.stateCalls, customerID)
	if f.stateErr != nil {
		return PolarEntitlementState{}, f.stateErr
	}
	return f.state, nil
}

func (f *fakePolarDeps) GetGraceSubscriptions(_ context.Context, _ string, _ []PolarEntitlementGrant) ([]PolarEntitlementSubscription, error) {
	f.graceCalls++
	if f.graceErr != nil {
		return nil, f.graceErr
	}
	return f.grace, nil
}

func (f *fakePolarDeps) WritePolarPlan(_ context.Context, input PolarPlanWrite) (PolarPlanWriteResult, error) {
	f.planWrites = append(f.planWrites, input)
	if f.planErr != nil {
		return PolarPlanWriteResult{}, f.planErr
	}
	return f.planResult, nil
}

func (f *fakePolarDeps) AdjustUsageRetention(_ context.Context, channelIDs []string, planTier string) error {
	f.adjustCalls = append(f.adjustCalls, polarAdjustCall{channels: append([]string(nil), channelIDs...), tier: planTier})
	return f.adjustErr
}

func (f *fakePolarDeps) InvalidatePolarPlanCache(_ context.Context, customerID string, twitchAccountIDs []string, version string) error {
	f.cacheCalls = append(f.cacheCalls, polarCacheCall{
		customerID: customerID,
		channels:   append([]string(nil), twitchAccountIDs...),
		version:    version,
	})
	return f.cacheErr
}

func (f *fakePolarDeps) ClearPolarPlanEffectsPending(_ context.Context, ownerID, eventKey string) error {
	f.clearCalls = append(f.clearCalls, polarClearCall{ownerID: ownerID, eventKey: eventKey})
	return f.clearErr
}

func (f *fakePolarDeps) ApplyPolarCreditsProjection(_ context.Context, input PolarCreditsProjectionInput) error {
	f.creditsCalls = append(f.creditsCalls, input)
	return f.creditsErr
}

func (f *fakePolarDeps) ApplyPaidOrderReward(_ context.Context, input PolarRewardInput) error {
	f.rewardCalls = append(f.rewardCalls, input)
	return f.rewardErr
}

var (
	polarTestNow     = time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
	polarFuture      = time.Date(2026, 10, 4, 10, 0, 0, 0, time.UTC)
	polarTestOwnerID = "0123456789abcdef01234567"
)

func polarTestEvent(eventType string, payload bson.M) Envelope {
	return Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      "polar-webhook:delivery-1",
		Source:        "polar-webhook",
		SourceEventID: "delivery-1",
		Type:          eventType,
		Topic:         TopicDomain,
		SchemaVersion: 1,
		OwnerUserID:   polarTestOwnerID,
		Subject:       &Subject{Provider: "polar", Kind: "customer", ID: "polar-customer"},
		OccurredAt:    polarTestNow,
		JournaledAt:   polarTestNow,
		ExpiresAt:     polarTestNow.Add(24 * time.Hour),
		Payload:       payload,
		Metadata:      bson.M{},
	}
}

func polarTestDeps() *fakePolarDeps {
	return &fakePolarDeps{
		now: polarTestNow,
		owner: PolarOwner{
			ID:              polarTestOwnerID,
			PolarCustomerID: "polar-customer",
			PlanTier:        "free",
			Accounts: []PolarAccount{
				{Type: "youtube", ID: "youtube-owner"},
				{Type: "twitch", ID: "twitch-owner-1"},
				{Type: "twitch", ID: "twitch-owner-2"},
			},
		},
		state: PolarEntitlementState{
			ID: "polar-customer",
			ActiveSubscriptions: []PolarEntitlementSubscription{
				{ID: "subscription-1", ProductID: PolarProductPremiumID, Status: "active", CurrentPeriodEnd: &polarFuture},
			},
			GrantedBenefits: []PolarEntitlementGrant{},
		},
		planResult: PolarPlanWriteResult{Applied: true},
	}
}

func TestPolarPlanHandlerIgnoresUnrelatedEvents(t *testing.T) {
	deps := polarTestDeps()
	handler := NewPolarPlanHandler(deps)
	for _, event := range []Envelope{
		polarTestEvent("billing.order.paid", bson.M{"customerId": "polar-customer", "productId": "unknown"}),
		polarTestEvent("provider.polar.product.updated", bson.M{"customerId": "polar-customer"}),
	} {
		if err := handler.Handle(context.Background(), event); err != nil {
			t.Fatalf("ignored event error: %v", err)
		}
	}
	twitchSource := polarTestEvent("billing.order.paid", bson.M{"customerId": "polar-customer", "productId": PolarProductPremiumID})
	twitchSource.Source = "twitch-eventsub"
	if err := handler.Handle(context.Background(), twitchSource); err != nil {
		t.Fatalf("unrelated source error: %v", err)
	}
	if len(deps.ownerEvents) != 0 || len(deps.stateCalls) != 0 || len(deps.planWrites) != 0 {
		t.Fatalf("unexpected effects: %+v", deps)
	}
}

func TestPolarPlanHandlerProjectsFreshStateAndRunsEffects(t *testing.T) {
	deps := polarTestDeps()
	event := polarTestEvent("billing.subscription.updated", bson.M{
		"customerId":     "polar-customer",
		"productId":      PolarProductProID,
		"subscriptionId": "subscription-1",
		"status":         "past_due",
		"cadence":        "monthly",
	})
	event.EventKey = "polar-webhook:delivery-é😀"
	handler := NewPolarPlanHandler(deps)
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("plan handle: %v", err)
	}
	if !reflect.DeepEqual(deps.stateCalls, []string{"polar-customer"}) {
		t.Fatalf("state calls = %v", deps.stateCalls)
	}
	if len(deps.planWrites) != 1 {
		t.Fatalf("plan writes = %d", len(deps.planWrites))
	}
	write := deps.planWrites[0]
	if write.PlanTier != "premium" || write.PlanUntil == nil || !write.PlanUntil.Equal(polarFuture) ||
		write.ObservedAt != polarTestNow || write.EventKey != event.EventKey ||
		write.PinnedCustomerID != "polar-customer" || !write.NeedsEffects || write.Fingerprint != PolarEntitlementFingerprint(deps.state) {
		t.Fatalf("plan write = %+v", write)
	}
	wantVersion := fmt.Sprintf("%013d:%s", polarTestNow.UnixMilli(), event.EventKey)
	if len(deps.adjustCalls) != 1 || !reflect.DeepEqual(deps.adjustCalls[0].channels, []string{"twitch-owner-1", "twitch-owner-2"}) ||
		deps.adjustCalls[0].tier != "premium" {
		t.Fatalf("adjust calls = %+v", deps.adjustCalls)
	}
	if len(deps.cacheCalls) != 1 || deps.cacheCalls[0].customerID != "polar-customer" ||
		!reflect.DeepEqual(deps.cacheCalls[0].channels, []string{"twitch-owner-1", "twitch-owner-2"}) ||
		deps.cacheCalls[0].version != wantVersion {
		t.Fatalf("cache calls = %+v", deps.cacheCalls)
	}
	if len(deps.clearCalls) != 1 || deps.clearCalls[0] != (polarClearCall{ownerID: polarTestOwnerID, eventKey: event.EventKey}) {
		t.Fatalf("clear calls = %+v", deps.clearCalls)
	}
}

func TestPolarPlanHandlerFastPathAndReasons(t *testing.T) {
	payload := bson.M{
		"customerId": "polar-customer",
		"meters":     bson.A{},
		"activeSubscriptions": bson.A{bson.M{
			"id": "subscription-1", "productId": PolarProductPremiumID, "status": "active",
			"currentPeriodEnd": "2026-10-04T10:00:00Z",
		}},
		"grantedBenefits": bson.A{},
	}
	state := PolarEntitlementState{
		ID: "polar-customer",
		ActiveSubscriptions: []PolarEntitlementSubscription{{
			ID: "subscription-1", ProductID: PolarProductPremiumID, Status: "active", CurrentPeriodEnd: &polarFuture,
		}},
		GrantedBenefits: []PolarEntitlementGrant{},
	}
	fingerprint := PolarEntitlementFingerprint(state)
	baseOwner := func() PolarOwner {
		return PolarOwner{
			ID:                         polarTestOwnerID,
			PolarCustomerID:            "polar-customer",
			PlanTier:                   "premium",
			PlanTierUntil:              &polarFuture,
			PlanEventKey:               "managed",
			PlanEntitlementFingerprint: fingerprint,
		}
	}
	for _, variant := range []string{"unchanged", "pending", "expired", "legacy", "lifecycle"} {
		deps := polarTestDeps()
		deps.owner = baseOwner()
		event := polarTestEvent("billing.customer.state.changed", payload)
		switch variant {
		case "pending":
			deps.owner.PlanEffectsPending = true
		case "expired":
			past := polarTestNow.Add(-time.Second)
			deps.owner.PlanTierUntil = &past
		case "legacy":
			delete(payload, "activeSubscriptions")
			event.Payload = bson.M{"customerId": "polar-customer", "meters": bson.A{}}
		case "lifecycle":
			event = polarTestEvent("billing.subscription.updated", bson.M{
				"customerId": "polar-customer", "productId": PolarProductPremiumID,
				"subscriptionId": "subscription-1", "status": "active", "cadence": "monthly",
			})
		}
		deps.planResult = PolarPlanWriteResult{Applied: true}
		if err := NewPolarPlanHandler(deps).Handle(context.Background(), event); err != nil {
			t.Fatalf("%s: %v", variant, err)
		}
		if variant == "unchanged" {
			if len(deps.stateCalls) != 0 || len(deps.planWrites) != 0 || len(deps.cacheCalls) != 0 {
				t.Fatalf("fast path effects: %+v", deps)
			}
		} else if len(deps.stateCalls) != 1 || len(deps.planWrites) != 1 {
			t.Fatalf("%s did not reconcile: state=%v writes=%v", variant, deps.stateCalls, deps.planWrites)
		}
	}
}

func TestPolarPlanHandlerPreservesMarkerlessPaidTierForMeterOnlySnapshots(t *testing.T) {
	deps := polarTestDeps()
	deps.owner.PlanTier = "premium"
	deps.owner.PlanEventKey = ""
	deps.state.ActiveSubscriptions = []PolarEntitlementSubscription{}
	event := polarTestEvent("billing.customer.state.changed", bson.M{
		"customerId": "polar-customer",
		"meters":     bson.A{bson.M{"meter_id": "meter", "balance": 0}},
	})
	if err := NewPolarPlanHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(deps.planWrites) != 0 || len(deps.cacheCalls) != 0 || len(deps.adjustCalls) != 0 {
		t.Fatalf("markerless preserve wrote effects: %+v", deps)
	}
	lifecycle := polarTestEvent("provider.polar.subscription.revoked", bson.M{"customerId": "polar-customer"})
	if err := NewPolarPlanHandler(deps).Handle(context.Background(), lifecycle); err != nil {
		t.Fatalf("lifecycle: %v", err)
	}
	if len(deps.planWrites) != 1 || deps.planWrites[0].PlanTier != "free" {
		t.Fatalf("lifecycle revocation = %+v", deps.planWrites)
	}
}

func TestPolarPlanHandlerFailClosedOwnerAndProviderErrors(t *testing.T) {
	deps := polarTestDeps()
	deps.owner.PolarCustomerID = "other-customer"
	event := polarTestEvent("billing.subscription.updated", bson.M{"customerId": "polar-customer"})
	if err := NewPolarPlanHandler(deps).Handle(context.Background(), event); err == nil ||
		err.Error() != "Polar plan customer does not match its pinned owner" {
		t.Fatalf("mismatch error = %v", err)
	}
	if len(deps.stateCalls) != 0 || len(deps.planWrites) != 0 {
		t.Fatalf("mismatch effects: %+v", deps)
	}
	deps = polarTestDeps()
	deps.owner.PolarCustomerID = ""
	deps.stateErr = errors.New("provider down")
	if err := NewPolarPlanHandler(deps).Handle(context.Background(), event); err == nil || err.Error() != "provider down" {
		t.Fatalf("provider error = %v", err)
	}
	if len(deps.planWrites) != 0 || len(deps.cacheCalls) != 0 {
		t.Fatalf("provider failure wrote effects: %+v", deps)
	}
	deps = polarTestDeps()
	deps.state.ActiveSubscriptions = []PolarEntitlementSubscription{{
		ID: "sub", ProductID: PolarProductPremiumID, Status: "active", CurrentPeriodEnd: &polarFuture,
	}}
	deps.state.GrantedBenefits = []PolarEntitlementGrant{{ID: "grant", BenefitID: "benefit"}}
	deps.graceErr = errors.New("grant lookup unavailable")
	if err := NewPolarPlanHandler(deps).Handle(context.Background(), event); err == nil || err.Error() != "grant lookup unavailable" {
		t.Fatalf("grace error = %v", err)
	}
	if len(deps.planWrites) != 0 {
		t.Fatalf("grace failure wrote effects: %+v", deps)
	}
}

func TestPolarPlanHandlerWriteNotAppliedAndPendingRetry(t *testing.T) {
	deps := polarTestDeps()
	deps.planResult = PolarPlanWriteResult{Applied: false}
	if err := NewPolarPlanHandler(deps).Handle(context.Background(),
		polarTestEvent("billing.order.paid", bson.M{"customerId": "polar-customer", "productId": PolarProductPremiumID})); err != nil {
		t.Fatalf("not applied error: %v", err)
	}
	if len(deps.adjustCalls) != 0 || len(deps.cacheCalls) != 0 || len(deps.clearCalls) != 0 {
		t.Fatalf("not applied effects: %+v", deps)
	}

	deps = polarTestDeps()
	deps.owner.PlanTier = "premium"
	deps.owner.PlanTierUntil = &polarFuture
	deps.owner.PlanEffectsPending = false
	deps.planResult = PolarPlanWriteResult{Applied: true, EffectsPending: false}
	if err := NewPolarPlanHandler(deps).Handle(context.Background(),
		polarTestEvent("billing.order.paid", bson.M{"customerId": "polar-customer", "productId": PolarProductPremiumID})); err != nil {
		t.Fatalf("unchanged plan error: %v", err)
	}
	if len(deps.adjustCalls) != 0 || len(deps.cacheCalls) != 0 || len(deps.clearCalls) != 0 {
		t.Fatalf("unchanged plan effects: %+v", deps)
	}
	if deps.planWrites[0].NeedsEffects {
		t.Fatalf("unchanged plan needsEffects = true")
	}

	deps = polarTestDeps()
	failure := errors.New("retention failed")
	deps.adjustErr = failure
	event := polarTestEvent("billing.order.paid", bson.M{"customerId": "polar-customer", "productId": PolarProductPremiumID})
	if err := NewPolarPlanHandler(deps).Handle(context.Background(), event); err != failure {
		t.Fatalf("retention error = %v", err)
	}
	if len(deps.clearCalls) != 0 {
		t.Fatalf("failed effects cleared pending: %+v", deps.clearCalls)
	}
	deps.adjustErr = nil
	deps.owner.PlanTier = "premium"
	deps.owner.PlanTierUntil = &polarFuture
	deps.owner.PlanEffectsPending = true
	deps.planWrites = nil
	if err := NewPolarPlanHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("retry error: %v", err)
	}
	if len(deps.planWrites) != 1 || !deps.planWrites[0].NeedsEffects || len(deps.adjustCalls) != 2 || len(deps.clearCalls) != 1 {
		t.Fatalf("retry effects: %+v writes=%+v", deps.clearCalls, deps.planWrites)
	}
}

func TestResolvePolarEntitledPlanRules(t *testing.T) {
	now := polarTestNow
	empty := []PolarEntitlementGrant{}
	state := PolarEntitlementState{
		ID: "customer",
		ActiveSubscriptions: []PolarEntitlementSubscription{
			{ID: "expired", ProductID: PolarProductProID, Status: "active", CurrentPeriodEnd: timePtr(now.Add(-time.Second))},
			{ID: "unpaid", ProductID: PolarProductProID, Status: "unpaid"},
			{ID: "past-due", ProductID: PolarProductProID, Status: "past_due"},
			{ID: "short", ProductID: PolarProductPremiumID, Status: "active", CurrentPeriodEnd: timePtr(now.Add(24 * time.Hour))},
			{ID: "long", ProductID: PolarProductPremiumID, Status: "active", CurrentPeriodEnd: timePtr(now.Add(48 * time.Hour))},
		},
		GrantedBenefits: empty,
	}
	plan, err := ResolvePolarEntitledPlan(context.Background(), state, "customer", now, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if plan.PlanTier != "premium" || plan.Until == nil || !plan.Until.Equal(now.Add(48*time.Hour)) {
		t.Fatalf("plan = %+v", plan)
	}

	trialEnd := now.Add(10 * 24 * time.Hour)
	trialState := PolarEntitlementState{
		ID: "customer",
		ActiveSubscriptions: []PolarEntitlementSubscription{{
			ID: "trial", ProductID: PolarProductProID, Status: "trialing", TrialEnd: &trialEnd,
		}},
		GrantedBenefits: empty,
	}
	plan, err = ResolvePolarEntitledPlan(context.Background(), trialState, "customer", now, nil)
	if err != nil || plan.PlanTier != "pro" || plan.Until == nil || !plan.Until.Equal(trialEnd) {
		t.Fatalf("trial plan = %+v err=%v", plan, err)
	}

	graceState := PolarEntitlementState{
		ID:                  "customer",
		ActiveSubscriptions: []PolarEntitlementSubscription{},
		GrantedBenefits:     []PolarEntitlementGrant{{ID: "grant-1", BenefitID: "benefit-1"}},
	}
	grace := []PolarEntitlementSubscription{{
		ID: "grace-sub", CustomerID: "customer", ProductID: PolarProductPremiumID, Status: "past_due",
		CurrentPeriodEnd: &polarFuture,
	}}
	plan, err = ResolvePolarEntitledPlan(context.Background(), graceState, "customer", now,
		func(context.Context, string, []PolarEntitlementGrant) ([]PolarEntitlementSubscription, error) {
			return grace, nil
		})
	if err != nil || plan.PlanTier != "premium" || plan.Until != nil {
		t.Fatalf("grace plan = %+v err=%v", plan, err)
	}

	for name, bad := range map[string]PolarEntitlementState{
		"missing":   {ID: "customer"},
		"wrong-id":  {ID: "other", ActiveSubscriptions: []PolarEntitlementSubscription{}, GrantedBenefits: empty},
		"malformed": {ID: "customer", ActiveSubscriptions: []PolarEntitlementSubscription{{ID: "", ProductID: PolarProductProID, Status: "active"}}, GrantedBenefits: empty},
	} {
		if _, err := ResolvePolarEntitledPlan(context.Background(), bad, "customer", now, nil); err == nil {
			t.Fatalf("%s state accepted", name)
		}
	}
	if _, err := ResolvePolarEntitledPlan(context.Background(), graceState, "customer", now,
		func(context.Context, string, []PolarEntitlementGrant) ([]PolarEntitlementSubscription, error) {
			return []PolarEntitlementSubscription{{
				ID: "grace-sub", CustomerID: "other-customer", ProductID: PolarProductPremiumID, Status: "past_due",
			}}, nil
		}); err == nil || !strings.Contains(err.Error(), "customer mismatch") {
		t.Fatalf("mismatched grace customer error = %v", err)
	}
}

func TestPolarCreditsHandlerValidationAndDelegation(t *testing.T) {
	deps := polarTestDeps()
	handler := NewPolarCreditsHandler(deps)
	missing := polarTestEvent("billing.customer.state.changed", bson.M{"customerId": "polar-customer"})
	if err := handler.Handle(context.Background(), missing); err == nil || !strings.Contains(err.Error(), "missing meters") {
		t.Fatalf("missing meters error = %v", err)
	}
	if len(deps.ownerEvents) != 0 || len(deps.creditsCalls) != 0 {
		t.Fatalf("missing meters effects: %+v", deps)
	}
	event := polarTestEvent("billing.customer.state.changed", bson.M{
		"customerId": "polar-customer",
		"meters":     bson.A{bson.M{"meter_id": "meter", "balance": -5}},
	})
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("credits handle: %v", err)
	}
	if len(deps.creditsCalls) != 1 || deps.creditsCalls[0].OccurredAt != event.OccurredAt ||
		deps.creditsCalls[0].EventKey != event.EventKey || deps.creditsCalls[0].Owner.ID != polarTestOwnerID {
		t.Fatalf("credits input = %+v", deps.creditsCalls)
	}
	deps.creditsErr = errors.New("cache failed")
	if err := handler.Handle(context.Background(), event); err == nil || err.Error() != "cache failed" {
		t.Fatalf("credits error = %v", err)
	}
}

func TestPolarRewardsHandlerValidationAndDelegation(t *testing.T) {
	deps := polarTestDeps()
	handler := NewPolarRewardsHandler(deps)
	invalid := []bson.M{
		{"customerId": "polar-customer", "orderId": "order-1", "paid": false},
		{"customerId": "polar-customer", "orderId": "", "paid": true},
	}
	for _, payload := range invalid {
		if err := handler.Handle(context.Background(), polarTestEvent("billing.order.paid", payload)); err == nil ||
			!strings.Contains(err.Error(), "confirmed paid order") {
			t.Fatalf("invalid reward error = %v payload=%v", err, payload)
		}
	}
	if len(deps.ownerEvents) != 0 || len(deps.rewardCalls) != 0 {
		t.Fatalf("invalid reward effects: %+v", deps)
	}
	skipped := []bson.M{
		{"customerId": "polar-customer", "orderId": "order-1", "paid": true, "productId": PolarProductPremiumID, "cadence": "monthly"},
		{"customerId": "polar-customer", "orderId": "order-1", "paid": true, "totalAmount": 0, "subscriptionId": "sub", "productId": PolarProductPremiumID, "cadence": "monthly"},
		{"customerId": "polar-customer", "orderId": "order-1", "paid": true, "totalAmount": 600, "subscriptionId": "sub", "productId": PolarProductFreeID, "cadence": "monthly"},
	}
	for _, payload := range skipped {
		if err := handler.Handle(context.Background(), polarTestEvent("billing.order.paid", payload)); err != nil {
			t.Fatalf("skipped reward error: %v", err)
		}
	}
	if len(deps.ownerEvents) != 0 || len(deps.rewardCalls) != 0 {
		t.Fatalf("skipped reward effects: %+v", deps)
	}
	missingCadence := bson.M{
		"customerId": "polar-customer", "orderId": "order-1", "paid": true,
		"totalAmount": 600, "subscriptionId": "sub", "productId": PolarProductProID,
	}
	if err := handler.Handle(context.Background(), polarTestEvent("billing.order.paid", missingCadence)); err == nil ||
		!strings.Contains(err.Error(), "billing cadence") {
		t.Fatalf("cadence error = %v", err)
	}
	valid := bson.M{
		"customerId": "polar-customer", "orderId": "order-1", "paid": true,
		"totalAmount": 600, "subscriptionId": "sub", "productId": PolarProductPremiumID,
		"cadence": "yearly", "status": "partially_refunded",
	}
	if err := handler.Handle(context.Background(), polarTestEvent("billing.order.paid", valid)); err != nil {
		t.Fatalf("valid reward error: %v", err)
	}
	if len(deps.rewardCalls) != 1 || deps.rewardCalls[0] != (PolarRewardInput{
		OwnerUserID: polarTestOwnerID, OrderID: "order-1", ProductID: PolarProductPremiumID, Cadence: "yearly",
	}) {
		t.Fatalf("reward input = %+v", deps.rewardCalls)
	}
}

func TestPolarEntitlementFingerprintCanonicalAndMultibyte(t *testing.T) {
	at := time.Date(2026, 10, 4, 10, 0, 0, 0, time.UTC)
	state := PolarEntitlementState{
		ID: "customer",
		ActiveSubscriptions: []PolarEntitlementSubscription{
			{ID: "sub-b", ProductID: PolarProductPremiumID, Status: "active", CurrentPeriodEnd: &at},
			{ID: "sub-é😀", ProductID: PolarProductProID, Status: "trialing", TrialEnd: &at},
		},
		GrantedBenefits: []PolarEntitlementGrant{{ID: "grant-😀", BenefitID: "benefit-ñ"}},
	}
	first := PolarEntitlementFingerprint(state)
	reversed := state
	reversed.ActiveSubscriptions = []PolarEntitlementSubscription{state.ActiveSubscriptions[1], state.ActiveSubscriptions[0]}
	if got := PolarEntitlementFingerprint(reversed); got != first {
		t.Fatalf("order changed fingerprint: %s != %s", got, first)
	}
	canonical := `[[["sub-b","` + PolarProductPremiumID + `","active","2026-10-04T10:00:00.000Z",null,null,null],` +
		`["sub-é😀","` + PolarProductProID + `","trialing",null,null,null,"2026-10-04T10:00:00.000Z"]],` +
		`[["grant-😀","benefit-ñ"]]]`
	sum := sha256.Sum256([]byte(canonical))
	if want := hex.EncodeToString(sum[:]); first != want {
		t.Fatalf("fingerprint = %s, want %s", first, want)
	}
	payload := bson.M{
		"activeSubscriptions": bson.A{
			bson.M{"id": "sub-é😀", "productId": PolarProductProID, "status": "trialing", "trialEnd": "2026-10-04T10:00:00Z"},
			bson.M{"id": "sub-b", "productId": PolarProductPremiumID, "status": "active", "currentPeriodEnd": "2026-10-04T10:00:00Z"},
		},
		"grantedBenefits": bson.A{bson.M{"id": "grant-😀", "benefitId": "benefit-ñ"}},
	}
	fromPayload, err := PolarEntitlementFingerprintPayload(payload)
	if err != nil || fromPayload != first {
		t.Fatalf("payload fingerprint = %s err=%v, want %s", fromPayload, err, first)
	}
}

func TestPolarPlanCacheVersionPadStartAndMultibyte(t *testing.T) {
	at := time.UnixMilli(123).UTC()
	if got := PolarPlanCacheVersion(&at, "key-😀"); got != "0000000000123:key-😀" {
		t.Fatalf("version = %q", got)
	}
	if got := PolarPlanCacheVersion(nil, "key"); got != "" {
		t.Fatalf("nil version = %q", got)
	}
	if got := PolarPlanCacheVersion(&at, ""); got != "" {
		t.Fatalf("empty key version = %q", got)
	}
}

func TestParsePolarPlanReconciliationArgs(t *testing.T) {
	input, err := ParsePolarPlanReconciliationArgs([]string{"--owner", polarTestOwnerID, "--customer", "polar-customer"})
	if err != nil || input.OwnerUserID != polarTestOwnerID || input.CustomerID != "polar-customer" || input.Execute {
		t.Fatalf("parse dry-run = %+v err=%v", input, err)
	}
	input, err = ParsePolarPlanReconciliationArgs([]string{"--owner", polarTestOwnerID, "--customer", "polar-customer", "--execute"})
	if err != nil || !input.Execute {
		t.Fatalf("parse execute = %+v err=%v", input, err)
	}
	for _, args := range [][]string{
		{},
		{"--execute"},
		{"--owner", polarTestOwnerID},
		{"--all"},
		{"--owner", polarTestOwnerID, "--customer", "--execute"},
		{"--owner", "bad", "--customer", "polar-customer"},
	} {
		if _, err := ParsePolarPlanReconciliationArgs(args); err == nil {
			t.Fatalf("args %v accepted", args)
		}
	}
}

func TestReconcilePolarPlanDryRunAndExecute(t *testing.T) {
	deps := polarTestDeps()
	deps.owner.PlanTier = "premium"
	deps.owner.PlanTierUntil = &polarFuture
	deps.state.ActiveSubscriptions = []PolarEntitlementSubscription{}
	result, err := ReconcilePolarPlanEntitlement(context.Background(), deps, PolarPlanReconcileInput{
		OwnerUserID: polarTestOwnerID, CustomerID: "polar-customer",
	})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if result.Executed || result.Applied || result.Proposed.PlanTier != "free" || result.Before.PlanTier != "premium" ||
		len(deps.planWrites) != 0 || len(deps.cacheCalls) != 0 {
		t.Fatalf("dry result = %+v deps=%+v", result, deps)
	}
	executed, err := ReconcilePolarPlanEntitlement(context.Background(), deps, PolarPlanReconcileInput{
		OwnerUserID: polarTestOwnerID, CustomerID: "polar-customer", Execute: true,
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !executed.Executed || !executed.Applied || len(deps.planWrites) != 1 || len(deps.cacheCalls) != 1 || len(deps.rewardCalls) != 0 {
		t.Fatalf("execute result = %+v deps=%+v", executed, deps)
	}
	if deps.planWrites[0].EventKey == "" || !strings.HasPrefix(deps.planWrites[0].EventKey, "plan-reconciliation:") {
		t.Fatalf("receipt = %q", deps.planWrites[0].EventKey)
	}
	deps = polarTestDeps()
	if _, err := ReconcilePolarPlanEntitlement(context.Background(), deps, PolarPlanReconcileInput{
		OwnerUserID: "", CustomerID: "polar-customer",
	}); err == nil {
		t.Fatal("empty owner accepted")
	}
	deps.owner.PolarCustomerID = "wrong"
	if _, err := ReconcilePolarPlanEntitlement(context.Background(), deps, PolarPlanReconcileInput{
		OwnerUserID: polarTestOwnerID, CustomerID: "polar-customer", Execute: true,
	}); err == nil || !strings.Contains(err.Error(), "link mismatch") {
		t.Fatalf("mismatch error = %v", err)
	}
	if len(deps.stateCalls) != 0 || len(deps.planWrites) != 0 {
		t.Fatalf("mismatch effects: %+v", deps)
	}
}

func timePtr(t time.Time) *time.Time { return &t }
