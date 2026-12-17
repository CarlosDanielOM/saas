package domain

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

// ParsePolarPlanReconciliationArgs mirrors parsePolarPlanReconciliationArgs.
// The default remains dry-run; malformed or repeated flags are rejected.
func ParsePolarPlanReconciliationArgs(args []string) (PolarPlanReconcileInput, error) {
	ownerUserID := ""
	customerID := ""
	execute := false
	usage := errors.New("Usage: reconcile_polar_plan --owner <users._id> --customer <Polar ID> [--execute]")
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "--owner" && ownerUserID == "":
			index++
			if index < len(args) {
				ownerUserID = args[index]
			}
		case arg == "--customer" && customerID == "":
			index++
			if index < len(args) {
				customerID = args[index]
			}
		case arg == "--execute" && !execute:
			execute = true
		default:
			return PolarPlanReconcileInput{}, usage
		}
	}
	if !polarReconcileOwnerIDPattern(ownerUserID) || wire.TrimSpace(customerID) == "" || strings.HasPrefix(customerID, "--") {
		return PolarPlanReconcileInput{}, errors.New("Explicit owner and customer IDs are required; default mode is dry-run")
	}
	return PolarPlanReconcileInput{OwnerUserID: ownerUserID, CustomerID: customerID, Execute: execute}, nil
}

func polarReconcileOwnerIDPattern(value string) bool {
	if len(value) != 24 {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

// ReconcilePolarPlanEntitlement ports reconcilePolarPlanEntitlement. It is a
// targeted operator repair: no scans, journal replay, credits or rewards.
func ReconcilePolarPlanEntitlement(
	ctx context.Context,
	deps PolarBillingDeps,
	input PolarPlanReconcileInput,
) (PolarPlanReconcileResult, error) {
	if !polarReconcileOwnerIDPattern(input.OwnerUserID) || wire.TrimSpace(input.CustomerID) == "" {
		return PolarPlanReconcileResult{}, errors.New("Reconciliation requires explicit ownerUserId and customerId")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if deps == nil {
		return PolarPlanReconcileResult{}, errors.New("Polar billing dependencies are unavailable")
	}
	observedAt := deps.Now()
	receipt, err := polarReconciliationReceipt()
	if err != nil {
		return PolarPlanReconcileResult{}, err
	}
	event := Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      receipt,
		SourceEventID: receipt,
		Source:        "polar-webhook",
		Type:          "billing.customer.state.changed",
		Topic:         TopicDomain,
		SchemaVersion: 1,
		OwnerUserID:   input.OwnerUserID,
		Subject:       &Subject{Provider: "polar", Kind: "customer", ID: input.CustomerID},
		OccurredAt:    observedAt,
		JournaledAt:   observedAt,
		ExpiresAt:     observedAt.Add(24 * time.Hour),
		Payload:       bson.M{"customerId": input.CustomerID, "meters": bson.A{}},
		Metadata:      bson.M{"originalEventType": "customer_state_changed"},
	}
	owner, err := deps.GetOwner(ctx, event)
	if err != nil {
		return PolarPlanReconcileResult{}, err
	}
	// Unlike webhook ownership resolution, a manual repair requires an existing
	// exact link.
	if owner.ID != input.OwnerUserID || owner.PolarCustomerID != input.CustomerID {
		return PolarPlanReconcileResult{}, errors.New("Reconciliation owner/customer link mismatch")
	}
	state, err := deps.GetCustomerState(ctx, input.CustomerID)
	if err != nil {
		return PolarPlanReconcileResult{}, err
	}
	proposed, err := ResolvePolarEntitledPlan(ctx, state, input.CustomerID, observedAt, deps.GetGraceSubscriptions)
	if err != nil {
		return PolarPlanReconcileResult{}, err
	}
	applied := false
	if input.Execute {
		applied, err = polarProjectPlan(ctx, deps, owner, proposed, observedAt, receipt, input.CustomerID,
			PolarEntitlementFingerprint(state))
		if err != nil {
			return PolarPlanReconcileResult{}, err
		}
	}
	return PolarPlanReconcileResult{
		OwnerUserID: input.OwnerUserID,
		CustomerID:  input.CustomerID,
		Executed:    input.Execute,
		Applied:     applied,
		Before: PolarPlan{
			PlanTier: owner.PlanTier,
			Until:    owner.PlanTierUntil,
		},
		Proposed: proposed,
	}, nil
}

func polarReconciliationReceipt() (string, error) {
	return "plan-reconciliation:" + wire.UUIDv4(), nil
}
