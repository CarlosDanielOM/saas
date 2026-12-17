package domain

import (
	"context"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

// PolarEntitlementFingerprint mirrors polarEntitlementFingerprint: a sorted,
// SHA-256 fingerprint of the normalized subscription/grant entitlement set.
// Dates serialize as JavaScript Date#toISOString values with millisecond
// precision so retained v1 JSON and SDK Dates hash identically.
func PolarEntitlementFingerprint(state PolarEntitlementState) string {
	subscriptions := make([]string, 0, len(state.ActiveSubscriptions))
	for _, subscription := range state.ActiveSubscriptions {
		row := []any{
			subscription.ID,
			subscription.ProductID,
			subscription.Status,
			polarFingerprintDate(subscription.CurrentPeriodEnd),
			polarFingerprintDate(subscription.EndsAt),
			polarFingerprintDate(subscription.TrialStart),
			polarFingerprintDate(subscription.TrialEnd),
		}
		subscriptions = append(subscriptions, polarMustJSON(row))
	}
	sort.Strings(subscriptions)
	grants := make([]string, 0, len(state.GrantedBenefits))
	for _, grant := range state.GrantedBenefits {
		row := []any{grant.ID, grant.BenefitID}
		grants = append(grants, polarMustJSON(row))
	}
	sort.Strings(grants)
	canonical := "[[" + strings.Join(subscriptions, ",") + "],[" + strings.Join(grants, ",") + "]]"
	return wire.SHA256Hex([]byte(canonical))
}

// PolarEntitlementFingerprintPayload computes the same fingerprint for the
// retained customer.state_changed payload arrays (camelCase fields).
func PolarEntitlementFingerprintPayload(payload bson.M) (string, error) {
	activeRaw, activeExists := lookupField(payload, "activeSubscriptions")
	grantedRaw, grantedExists := lookupField(payload, "grantedBenefits")
	if !activeExists || !grantedExists {
		return "", errors.New("Polar entitlement state is missing or belongs to another customer")
	}
	active, activeOK := arrayValues(activeRaw)
	if !activeOK {
		return "", errors.New("Polar entitlement state is missing or belongs to another customer")
	}
	granted, grantedOK := arrayValues(grantedRaw)
	if !grantedOK {
		return "", errors.New("Polar entitlement state is missing or belongs to another customer")
	}
	return polarEntitlementFingerprintPayloadValues(active, granted)
}

// polarEntitlementFingerprintPayloadValues fingerprints raw retained payload
// arrays already extracted from customer.state_changed.
func polarEntitlementFingerprintPayloadValues(active, granted []any) (string, error) {
	subscriptions := make([]string, 0, len(active))
	for _, raw := range active {
		record, ok := plainRecord(raw)
		if !ok {
			return "", errors.New("Malformed Polar entitlement subscription")
		}
		currentPeriodEnd, err := polarPayloadDate(record, "currentPeriodEnd")
		if err != nil {
			return "", err
		}
		endsAt, err := polarPayloadDate(record, "endsAt")
		if err != nil {
			return "", err
		}
		trialStart, err := polarPayloadDate(record, "trialStart")
		if err != nil {
			return "", err
		}
		trialEnd, err := polarPayloadDate(record, "trialEnd")
		if err != nil {
			return "", err
		}
		row := []any{
			polarPayloadText(record, "id"),
			polarPayloadText(record, "productId"),
			polarPayloadText(record, "status"),
			currentPeriodEnd,
			endsAt,
			trialStart,
			trialEnd,
		}
		subscriptions = append(subscriptions, polarMustJSON(row))
	}
	sort.Strings(subscriptions)
	grants := make([]string, 0, len(granted))
	for _, raw := range granted {
		record, ok := plainRecord(raw)
		if !ok {
			return "", errors.New("Malformed Polar entitlement grant")
		}
		row := []any{polarPayloadText(record, "id"), polarPayloadText(record, "benefitId")}
		grants = append(grants, polarMustJSON(row))
	}
	sort.Strings(grants)
	canonical := "[[" + strings.Join(subscriptions, ",") + "],[" + strings.Join(grants, ",") + "]]"
	return wire.SHA256Hex([]byte(canonical)), nil
}

func polarPayloadText(record map[string]any, key string) any {
	value, exists := lookupField(record, key)
	if !exists || value == nil {
		return nil
	}
	if text, ok := value.(string); ok {
		return text
	}
	return value
}

func polarPayloadDate(record map[string]any, key string) (any, error) {
	value, exists := lookupField(record, key)
	if !exists || value == nil {
		return nil, nil
	}
	parsed, err := polarParseDateValue(value)
	if err != nil {
		return nil, err
	}
	if parsed == nil {
		return nil, nil
	}
	return polarFormatJSDate(*parsed), nil
}

func polarMustJSON(value any) string {
	encoded, err := wire.MarshalJSON(value)
	if err != nil {
		return "null"
	}
	return string(encoded)
}

func polarFingerprintDate(value *time.Time) any {
	if value == nil {
		return nil
	}
	return polarFormatJSDate(*value)
}

func polarFormatJSDate(value time.Time) string {
	return wire.FormatISO(polarNormalizeDate(value))
}

// PolarFormatISODate formats a timestamp exactly like Date#toISOString for the
// millisecond range used by Polar snapshots.
func PolarFormatISODate(value time.Time) string {
	return polarFormatJSDate(value)
}

func polarNormalizeDate(value time.Time) time.Time {
	return time.UnixMilli(value.UnixMilli()).UTC()
}

func polarParseDateValue(value any) (*time.Time, error) {
	switch typed := value.(type) {
	case nil:
		return nil, nil
	case time.Time:
		normalized := polarNormalizeDate(typed)
		return &normalized, nil
	case *time.Time:
		if typed == nil {
			return nil, nil
		}
		normalized := polarNormalizeDate(*typed)
		return &normalized, nil
	case bson.DateTime:
		normalized := polarNormalizeDate(typed.Time())
		return &normalized, nil
	case string:
		if wire.TrimSpace(typed) == "" {
			return nil, errors.New("Polar entitlement has an invalid expiry")
		}
		parsed, err := time.Parse(time.RFC3339Nano, typed)
		if err != nil {
			return nil, errors.New("Polar entitlement has an invalid expiry")
		}
		normalized := polarNormalizeDate(parsed)
		return &normalized, nil
	default:
		return nil, errors.New("Polar entitlement has an invalid expiry")
	}
}

// PolarPlanCacheVersion mirrors planCacheVersion(at, key): a fixed-width
// millisecond prefix and the event key, or "" when either input is missing.
func PolarPlanCacheVersion(at *time.Time, key string) string {
	if at == nil || key == "" {
		return ""
	}
	text := strconv.FormatInt(at.UnixMilli(), 10)
	if len(text) < 13 {
		text = strings.Repeat("0", 13-len(text)) + text
	}
	return text + ":" + key
}

// PolarEqualTimeMillis compares optional timestamps at millisecond precision,
// treating two nil values as equal.
func PolarEqualTimeMillis(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.UnixMilli() == b.UnixMilli()
}

func polarTimeAfterMillis(a *time.Time, b time.Time) bool {
	if a == nil {
		return false
	}
	return a.UnixMilli() > b.UnixMilli()
}

func polarNumberGreaterThanZero(value any) bool {
	number, ok := polarToFiniteNumber(value)
	return ok && number > 0
}

func polarToFiniteNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		number := float64(typed)
		return number, !math.IsNaN(number) && !math.IsInf(number, 0)
	case float64:
		return typed, !math.IsNaN(typed) && !math.IsInf(typed, 0)
	case string:
		text := wire.TrimSpace(typed)
		if text == "" {
			return 0, true
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return math.NaN(), true
		}
		return parsed, !math.IsNaN(parsed) && !math.IsInf(parsed, 0)
	default:
		return math.NaN(), true
	}
}

func polarPayloadCustomerID(event Envelope) (string, bool) {
	if value, exists := lookupField(event.Payload, "customerId"); exists && value != nil {
		if text, ok := value.(string); ok {
			return text, true
		}
		return "", true
	}
	if event.Subject != nil && event.Subject.Kind == "customer" {
		return event.Subject.ID, true
	}
	return "", false
}

func polarKnownPlanProduct(value any) bool {
	text, ok := value.(string)
	if !ok {
		return false
	}
	return text == PolarProductFreeID || text == PolarProductPremiumID || text == PolarProductProID
}

func polarPlanEventType(eventType string) bool {
	for _, candidate := range PolarPlanEventTypes {
		if candidate == eventType {
			return true
		}
	}
	return false
}

func polarTierForProduct(productID string) string {
	switch productID {
	case PolarProductProID:
		return "pro"
	case PolarProductPremiumID:
		return "premium"
	default:
		return "free"
	}
}

func polarTierRank(tier string) int {
	switch tier {
	case "pro":
		return 2
	case "premium":
		return 1
	default:
		return 0
	}
}

// ResolvePolarEntitledPlan mirrors resolvePolarEntitledPlan: current provider
// subscription membership (never the webhook product/status) decides access.
// Grace requires a live past_due subscription linked to a still-granted
// benefit matching both grant and benefit ID for this customer.
func ResolvePolarEntitledPlan(
	ctx context.Context,
	state PolarEntitlementState,
	customerID string,
	now time.Time,
	getGraceSubscriptions func(context.Context, string, []PolarEntitlementGrant) ([]PolarEntitlementSubscription, error),
) (PolarPlan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if state.ID != customerID || state.ActiveSubscriptions == nil || state.GrantedBenefits == nil {
		return PolarPlan{}, errors.New("Polar entitlement state is missing or belongs to another customer")
	}
	plan := PolarPlan{PlanTier: "free"}
	include := func(subscription PolarEntitlementSubscription, grace bool) error {
		if subscription.ID == "" || subscription.ProductID == "" || subscription.Status == "" {
			return errors.New("Malformed Polar entitlement subscription")
		}
		planTier := polarTierForProduct(subscription.ProductID)
		if planTier == "free" {
			return nil
		}
		var until *time.Time
		if !grace {
			expiry, err := polarSubscriptionExpiry(subscription)
			if err != nil {
				return err
			}
			until = expiry
			if until != nil && !until.After(now) {
				return nil
			}
		}
		if polarTierRank(planTier) > polarTierRank(plan.PlanTier) {
			plan = PolarPlan{PlanTier: planTier, Until: until}
		} else if planTier == plan.PlanTier &&
			(until == nil || (plan.Until != nil && until.After(*plan.Until))) {
			plan.Until = until
		}
		return nil
	}
	for _, subscription := range state.ActiveSubscriptions {
		if subscription.Status != "active" && subscription.Status != "trialing" {
			continue
		}
		if err := include(subscription, false); err != nil {
			return PolarPlan{}, err
		}
	}
	if len(state.GrantedBenefits) > 0 && plan.PlanTier != "pro" {
		for _, grant := range state.GrantedBenefits {
			if grant.ID == "" || grant.BenefitID == "" {
				return PolarPlan{}, errors.New("Malformed Polar entitlement grant")
			}
		}
		if getGraceSubscriptions == nil {
			return PolarPlan{}, errors.New("Polar grace lookup is unavailable")
		}
		graceSubscriptions, err := getGraceSubscriptions(ctx, customerID, state.GrantedBenefits)
		if err != nil {
			return PolarPlan{}, err
		}
		for _, subscription := range graceSubscriptions {
			if subscription.CustomerID != customerID {
				return PolarPlan{}, errors.New("Polar grace subscription customer mismatch")
			}
			if subscription.Status != "past_due" {
				continue
			}
			if err := include(subscription, true); err != nil {
				return PolarPlan{}, err
			}
		}
	}
	return plan, nil
}

func polarSubscriptionExpiry(subscription PolarEntitlementSubscription) (*time.Time, error) {
	dates := make([]*time.Time, 0, 3)
	for _, date := range []*time.Time{subscription.CurrentPeriodEnd, subscription.EndsAt} {
		if date != nil {
			dates = append(dates, date)
		}
	}
	if subscription.Status == "trialing" && subscription.TrialEnd != nil {
		dates = append(dates, subscription.TrialEnd)
	}
	if len(dates) == 0 {
		return nil, nil
	}
	earliest := *dates[0]
	for _, date := range dates[1:] {
		if date.Before(earliest) {
			earliest = *date
		}
	}
	normalized := polarNormalizeDate(earliest)
	return &normalized, nil
}
