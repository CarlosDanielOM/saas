package usage

import (
	"math"
	"regexp"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
)

// Shared ledger constants (ai_usage_ledger.ts and ai_usage_receipts.ts).
const (
	ReceiptQueueKey          = "cron:ai-usage-receipts:queue"
	ReceiptProcessingKey     = "cron:ai-usage-receipts:processing"
	ReportVersion            = 3
	ReceiptSchemaVersion     = 1
	ItemizationStartedAt     = "2026-09-18T19:30:00.000Z"
	ReceiptsCollection       = "ai_usage_receipts"
	DailyCollection          = "ai_usage_dailies" // mongoose pluralizes the ai_usage_daily model
	LedgerStatesCollection   = "ai_usage_ledger_states"
	DashboardsCollection     = "ai_usage_dashboards"
	UsersCollection          = "users"
	TierFree, TierPremium    = "free", "premium"
	TierPro                  = "pro"
	maxNullableStringRunes   = 128
	maxActorNameRunes        = 64
	generationKeyPrefix      = "twitch:"
	generationKeySuffix      = ":ai:usage-receipts:generation"
	receiptCategoryUncounted = "uncategorized"
)

var validCategories = map[string]bool{
	"tts": true, "ai_chat": true, "ai_agent": true, "memory": true, "clip_recommendation": true,
	"credit_adjustment": true, "other": true, "uncategorized": true,
}

// ValidTier is validTier / normalizeTier: anything else is free.
func ValidTier(value any) string {
	switch value {
	case TierPremium:
		return TierPremium
	case TierPro:
		return TierPro
	}
	return TierFree
}

// RetentionDays is getAiUsageRetentionDays.
func RetentionDays(planTier any) int {
	switch ValidTier(planTier) {
	case TierPro:
		return 90
	case TierPremium:
		return 60
	}
	return 30
}

// GenerationKey is the read-cache generation every ledger write bumps.
func GenerationKey(channelID string) string {
	return generationKeyPrefix + channelID + generationKeySuffix
}

func safeCategory(value any) string {
	if s, ok := value.(string); ok && validCategories[s] {
		return s
	}
	return receiptCategoryUncounted
}

// nullableString keeps a trimmed, non-empty string of at most 128 code points.
func nullableString(value any) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	s = doc.TrimSpace(s)
	if s == "" {
		return nil
	}
	s = doc.LimitRunes(s, maxNullableStringRunes)
	return &s
}

// ledgerNumber is finiteNumber in ai_usage_ledger.ts (Number(null) is 0).
func ledgerNumber(value any, present bool) *float64 {
	n := jsToNumber(value, present)
	if !doc.IsFinite(n) {
		return nil
	}
	return &n
}

func costUSD(value any) *float64 {
	n, ok := value.(float64)
	if !ok || !doc.IsFinite(n) || n < 0 {
		return nil
	}
	return &n
}

// Transaction is AiUsageTransaction.
type Transaction struct {
	ID             string
	RequestID      *string
	OccurredAt     string
	EntryKind      string
	Category       string
	Operation      string
	Source         *string
	AdjustmentType *string
	Provider       string
	Model          *string
	Quantity       *float64
	Unit           *string
	Credits        float64
	ResourceType   *string
	ResourceID     *string
	Itemized       bool
	ActorID        *string
	ActorLogin     *string
	ActorName      *string
	Voice          *string
	CostUSD        *float64
	// Discount is "brand_banner" when the logo banner discount saved credits on
	// this charge; ListCredits is the price before it. Both or neither.
	Discount    *string
	ListCredits *float64
}

// receiptDiscount keeps only a real brand_banner saving (both fields or none).
func receiptDiscount(discount, listCredits any, credits float64) (*string, *float64) {
	list, ok := billing.ReceiptDiscount(discount, listCredits, credits)
	if !ok {
		return nil, nil
	}
	return strPtr(billing.BrandBannerDiscount), &list
}

// QueuedReceipt is QueuedAiUsageReceipt.
type QueuedReceipt struct {
	Transaction
	ChannelID     string
	CustomerID    string
	ReceiptSource *string
	EnqueuedAt    time.Time `json:"-" bson:"-"`
}

var (
	twitchID    = regexp.MustCompile(`^[0-9]{1,20}$`)
	twitchLogin = regexp.MustCompile(`^[a-z0-9_]{1,25}$`)
)

func stripControls(s string) string {
	return strings.Map(func(r rune) rune {
		if r <= 0x1f || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// Actor is the chatter, viewer or dashboard user behind a usage entry.
type Actor struct {
	ID, Login, Name any // strings, or nil
}

// receiptActor drops anything that is not a Twitch id or login.
func receiptActor(actor Actor) (id, login, name *string) {
	idText, _ := actor.ID.(string)
	loginText, _ := actor.Login.(string)
	nameText, _ := actor.Name.(string)
	idText = doc.TrimSpace(idText)
	loginText = jsLower(doc.TrimSpace(loginText))
	nameText = doc.LimitRunes(doc.TrimSpace(stripControls(nameText)), maxActorNameRunes)
	if twitchID.MatchString(idText) {
		id = &idText
	}
	if twitchLogin.MatchString(loginText) {
		login = &loginText
	}
	if nameText != "" {
		name = &nameText
	}
	return
}

func oneOf(value any, options ...string) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	for _, option := range options {
		if s == option {
			return &s
		}
	}
	return nil
}

// ParseQueuedReceipt is parseQueuedAiUsageReceipt; ok is false for a
// malformed entry, which the worker dead-letters at once.
func ParseQueuedReceipt(raw string) (QueuedReceipt, bool) {
	parsed, ok := parseObject(raw)
	if !ok {
		return QueuedReceipt{}, false
	}
	get := func(key string) (any, bool) { v, ok := parsed[key]; return v, ok }
	channelID, hasChannel := get("channelID")
	customerID, hasCustomer := get("customerId")
	id, hasID := get("id")
	occurredRaw, hasOccurred := get("occurredAt")
	occurredText := ""
	if jsTruthy(occurredRaw, hasOccurred) {
		occurredText = jsToString(occurredRaw)
	}
	occurredAt, validDate := ParseDate(occurredText)
	creditsRaw, hasCredits := get("credits")
	credits := ledgerNumber(creditsRaw, hasCredits)
	if !jsTruthy(channelID, hasChannel) || !jsTruthy(customerID, hasCustomer) || !jsTruthy(id, hasID) || !validDate || credits == nil {
		return QueuedReceipt{}, false
	}
	entryKind := "usage"
	if parsed["entryKind"] == "adjustment" || *credits < 0 {
		entryKind = "adjustment"
	}
	operation := "usage"
	if op := nullableString(parsed["operation"]); op != nil {
		operation = *op
	}
	provider := "unknown"
	if p := nullableString(parsed["provider"]); p != nil {
		provider = *p
	}
	quantityRaw, hasQuantity := get("quantity")
	actorID, actorLogin, actorName := receiptActor(Actor{parsed["actorId"], parsed["actorLogin"], parsed["actorName"]})
	queued, _ := parsed["enqueuedAt"].(string)
	enqueuedAt, _ := time.Parse(time.RFC3339Nano, queued)
	receipt := QueuedReceipt{
		EnqueuedAt: enqueuedAt,
		ChannelID:  jsToString(channelID),
		CustomerID: jsToString(customerID),
		Transaction: Transaction{
			ID:         jsToString(id),
			RequestID:  nullableString(parsed["requestId"]),
			OccurredAt: ISO(occurredAt),
			EntryKind:  entryKind,
			Category:   safeCategory(parsed["category"]),
			Operation:  operation,
			Source:     nullableString(parsed["source"]),
			AdjustmentType: ClassifyAdjustment(AdjustmentInput{
				EntryKind: entryKind, Operation: parsed["operation"], Source: parsed["source"],
				Reason: parsed["reason"], AdjustmentType: parsed["adjustmentType"],
			}),
			Provider:     provider,
			Model:        nullableString(parsed["model"]),
			Quantity:     ledgerNumber(quantityRaw, hasQuantity),
			Unit:         oneOf(parsed["unit"], "characters", "tokens", "minutes"),
			Credits:      *credits,
			ResourceType: oneOf(parsed["resourceType"], "speech", "voice_preview", "llm_generation", "vod_analysis"),
			ResourceID:   nullableString(parsed["resourceId"]),
			Itemized:     parsed["itemized"] == true,
			ActorID:      actorID,
			ActorLogin:   actorLogin,
			ActorName:    actorName,
			Voice:        nullableString(parsed["voice"]),
			CostUSD:      costUSD(parsed["costUsd"]),
		},
		ReceiptSource: nullableString(parsed["receiptSource"]),
	}
	receipt.Discount, receipt.ListCredits = receiptDiscount(parsed["discount"], parsed["listCredits"], *credits)
	return receipt, true
}

// ReceiptInput is the input of buildQueuedAiUsageReceipt.
type ReceiptInput struct {
	ChannelID, CustomerID string
	OccurredAt            time.Time // zero means now
	Context               Context
	Credits               float64
	CostUSD               *float64 // USD the provider charged, already normalized
	Discount              string   // the Polar event's discount ("brand_banner" or empty)
	ListCredits           *float64 // the Polar event's credits_list
}

// BuildQueuedReceipt is buildQueuedAiUsageReceipt; ok is false when the
// receipt cannot be recorded.
func BuildQueuedReceipt(in ReceiptInput, now time.Time) (QueuedReceipt, bool) {
	occurredAt := in.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = now
	}
	if in.ChannelID == "" || in.CustomerID == "" || !doc.IsFinite(in.Credits) {
		return QueuedReceipt{}, false
	}
	c := in.Context
	var details ReceiptDetails
	if c.Receipt != nil {
		details = *c.Receipt
	}
	source := nullableString(details.Source)
	if source == nil {
		source = strPtr(c.Source)
	}
	model := (*string)(nil)
	if c.Model != "" {
		model = strPtr(c.Model)
	} else {
		model = nullableString(details.Model)
	}
	var requestID *string
	if c.RequestID != "" {
		requestID = strPtr(c.RequestID)
	}
	actorID, actorLogin, actorName := receiptActor(details.Actor)
	var cost *float64
	if in.CostUSD != nil {
		cost = costUSD(*in.CostUSD)
	}
	var list any
	if in.ListCredits != nil {
		list = *in.ListCredits
	}
	discount, listCredits := receiptDiscount(in.Discount, list, in.Credits)
	return QueuedReceipt{
		ChannelID:  in.ChannelID,
		CustomerID: in.CustomerID,
		Transaction: Transaction{
			ID:         c.EntryID,
			RequestID:  requestID,
			OccurredAt: ISO(occurredAt),
			EntryKind:  c.EntryKind,
			Category:   safeCategory(c.Category),
			Operation:  c.Operation,
			Source:     source,
			AdjustmentType: ClassifyAdjustment(AdjustmentInput{
				EntryKind: c.EntryKind, Operation: c.Operation, Source: c.Source, AdjustmentType: nil,
			}),
			Provider:     c.Provider,
			Model:        model,
			Quantity:     c.Quantity,
			Unit:         optionalString(c.Unit),
			Credits:      in.Credits,
			ResourceType: optionalString(c.ResourceType),
			ResourceID:   optionalString(c.ResourceID),
			Itemized:     true,
			ActorID:      actorID,
			ActorLogin:   actorLogin,
			ActorName:    actorName,
			Voice:        nullableString(details.Voice),
			CostUSD:      cost,
			Discount:     discount,
			ListCredits:  listCredits,
		},
		ReceiptSource: nullableString(details.Source),
	}, true
}

func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// QueueJSON is JSON.stringify({ ...receipt, enqueuedAt }) as
// enqueueAiUsageReceipt writes it. Extras are present only when set.
func (r QueuedReceipt) QueueJSON(enqueuedAt time.Time) string {
	o := Object{
		{"channelID", r.ChannelID}, {"customerId", r.CustomerID}, {"id", r.ID},
		{"requestId", r.RequestID}, {"occurredAt", r.OccurredAt}, {"entryKind", r.EntryKind},
		{"category", r.Category}, {"operation", r.Operation}, {"source", r.Source},
		{"adjustmentType", r.AdjustmentType}, {"provider", r.Provider}, {"model", r.Model},
		{"quantity", r.Quantity}, {"unit", r.Unit}, {"credits", r.Credits},
		{"resourceType", r.ResourceType}, {"resourceId", r.ResourceID}, {"itemized", r.Itemized},
	}
	for _, extra := range []struct {
		key string
		set bool
		v   any
	}{
		{"actorId", r.ActorID != nil, r.ActorID}, {"actorLogin", r.ActorLogin != nil, r.ActorLogin},
		{"actorName", r.ActorName != nil, r.ActorName}, {"voice", r.Voice != nil, r.Voice},
		{"costUsd", r.CostUSD != nil, r.CostUSD}, {"receiptSource", r.ReceiptSource != nil, r.ReceiptSource},
		{"discount", r.Discount != nil, r.Discount}, {"listCredits", r.ListCredits != nil, r.ListCredits},
	} {
		if extra.set {
			o = append(o, Field{extra.key, extra.v})
		}
	}
	o = append(o, Field{"enqueuedAt", ISO(enqueuedAt)})
	return StringifyJSON(o)
}

func expiryFor(occurredAt time.Time, planTier string) time.Time {
	return occurredAt.Add(time.Duration(RetentionDays(planTier)) * 24 * time.Hour)
}

func nullable(p *string) any {
	if p == nil || *p == "" {
		return nil
	}
	return *p
}

func nullableNumber(p *float64) any {
	if p == nil {
		return nil
	}
	return doc.NumberValue(*p)
}

// receiptDocument is the stored ai_usage_receipts document, in schema order.
// The returned adjustment type is separate so the backfill can $set it.
func receiptDocument(r QueuedReceipt, planTier string) (bson.D, any, time.Time, error) {
	occurredAt, ok := ParseDate(r.OccurredAt)
	if !ok {
		return nil, nil, time.Time{}, errInvalidTime
	}
	adjustment := r.AdjustmentType
	if adjustment == nil || *adjustment == "" {
		adjustment = ClassifyAdjustment(AdjustmentInput{
			EntryKind: r.EntryKind, Operation: r.Operation, Source: ptrValue(r.Source), AdjustmentType: ptrValue(r.AdjustmentType),
		})
	}
	expiresAt := expiryFor(occurredAt, planTier)
	var requestID any
	if r.RequestID != nil {
		requestID = *r.RequestID
	}
	// Leave room for the pending token, day and two write timestamps.
	document := append(make(bson.D, 0, 31), bson.D{
		{Key: "channelID", Value: r.ChannelID},
		{Key: "customerId", Value: r.CustomerID},
		{Key: "entryId", Value: r.ID},
		{Key: "requestId", Value: requestID},
		{Key: "occurredAt", Value: occurredAt},
		{Key: "entryKind", Value: r.EntryKind},
		{Key: "category", Value: safeCategory(r.Category)},
		{Key: "operation", Value: r.Operation},
		{Key: "source", Value: nullable(r.Source)},
		{Key: "adjustmentType", Value: ptrValue(adjustment)},
		{Key: "provider", Value: r.Provider},
		{Key: "model", Value: ptrValue(r.Model)},
		{Key: "quantity", Value: nullableNumber(r.Quantity)},
		{Key: "unit", Value: ptrValue(r.Unit)},
		{Key: "credits", Value: doc.NumberValue(r.Credits)},
		{Key: "resourceType", Value: ptrValue(r.ResourceType)},
		{Key: "resourceId", Value: ptrValue(r.ResourceID)},
		{Key: "actorId", Value: ptrValue(r.ActorID)},
		{Key: "actorLogin", Value: ptrValue(r.ActorLogin)},
		{Key: "actorName", Value: ptrValue(r.ActorName)},
		{Key: "costUsd", Value: nullableNumber(r.CostUSD)},
		{Key: "voice", Value: ptrValue(r.Voice)},
		{Key: "discount", Value: ptrValue(r.Discount)},
		{Key: "listCredits", Value: nullableNumber(r.ListCredits)},
		{Key: "itemized", Value: r.Itemized},
		{Key: "retentionTier", Value: planTier},
		{Key: "expiresAt", Value: expiresAt},
	}...)
	return document, ptrValue(adjustment), expiresAt, nil
}

func withoutKey(d bson.D, key string) bson.D {
	out := make(bson.D, 0, len(d))
	for _, e := range d {
		if e.Key != key {
			out = append(out, e)
		}
	}
	return out
}

var errInvalidTime = &timeError{}

type timeError struct{}

func (*timeError) Error() string { return "Invalid time value" }

func addDays(t time.Time, days float64) (time.Time, error) {
	v := float64(t.UnixMilli()) + days*float64(dayMS)
	if !doc.IsFinite(v) || math.Abs(v) > maxTimeMS {
		return time.Time{}, errInvalidTime
	}
	return msTime(int64(v)), nil
}
