package domain

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Polar plan/product identifiers from the shipped billing/referral schemas.
const (
	PolarProductFreeID    = "fccf0669-adab-447d-89c8-d77d8b83bea5"
	PolarProductPremiumID = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	PolarProductProID     = "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"
)

// PolarEntitlementSubscription is one active or grace subscription in the
// normalized Polar customer-state projection. Optional instants are nil when
// the provider reports null/absent.
type PolarEntitlementSubscription struct {
	ID               string
	ProductID        string
	Status           string
	CustomerID       string
	CurrentPeriodEnd *time.Time
	EndsAt           *time.Time
	TrialStart       *time.Time
	TrialEnd         *time.Time
}

// PolarEntitlementGrant is one granted benefit reference on the customer.
type PolarEntitlementGrant struct {
	ID        string
	BenefitID string
}

// PolarEntitlementState is the provider-authoritative customer-state shape
// used to resolve a plan. Nil slices mean the API omitted the array (fail
// closed); a non-nil empty slice is an explicit empty list.
type PolarEntitlementState struct {
	ID                  string
	ActiveSubscriptions []PolarEntitlementSubscription
	GrantedBenefits     []PolarEntitlementGrant
}

// PolarPlan is the projected plan tier and paid-through boundary.
type PolarPlan struct {
	PlanTier string     `json:"planTier"`
	Until    *time.Time `json:"until"`
}

// PolarAccount is the account identity subset of a users document.
type PolarAccount struct {
	Type string
	ID   string
}

// PolarCreditSnapshot is the persisted provider meter snapshot on users.
type PolarCreditSnapshot struct {
	OccurredAt time.Time
	EventKey   string
	Meters     []any
}

// PolarOwner is the users-document projection required by Polar consumers.
type PolarOwner struct {
	ID                         string
	PolarCustomerID            string
	PlanTier                   string
	PlanTierUntil              *time.Time
	PlanEventAt                *time.Time
	PlanEventKey               string
	PlanEffectsPending         bool
	PlanEntitlementFingerprint string
	Accounts                   []PolarAccount
	CreditSnapshot             *PolarCreditSnapshot
}

// TwitchAccountIDs returns owner Twitch account IDs in stored order, matching
// owner.accounts.filter(account => account.type === 'twitch').map(account => account.id).
func (o PolarOwner) TwitchAccountIDs() []string {
	ids := make([]string, 0, len(o.Accounts))
	for _, account := range o.Accounts {
		if account.Type == "twitch" {
			ids = append(ids, account.ID)
		}
	}
	return ids
}

// PolarPlanWrite is the compare-and-set projection request for a users plan.
type PolarPlanWrite struct {
	OwnerID          string
	PinnedCustomerID string
	PlanTier         string
	PlanUntil        *time.Time
	ObservedAt       time.Time
	EventKey         string
	Fingerprint      string
	NeedsEffects     bool
}

// PolarPlanWriteResult tells the handler whether the guarded projection wrote
// a row and whether cached/retention effects are still pending.
type PolarPlanWriteResult struct {
	Applied        bool
	EffectsPending bool
}

// PolarCreditsProjectionInput carries one customer.state_changed payload to
// the concrete Polar projection/cache implementation.
type PolarCreditsProjectionInput struct {
	Owner      PolarOwner
	OccurredAt time.Time
	EventKey   string
	Payload    bson.M
}

// PolarRewardInput is one verified paid subscription order reward request.
type PolarRewardInput struct {
	OwnerUserID string
	OrderID     string
	ProductID   string
	Cadence     string
}

// PolarPlanReconcileInput mirrors reconcilePolarPlanEntitlement input.
type PolarPlanReconcileInput struct {
	OwnerUserID string
	CustomerID  string
	Execute     bool
}

// PolarPlanReconcileResult mirrors the operator repair result shape.
type PolarPlanReconcileResult struct {
	OwnerUserID string    `json:"ownerUserId"`
	CustomerID  string    `json:"customerId"`
	Executed    bool      `json:"executed"`
	Applied     bool      `json:"applied"`
	Before      PolarPlan `json:"before"`
	Proposed    PolarPlan `json:"proposed"`
}

// PolarBillingDeps is the bounded dependency surface for polar-plan-v1,
// polar-credits-v1 and polar-rewards-v1. The concrete implementation lives in
// internal/polarevents; this package never imports it.
type PolarBillingDeps interface {
	Now() time.Time
	GetOwner(ctx context.Context, event Envelope) (PolarOwner, error)
	GetCustomerState(ctx context.Context, customerID string) (PolarEntitlementState, error)
	GetGraceSubscriptions(ctx context.Context, customerID string, grants []PolarEntitlementGrant) ([]PolarEntitlementSubscription, error)
	WritePolarPlan(ctx context.Context, input PolarPlanWrite) (PolarPlanWriteResult, error)
	AdjustUsageRetention(ctx context.Context, channelIDs []string, planTier string) error
	InvalidatePolarPlanCache(ctx context.Context, customerID string, twitchAccountIDs []string, version string) error
	ClearPolarPlanEffectsPending(ctx context.Context, ownerID, eventKey string) error
	ApplyPolarCreditsProjection(ctx context.Context, input PolarCreditsProjectionInput) error
	ApplyPaidOrderReward(ctx context.Context, input PolarRewardInput) error
}
