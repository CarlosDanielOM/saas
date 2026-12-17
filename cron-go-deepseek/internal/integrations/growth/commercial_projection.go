package growth

import (
	"math"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Pure projection from local billing records to commercial event drafts. No I/O.
// Mirrors commercial_projection.ts: read-only Polar journal rows and AI usage
// receipts become whitelisted events keyed by pseudonymous refs.

const (
	commercialBotChannelID       = "698614112"
	commercialSelfHostedTTSModel = "kokoro-82m/self-hosted"
	commercialEndedToleranceMs   = int64(60_000)
)

var commercialProductIDs = struct {
	Free, Premium, Pro string
}{
	Free:    "fccf0669-adab-447d-89c8-d77d8b83bea5",
	Premium: "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134",
	Pro:     "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc",
}

var commercialCreditPackIDs = []string{
	"45c32959-3fa2-41a6-855c-bbeafcf9ce3c",
	"2f446a84-69a9-42f6-96ed-6be2b31fdf0c",
	"4315e89b-bf47-4ddd-a889-e6be6056853d",
	"44d391d1-8952-408d-ad51-06200404d3ad",
	"44a6baba-e057-4af7-82c4-ec8ddd528913",
	"ac85860a-dee1-4399-9c32-932229d112c1",
}

var commercialGiftPackProductIDs = []string{
	"6e0c530d-affc-44be-a51b-e11453ef1fa7",
	"815d0efe-1d23-4fca-8762-ae3a9253b0bc",
	"7d0d5f0e-102a-4255-abf3-6f379e2da4ce",
}

var commercialGiftPackFulfillmentIDs = []string{
	"f14a61f4-a572-4c05-bf4e-1b013d0dc77a",
	"019b6291-80a0-4b31-bb09-feaaa9afe5eb",
	"3f6010b6-4108-4bf9-ab83-b035eeed6962",
}

var commercialPolarSubscriptionLifecycleTypes = []string{
	"provider.polar.subscription.created",
	"provider.polar.subscription.active",
	"provider.polar.subscription.canceled",
	"provider.polar.subscription.uncanceled",
	"provider.polar.subscription.past_due",
	"provider.polar.subscription.revoked",
}

var commercialPolarCommercialTypes = append([]string{
	"billing.order.paid", "billing.subscription.updated",
}, commercialPolarSubscriptionLifecycleTypes...)

var commercialOwnerIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{24}$`)

type commercialSkipReason string

const (
	commercialSkipIgnored    commercialSkipReason = "ignored"
	commercialSkipPreCutoff  commercialSkipReason = "pre_cutoff"
	commercialSkipZeroAmount commercialSkipReason = "zero_amount"
	commercialSkipUnpriced   commercialSkipReason = "unpriced"
	commercialSkipInvalid    commercialSkipReason = "invalid"
	commercialSkipUnowned    commercialSkipReason = "unowned"
	commercialSkipVetoed     commercialSkipReason = "vetoed"
	commercialSkipBot        commercialSkipReason = "bot"
)

type commercialPolarJournalRow struct {
	ID          string
	Type        string
	EventKey    string
	OccurredAt  any
	OwnerUserID any
	Subject     any
	Payload     any
}

type commercialUsageReceiptRow struct {
	ID             string
	ChannelID      string
	CustomerID     string
	EntryID        string
	OccurredAt     any
	EntryKind      string
	Category       string
	Operation      string
	Source         string
	AdjustmentType string
	Provider       string
	Model          string
	Credits        any
	CostUSD        any
}

type commercialOwnerKey struct {
	Kind        string // customer|channel
	CustomerID  string
	OwnerUserID string
	ChannelID   string
}

func commercialOwnerKeyID(key commercialOwnerKey) string {
	if key.Kind == "customer" {
		return "customer\x00" + key.CustomerID + "\x00" + key.OwnerUserID
	}
	return "channel\x00" + key.ChannelID + "\x00" + key.CustomerID
}

type commercialOwner struct {
	ID   string
	Plan string
}

type commercialDraft struct {
	Type           string
	Plan           string
	SubscriptionID string
	Status         string
	Cadence        string
	AmountCents    *int64
	PeriodEnd      string
	Feature        string
	Credits        int64
	CostNanos      *int64
	Kind           string
}

type commercialProjection struct {
	Skip       commercialSkipReason
	Owner      commercialOwnerKey
	OccurredAt time.Time
	Draft      *commercialDraft
	Source     string // polar|usage
	Receipt    []string
}

type commercialProductClass struct {
	Kind string // plan|free_plan|pack|gift_purchase|gift_fulfillment
	Plan string
}

func commercialClassifyProduct(productID any) *commercialProductClass {
	s, ok := productID.(string)
	if !ok || s == "" {
		return nil
	}
	switch s {
	case commercialProductIDs.Premium:
		return &commercialProductClass{Kind: "plan", Plan: "premium"}
	case commercialProductIDs.Pro:
		return &commercialProductClass{Kind: "plan", Plan: "pro"}
	case commercialProductIDs.Free:
		return &commercialProductClass{Kind: "free_plan"}
	}
	for _, id := range commercialCreditPackIDs {
		if id == s {
			return &commercialProductClass{Kind: "pack"}
		}
	}
	for _, id := range commercialGiftPackProductIDs {
		if id == s {
			return &commercialProductClass{Kind: "gift_purchase"}
		}
	}
	for _, id := range commercialGiftPackFulfillmentIDs {
		if id == s {
			return &commercialProductClass{Kind: "gift_fulfillment"}
		}
	}
	return nil
}

func commercialRecord(v any) (bson.M, bool) {
	m := doc.Map(v)
	if m == nil {
		return nil, false
	}
	return m, true
}

func commercialTextValue(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false
	}
	return s, true
}

func commercialTextString(s string) (string, bool) {
	if strings.TrimSpace(s) == "" {
		return "", false
	}
	return s, true
}

func commercialTextField(m bson.M, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	v, ok := m[key]
	if !ok {
		return "", false
	}
	return commercialTextValue(v)
}

func commercialDateValue(v any) (time.Time, bool) {
	switch d := v.(type) {
	case time.Time:
		return d, true
	case *time.Time:
		if d == nil {
			return time.Time{}, false
		}
		return *d, true
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, d)
		if err != nil {
			return time.Time{}, false
		}
		return parsed, true
	case bson.DateTime:
		t := d.Time()
		return t, !t.IsZero()
	default:
		return time.Time{}, false
	}
}

func commercialISO(v any) (string, bool) {
	t, ok := commercialDateValue(v)
	if !ok {
		return "", false
	}
	return formatWireTimestamp(t), true
}

func commercialCents(v any) (int64, bool) {
	n, ok := growthSafeInteger(v)
	if !ok || n < 0 {
		return 0, false
	}
	return n, true
}

func commercialUSDCents(amount int64, currency any) *int64 {
	if amount <= 0 || amount > commercialMaxAmountCents {
		return nil
	}
	cur, ok := currency.(string)
	if !ok || strings.ToLower(cur) != "usd" {
		return nil
	}
	return commercialInt64(amount)
}

func commercialCadenceOf(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	switch s {
	case "monthly", "month":
		return "monthly"
	case "yearly", "year":
		return "yearly"
	default:
		return ""
	}
}

func commercialLifecycleStatus(status any, cancelAtPeriodEnd any, endedAt any, periodEnd any, occurredAt time.Time) string {
	cancel, _ := cancelAtPeriodEnd.(bool)
	endedAtTime, endedAtOK := commercialDateValue(endedAt)
	ended := endedAtOK && endedAtTime.UnixMilli() <= occurredAt.UnixMilli()+commercialEndedToleranceMs
	periodEndTime, periodEndOK := commercialDateValue(periodEnd)
	statusText, _ := status.(string)
	switch statusText {
	case "trialing":
		if ended {
			return "ended"
		}
		return "trialing"
	case "active":
		if ended {
			return "ended"
		}
		if cancel {
			return "canceling"
		}
		return "active"
	case "past_due":
		if ended {
			return "ended"
		}
		return "past_due"
	case "unpaid":
		if ended {
			return "ended"
		}
		return "past_due"
	case "canceled":
		if ended {
			return "ended"
		}
		if endedAtOK {
			return "canceling"
		}
		if periodEndOK && periodEndTime.UnixMilli() > occurredAt.UnixMilli() {
			return "canceling"
		}
		return "ended"
	default:
		return ""
	}
}

func commercialUsageFeature(row commercialUsageReceiptRow) string {
	if row.Source == "moderation" || row.Operation == "contextual_moderation" {
		return "moderation"
	}
	switch row.Category {
	case "tts":
		return "tts"
	case "ai_chat", "ai_agent", "memory":
		return "ai"
	case "clip_recommendation":
		return "clips"
	default:
		return "other"
	}
}

func commercialFiniteNumber(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		f = float64(n)
	case int8:
		f = float64(n)
	case int16:
		f = float64(n)
	case int32:
		f = float64(n)
	case int64:
		f = float64(n)
	case uint:
		f = float64(n)
	case uint8:
		f = float64(n)
	case uint16:
		f = float64(n)
	case uint32:
		f = float64(n)
	case uint64:
		f = float64(n)
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func commercialJSRound(v float64) float64 {
	// JS Math.round: nearest integer, ties toward +Infinity.
	floor := math.Floor(v)
	if v-floor >= 0.5 {
		return floor + 1
	}
	return floor
}

func commercialCostNanos(row commercialUsageReceiptRow) *int64 {
	if row.CostUSD != nil {
		usd, ok := commercialFiniteNumber(row.CostUSD)
		if ok && usd >= 0 {
			nanos := math.Round(usd * 1e9)
			if !math.IsNaN(nanos) && !math.IsInf(nanos, 0) && nanos >= 0 && nanos <= float64(commercialMaxCostNanos) {
				return commercialInt64(int64(nanos))
			}
			// Known but out-of-range real cost: never substitute a fallback price.
			return nil
		}
	}
	if row.Model == commercialSelfHostedTTSModel {
		return commercialInt64(0)
	}
	return nil
}

func commercialGrantKind(adjustmentType string) string {
	switch adjustmentType {
	case "purchased_pack":
		return "pack"
	case "subscription_credits", "monthly_reset", "activation":
		return "plan"
	default:
		return "other"
	}
}

func commercialPolarDone(row commercialPolarJournalRow, owner commercialOwnerKey, occurredAt time.Time, eventKey, orderID string, draft *commercialDraft) commercialProjection {
	receipt := []string{"journal", eventKey}
	if row.Type == "billing.order.paid" && orderID != "" {
		receipt = []string{"order", orderID}
	}
	return commercialProjection{
		Owner: owner, OccurredAt: occurredAt, Draft: draft, Source: "polar", Receipt: receipt,
	}
}

func commercialProjectPolarRow(row commercialPolarJournalRow, cutoffAt time.Time) commercialProjection {
	if !containsString(commercialPolarCommercialTypes, row.Type) {
		return commercialProjection{Skip: commercialSkipIgnored}
	}
	occurredAt, occurredOK := commercialDateValue(row.OccurredAt)
	eventKey, eventKeyOK := commercialTextString(row.EventKey)
	subject, subjectOK := commercialRecord(row.Subject)
	payload, payloadOK := commercialRecord(row.Payload)
	if !occurredOK || !eventKeyOK || !payloadOK || !subjectOK {
		return commercialProjection{Skip: commercialSkipInvalid}
	}
	if doc.String(subject, "provider") != "polar" || doc.String(subject, "kind") != "customer" {
		return commercialProjection{Skip: commercialSkipInvalid}
	}
	subjectID, subjectIDOK := commercialTextValue(doc.Get(subject, "id"))
	if !subjectIDOK {
		return commercialProjection{Skip: commercialSkipInvalid}
	}
	if occurredAt.UnixMilli() < cutoffAt.UnixMilli() {
		return commercialProjection{Skip: commercialSkipPreCutoff}
	}
	customerID := subjectID
	ownerUserID := ""
	if raw, ok := row.OwnerUserID.(string); ok && commercialOwnerIDPattern.MatchString(raw) {
		ownerUserID = strings.ToLower(raw)
	}
	owner := commercialOwnerKey{Kind: "customer", CustomerID: customerID, OwnerUserID: ownerUserID}
	orderID, _ := commercialTextField(payload, "orderId")

	if row.Type == "billing.order.paid" {
		if orderID == "" {
			return commercialProjection{Skip: commercialSkipInvalid}
		}
		payloadCustomer, ok := payload["customerId"].(string)
		if !ok || payloadCustomer != customerID {
			return commercialProjection{Skip: commercialSkipInvalid}
		}
		paid, ok := payload["paid"].(bool)
		if !ok || !paid {
			return commercialProjection{Skip: commercialSkipInvalid}
		}
		product := commercialClassifyProduct(payload["productId"])
		if product == nil || product.Kind == "free_plan" || product.Kind == "gift_fulfillment" {
			return commercialProjection{Skip: commercialSkipIgnored}
		}
		totalRaw, hasTotal := payload["totalAmount"]
		if !hasTotal {
			return commercialProjection{Skip: commercialSkipUnpriced}
		}
		total, totalOK := commercialCents(totalRaw)
		if !totalOK {
			return commercialProjection{Skip: commercialSkipInvalid}
		}
		if total == 0 {
			return commercialProjection{Skip: commercialSkipZeroAmount}
		}
		amount := commercialUSDCents(total, payload["currency"])
		if product.Kind == "plan" {
			subscriptionID, subscriptionOK := commercialTextField(payload, "subscriptionId")
			cadence := commercialCadenceOf(payload["cadence"])
			if !subscriptionOK || cadence == "" {
				return commercialProjection{Skip: commercialSkipInvalid}
			}
			periodEnd, _ := commercialISO(payload["periodEnd"])
			draft := &commercialDraft{
				Type: "subscription_paid", Plan: product.Plan, SubscriptionID: subscriptionID,
				Cadence: cadence, AmountCents: amount, PeriodEnd: periodEnd,
			}
			return commercialPolarDone(row, owner, occurredAt, eventKey, orderID, draft)
		}
		draft := &commercialDraft{Type: "pack_paid", AmountCents: amount}
		return commercialPolarDone(row, owner, occurredAt, eventKey, orderID, draft)
	}

	var subID, subProductID, subStatus, subInterval, subIntervalCount any
	var subAmount, subCurrency, subCancelAtPeriodEnd, subEndedAt, subPeriodEnd any
	if row.Type == "billing.subscription.updated" {
		payloadCustomer, ok := payload["customerId"].(string)
		if !ok || payloadCustomer != customerID {
			return commercialProjection{Skip: commercialSkipInvalid}
		}
		subID = payload["subscriptionId"]
		subProductID = payload["productId"]
		subStatus = payload["status"]
		subInterval = payload["cadence"]
		subIntervalCount = payload["intervalCount"]
		subAmount = payload["amount"]
		subCurrency = payload["currency"]
		subCancelAtPeriodEnd = payload["cancelAtPeriodEnd"]
		subEndedAt = payload["endedAt"]
		subPeriodEnd = payload["periodEnd"]
	} else {
		d, ok := commercialRecord(payload["providerData"])
		if !ok {
			return commercialProjection{Skip: commercialSkipInvalid}
		}
		var embedded any
		if customer, ok := commercialRecord(d["customer"]); ok {
			embedded = customer["id"]
		}
		check := embedded
		if raw, ok := d["customerId"]; ok && raw != nil {
			check = raw
		}
		checkString, ok := check.(string)
		if !ok || checkString != customerID {
			return commercialProjection{Skip: commercialSkipInvalid}
		}
		subID = d["id"]
		subProductID = d["productId"]
		subStatus = d["status"]
		subInterval = d["recurringInterval"]
		subIntervalCount = d["recurringIntervalCount"]
		subAmount = d["amount"]
		subCurrency = d["currency"]
		subCancelAtPeriodEnd = d["cancelAtPeriodEnd"]
		subEndedAt = d["endedAt"]
		statusText, _ := d["status"].(string)
		if statusText == "canceled" {
			subPeriodEnd = commercialCoalesce(d["endsAt"], d["endedAt"], d["currentPeriodEnd"])
		} else {
			var cancelEnds any
			if cancel, _ := d["cancelAtPeriodEnd"].(bool); cancel {
				cancelEnds = d["endsAt"]
			}
			subPeriodEnd = commercialCoalesce(d["currentPeriodEnd"], cancelEnds)
		}
	}
	product := commercialClassifyProduct(subProductID)
	if product == nil || product.Kind != "plan" {
		return commercialProjection{Skip: commercialSkipIgnored}
	}
	subscriptionID, subscriptionOK := commercialTextValue(subID)
	cadence := commercialCadenceOf(subInterval)
	if !subscriptionOK || cadence == "" {
		return commercialProjection{Skip: commercialSkipInvalid}
	}
	if subIntervalCount != nil && !commercialStrictEqualsOne(subIntervalCount) {
		return commercialProjection{Skip: commercialSkipIgnored}
	}
	status := commercialLifecycleStatus(subStatus, subCancelAtPeriodEnd, subEndedAt, subPeriodEnd, occurredAt)
	if status == "" {
		return commercialProjection{Skip: commercialSkipIgnored}
	}
	var amountCents *int64
	if recurring, ok := commercialCents(subAmount); ok {
		amountCents = commercialUSDCents(recurring, subCurrency)
	}
	periodEnd, _ := commercialISO(subPeriodEnd)
	draft := &commercialDraft{
		Type: "subscription_state", Plan: product.Plan, SubscriptionID: subscriptionID,
		Status: status, Cadence: cadence, AmountCents: amountCents, PeriodEnd: periodEnd,
	}
	return commercialPolarDone(row, owner, occurredAt, eventKey, orderID, draft)
}

func commercialCoalesce(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func commercialStrictEqualsOne(v any) bool {
	f, ok := commercialFiniteNumber(v)
	return ok && f == 1
}

func commercialProjectUsageReceipt(row commercialUsageReceiptRow, cutoffAt time.Time) commercialProjection {
	occurredAt, occurredOK := commercialDateValue(row.OccurredAt)
	channelID, channelOK := commercialTextString(row.ChannelID)
	customerID, customerOK := commercialTextString(row.CustomerID)
	entryID, entryOK := commercialTextString(row.EntryID)
	credits, creditsOK := commercialFiniteNumber(row.Credits)
	if !occurredOK || !channelOK || !customerOK || !entryOK || !creditsOK {
		return commercialProjection{Skip: commercialSkipInvalid}
	}
	if occurredAt.UnixMilli() < cutoffAt.UnixMilli() {
		return commercialProjection{Skip: commercialSkipPreCutoff}
	}
	if channelID == commercialBotChannelID {
		return commercialProjection{Skip: commercialSkipBot}
	}
	owner := commercialOwnerKey{Kind: "channel", ChannelID: channelID, CustomerID: customerID}
	done := func(draft *commercialDraft) commercialProjection {
		return commercialProjection{
			Owner: owner, OccurredAt: occurredAt, Draft: draft, Source: "usage",
			Receipt: []string{"receipt", channelID, customerID, entryID},
		}
	}
	rounded := commercialJSRound(credits)
	if math.Abs(rounded) > float64(commercialMaxCredits) {
		return commercialProjection{Skip: commercialSkipInvalid}
	}
	if row.EntryKind == "usage" && rounded >= 0 {
		draft := &commercialDraft{
			Type: "usage", Feature: commercialUsageFeature(row), Credits: int64(rounded),
			CostNanos: commercialCostNanos(row),
		}
		return done(draft)
	}
	if row.EntryKind != "adjustment" && row.EntryKind != "usage" {
		return commercialProjection{Skip: commercialSkipInvalid}
	}
	if rounded < 0 {
		draft := &commercialDraft{Type: "grant", Credits: int64(-rounded), Kind: commercialGrantKind(row.AdjustmentType)}
		return done(draft)
	}
	if rounded > 0 {
		draft := &commercialDraft{Type: "debit", Credits: int64(rounded)}
		return done(draft)
	}
	return commercialProjection{Skip: commercialSkipIgnored}
}

// commercialFinalizeEvent builds and serializes one event from a projection.
func commercialFinalizeEvent(projection commercialProjection, owner commercialOwner, ids *commercialIDs) (commercialSerializedEvent, error) {
	draft := projection.Draft
	if draft == nil {
		return commercialSerializedEvent{}, commercialFail("type", "unknown commercial draft")
	}
	eventID, err := ids.eventID(draft.Type, projection.Source, projection.Receipt)
	if err != nil {
		return commercialSerializedEvent{}, err
	}
	creatorRef, err := ids.creatorRef(owner.ID)
	if err != nil {
		return commercialSerializedEvent{}, err
	}
	input := map[string]any{
		"event_id":    eventID,
		"occurred_at": projection.OccurredAt,
		"type":        draft.Type,
		"creator_ref": creatorRef,
	}
	switch draft.Type {
	case "subscription_paid":
		subscriptionRef, err := ids.subscriptionRef(draft.SubscriptionID)
		if err != nil {
			return commercialSerializedEvent{}, err
		}
		input["plan"] = draft.Plan
		input["subscription_ref"] = subscriptionRef
		input["cadence"] = draft.Cadence
		if draft.AmountCents != nil {
			input["amount_cents"] = *draft.AmountCents
		}
		if draft.PeriodEnd != "" {
			input["period_end"] = draft.PeriodEnd
		}
	case "subscription_state":
		subscriptionRef, err := ids.subscriptionRef(draft.SubscriptionID)
		if err != nil {
			return commercialSerializedEvent{}, err
		}
		input["plan"] = draft.Plan
		input["subscription_ref"] = subscriptionRef
		input["status"] = draft.Status
		input["cadence"] = draft.Cadence
		if draft.AmountCents != nil {
			input["amount_cents"] = *draft.AmountCents
		}
		if draft.PeriodEnd != "" {
			input["period_end"] = draft.PeriodEnd
		}
	case "pack_paid":
		input["plan"] = owner.Plan
		if draft.AmountCents != nil {
			input["amount_cents"] = *draft.AmountCents
		}
	case "usage":
		input["plan"] = owner.Plan
		input["feature"] = draft.Feature
		input["credits"] = draft.Credits
		if draft.CostNanos != nil {
			input["cost_nanos"] = *draft.CostNanos
		}
	case "grant":
		input["plan"] = owner.Plan
		input["credits"] = draft.Credits
		input["kind"] = draft.Kind
	case "debit":
		input["plan"] = owner.Plan
		input["credits"] = draft.Credits
	default:
		return commercialSerializedEvent{}, commercialFail("type", "unknown commercial draft")
	}
	return commercialSerializeEvent(input)
}
