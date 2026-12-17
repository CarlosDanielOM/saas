package usage

import (
	"context"
	"time"
)

// Tier is the AI usage retention plan tier.
type Tier string

const (
	TierFree    Tier = "free"
	TierPremium Tier = "premium"
	TierPro     Tier = "pro"
)

// String returns the tier name.
func (t Tier) String() string { return string(t) }

// NullString helpers keep pointer fields explicit in wire and BSON payloads.
func strPtr(v string) *string     { return &v }
func floatPtr(v float64) *float64 { return &v }

func tierValue(value any) string {
	switch v := value.(type) {
	case Tier:
		return string(v)
	case string:
		return v
	default:
		return ""
	}
}

// ValidTier mirrors validTier: premium/pro else free.
func ValidTier(value any) Tier {
	s := tierValue(value)
	switch s {
	case "premium":
		return TierPremium
	case "pro":
		return TierPro
	default:
		return TierFree
	}
}

// NormalizeTier mirrors normalizeTier in ai_usage_backfill_queue.ts.
func NormalizeTier(value any) Tier {
	s := tierValue(value)
	switch s {
	case "pro":
		return TierPro
	case "premium":
		return TierPremium
	default:
		return TierFree
	}
}

// AiUsageReceiptCategory is a category or uncategorized.
type AiUsageReceiptCategory string

// Receipt categories.
const (
	CategoryTTS                AiUsageReceiptCategory = "tts"
	CategoryAIChat             AiUsageReceiptCategory = "ai_chat"
	CategoryAIAgent            AiUsageReceiptCategory = "ai_agent"
	CategoryMemory             AiUsageReceiptCategory = "memory"
	CategoryClipRecommendation AiUsageReceiptCategory = "clip_recommendation"
	CategoryCreditAdjustment   AiUsageReceiptCategory = "credit_adjustment"
	CategoryOther              AiUsageReceiptCategory = "other"
	CategoryUncategorized      AiUsageReceiptCategory = "uncategorized"
)

// AiUsageWindow mirrors AiUsageWindow.
type AiUsageWindow struct {
	From                  string    `json:"from" bson:"from"`
	To                    string    `json:"to" bson:"to"`
	TimeZone              string    `json:"timeZone" bson:"timeZone"`
	StartTimestamp        time.Time `json:"-" bson:"-"`
	EndTimestampExclusive time.Time `json:"-" bson:"-"`
	Days                  []string  `json:"days" bson:"days"`
}

// AiUsageWindowJSON is the wire shape of a window nested in a dashboard request.
type AiUsageWindowJSON struct {
	From                  string   `json:"from" bson:"from"`
	To                    string   `json:"to" bson:"to"`
	TimeZone              string   `json:"timeZone" bson:"timeZone"`
	StartTimestamp        string   `json:"startTimestamp" bson:"startTimestamp"`
	EndTimestampExclusive string   `json:"endTimestampExclusive" bson:"endTimestampExclusive"`
	Days                  []string `json:"days" bson:"days"`
}

// AiUsagePeriodSource mirrors AiUsagePeriodSource.
type AiUsagePeriodSource string

const (
	PeriodSubscription AiUsagePeriodSource = "subscription"
	PeriodFreeMonthly  AiUsagePeriodSource = "free_monthly"
	PeriodRolling30Day AiUsagePeriodSource = "rolling_30_day"
	PeriodCustom       AiUsagePeriodSource = "custom"
)

// AiUsageBillingPeriod mirrors AiUsageBillingPeriod.
type AiUsageBillingPeriod struct {
	Source          AiUsagePeriodSource `json:"source" bson:"source"`
	StartsAt        string              `json:"startsAt" bson:"startsAt"`
	EndsAt          string              `json:"endsAt" bson:"endsAt"`
	EndExclusive    bool                `json:"endExclusive" bson:"endExclusive"`
	From            string              `json:"from" bson:"from"`
	To              string              `json:"to" bson:"to"`
	TotalDayCount   int                 `json:"totalDayCount" bson:"totalDayCount"`
	ElapsedDayCount int                 `json:"elapsedDayCount" bson:"elapsedDayCount"`
}

// AiUsagePeriodResolution mirrors AiUsagePeriodResolution.
type AiUsagePeriodResolution struct {
	Window        AiUsageWindow        `json:"window" bson:"window"`
	BillingPeriod AiUsageBillingPeriod `json:"billingPeriod" bson:"billingPeriod"`
}

// AiUsagePacing mirrors AiUsagePacing.
type AiUsagePacing struct {
	Status                          string   `json:"status"`
	ForecastBasis                   string   `json:"forecastBasis"`
	ForecastRateBasis               string   `json:"forecastRateBasis"`
	Confidence                      string   `json:"confidence"`
	ConfidenceReasons               []string `json:"confidenceReasons"`
	RecentAverageDailyCredits       *float64 `json:"recentAverageDailyCredits"`
	RecentHistoryDays               float64  `json:"recentHistoryDays"`
	QuotaUsedPercent                float64  `json:"quotaUsedPercent"`
	AverageDailyCredits             float64  `json:"averageDailyCredits"`
	CurrentCycleAverageDailyCredits float64  `json:"currentCycleAverageDailyCredits"`
	HistoricalAverageDailyCredits   *float64 `json:"historicalAverageDailyCredits"`
	ForecastHistoryDays             float64  `json:"forecastHistoryDays"`
	ProjectedPeriodCredits          float64  `json:"projectedPeriodCredits"`
	ProjectedQuotaUsedPercent       float64  `json:"projectedQuotaUsedPercent"`
	ProjectedOverageCredits         float64  `json:"projectedOverageCredits"`
	RemainingPeriodDays             float64  `json:"remainingPeriodDays"`
	DailyCreditsToLastPeriod        float64  `json:"dailyCreditsToLastPeriod"`
	ExpectedToExhaustWithinPeriod   bool     `json:"expectedToExhaustWithinPeriod"`
	EstimatedDaysUntilExhaustion    *float64 `json:"estimatedDaysUntilExhaustion"`
	EstimatedExhaustionAt           *string  `json:"estimatedExhaustionAt"`
}

// AiUsageTransaction mirrors AiUsageTransaction. Optional receipt-only fields
// are omitted on queue entries when unset to match receiptExtras().
type AiUsageTransaction struct {
	ID             string                 `json:"id" bson:"id"`
	RequestID      *string                `json:"requestId" bson:"requestId"`
	OccurredAt     string                 `json:"occurredAt" bson:"occurredAt"`
	EntryKind      string                 `json:"entryKind" bson:"entryKind"`
	Category       AiUsageReceiptCategory `json:"category" bson:"category"`
	Operation      string                 `json:"operation" bson:"operation"`
	Source         *string                `json:"source" bson:"source"`
	AdjustmentType *string                `json:"adjustmentType" bson:"adjustmentType"`
	Provider       string                 `json:"provider" bson:"provider"`
	Model          *string                `json:"model" bson:"model"`
	Quantity       *float64               `json:"quantity" bson:"quantity"`
	Unit           *string                `json:"unit" bson:"unit"`
	Credits        float64                `json:"credits" bson:"credits"`
	ResourceType   *string                `json:"resourceType" bson:"resourceType"`
	ResourceID     *string                `json:"resourceId" bson:"resourceId"`
	Itemized       bool                   `json:"itemized" bson:"itemized"`
	ActorID        *string                `json:"actorId,omitempty" bson:"actorId,omitempty"`
	ActorLogin     *string                `json:"actorLogin,omitempty" bson:"actorLogin,omitempty"`
	ActorName      *string                `json:"actorName,omitempty" bson:"actorName,omitempty"`
	Voice          *string                `json:"voice,omitempty" bson:"voice,omitempty"`
	CostUSD        *float64               `json:"costUsd,omitempty" bson:"costUsd,omitempty"`
}

// AiUsageSummary mirrors AiUsageSummary.
type AiUsageSummary struct {
	SchemaVersion            int               `json:"schemaVersion"`
	ItemizationStartedAt     string            `json:"itemizationStartedAt"`
	Period                   SummaryPeriod     `json:"period"`
	TotalSpentCredits        float64           `json:"totalSpentCredits"`
	AverageDailySpentCredits float64           `json:"averageDailySpentCredits"`
	GrantedCredits           float64           `json:"grantedCredits"`
	NetConsumedCredits       float64           `json:"netConsumedCredits"`
	TransactionCount         float64           `json:"transactionCount"`
	Daily                    []SummaryDaily    `json:"daily"`
	Categories               []SummaryCategory `json:"categories"`
}

// SummaryPeriod mirrors summary.period.
type SummaryPeriod struct {
	From     string `json:"from" bson:"from"`
	To       string `json:"to" bson:"to"`
	TimeZone string `json:"timeZone" bson:"timeZone"`
	DayCount int    `json:"dayCount" bson:"dayCount"`
}

// SummaryDaily is one day row in a summary.
type SummaryDaily struct {
	Date             string  `json:"date" bson:"date"`
	Credits          float64 `json:"credits" bson:"credits"`
	TransactionCount float64 `json:"transactionCount" bson:"transactionCount"`
}

// SummaryCategory is one category row in a summary.
type SummaryCategory struct {
	Category         AiUsageReceiptCategory `json:"category" bson:"category"`
	Credits          float64                `json:"credits" bson:"credits"`
	TransactionCount float64                `json:"transactionCount" bson:"transactionCount"`
	Percentage       float64                `json:"percentage" bson:"percentage"`
}

// AiUsageLedgerStatus mirrors AiUsageLedgerStatus.
type AiUsageLedgerStatus struct {
	Status                 string  `json:"status" bson:"status"`
	CoverageStart          *string `json:"coverageStart" bson:"coverageStart"`
	LastSyncedAt           *string `json:"lastSyncedAt" bson:"lastSyncedAt"`
	RequestedCoverageStart string  `json:"requestedCoverageStart" bson:"requestedCoverageStart"`
}

// AiUsageLedgerRead mirrors AiUsageLedgerRead.
type AiUsageLedgerRead struct {
	Transactions []AiUsageTransaction `json:"transactions"`
	Ledger       AiUsageLedgerStatus  `json:"ledger"`
}

// AiUsagePacingHistory mirrors AiUsagePacingHistory.
type AiUsagePacingHistory struct {
	ActiveDayCount            *float64 `json:"activeDayCount,omitempty" bson:"activeDayCount,omitempty"`
	CoefficientOfVariation    *float64 `json:"coefficientOfVariation,omitempty" bson:"coefficientOfVariation,omitempty"`
	RecentAverageDailyCredits *float64 `json:"recentAverageDailyCredits,omitempty" bson:"recentAverageDailyCredits,omitempty"`
	RecentDayCount            *float64 `json:"recentDayCount,omitempty" bson:"recentDayCount,omitempty"`
	AverageDailyCredits       float64  `json:"averageDailyCredits" bson:"averageDailyCredits"`
	TotalSpentCredits         float64  `json:"totalSpentCredits" bson:"totalSpentCredits"`
	DayCount                  float64  `json:"dayCount" bson:"dayCount"`
	From                      string   `json:"from" bson:"from"`
	To                        string   `json:"to" bson:"to"`
}

// QueuedAiUsageReceipt mirrors QueuedAiUsageReceipt. Fields keep the queue
// wire names; receipt-only extras are omitted when unset, matching
// receiptExtras() in ai_usage_ledger.ts.
type QueuedAiUsageReceipt struct {
	ChannelID      string                 `json:"channelID"`
	CustomerID     string                 `json:"customerId"`
	ID             string                 `json:"id"`
	RequestID      *string                `json:"requestId"`
	OccurredAt     string                 `json:"occurredAt"`
	EntryKind      string                 `json:"entryKind"`
	Category       AiUsageReceiptCategory `json:"category"`
	Operation      string                 `json:"operation"`
	Source         *string                `json:"source"`
	AdjustmentType *string                `json:"adjustmentType"`
	Provider       string                 `json:"provider"`
	Model          *string                `json:"model"`
	Quantity       *float64               `json:"quantity"`
	Unit           *string                `json:"unit"`
	Credits        float64                `json:"credits"`
	ResourceType   *string                `json:"resourceType"`
	ResourceID     *string                `json:"resourceId"`
	Itemized       bool                   `json:"itemized"`
	ActorID        *string                `json:"actorId,omitempty"`
	ActorLogin     *string                `json:"actorLogin,omitempty"`
	ActorName      *string                `json:"actorName,omitempty"`
	Voice          *string                `json:"voice,omitempty"`
	CostUSD        *float64               `json:"costUsd,omitempty"`
	ReceiptSource  *string                `json:"receiptSource,omitempty"`
	EnqueuedAt     *string                `json:"enqueuedAt,omitempty"`
}

// AsTransaction converts a queued receipt to its transaction view.
func (q QueuedAiUsageReceipt) AsTransaction() AiUsageTransaction {
	return AiUsageTransaction{
		ID: q.ID, RequestID: q.RequestID, OccurredAt: q.OccurredAt, EntryKind: q.EntryKind,
		Category: q.Category, Operation: q.Operation, Source: q.Source,
		AdjustmentType: q.AdjustmentType, Provider: q.Provider, Model: q.Model,
		Quantity: q.Quantity, Unit: q.Unit, Credits: q.Credits,
		ResourceType: q.ResourceType, ResourceID: q.ResourceID, Itemized: q.Itemized,
		ActorID: q.ActorID, ActorLogin: q.ActorLogin, ActorName: q.ActorName,
		Voice: q.Voice, CostUSD: q.CostUSD,
	}
}

// ReceiptKey identifies one receipt document.
type ReceiptKey struct {
	ChannelID  string `bson:"channelID"`
	CustomerID string `bson:"customerId"`
	EntryID    string `bson:"entryId"`
}

// ReceiptDocument mirrors receiptDocument() written to ai_usage_receipts.
type ReceiptDocument struct {
	ChannelID      string                 `bson:"channelID"`
	CustomerID     string                 `bson:"customerId"`
	EntryID        string                 `bson:"entryId"`
	RequestID      *string                `bson:"requestId"`
	OccurredAt     time.Time              `bson:"occurredAt"`
	EntryKind      string                 `bson:"entryKind"`
	Category       AiUsageReceiptCategory `bson:"category"`
	Operation      string                 `bson:"operation"`
	Source         *string                `bson:"source"`
	AdjustmentType *string                `bson:"adjustmentType"`
	Provider       string                 `bson:"provider"`
	Model          *string                `bson:"model"`
	Quantity       *float64               `bson:"quantity"`
	Unit           *string                `bson:"unit"`
	Credits        float64                `bson:"credits"`
	ResourceType   *string                `bson:"resourceType"`
	ResourceID     *string                `bson:"resourceId"`
	ActorID        *string                `bson:"actorId"`
	ActorLogin     *string                `bson:"actorLogin"`
	ActorName      *string                `bson:"actorName"`
	CostUSD        *float64               `bson:"costUsd"`
	Voice          *string                `bson:"voice"`
	Itemized       bool                   `bson:"itemized"`
	RetentionTier  Tier                   `bson:"retentionTier"`
	ExpiresAt      time.Time              `bson:"expiresAt"`
	CreatedAt      time.Time              `bson:"created_at,omitempty"`
	UpdatedAt      time.Time              `bson:"updated_at,omitempty"`
}

// ReceiptSourceOf returns the authoritative receipt source when set.
func (r QueuedAiUsageReceipt) ReceiptSourceOf() *string {
	if r.ReceiptSource != nil && *r.ReceiptSource != "" {
		return r.ReceiptSource
	}
	return nil
}

// LedgerState is ai_usage_ledger_states.
type LedgerState struct {
	ChannelID     string    `bson:"channelID"`
	CustomerID    string    `bson:"customerId"`
	CoverageStart time.Time `bson:"coverageStart"`
	BackfilledAt  time.Time `bson:"backfilledAt"`
	ReportVersion int       `bson:"reportVersion"`
}

// DailyCategory is one category aggregate on ai_usage_dailies.
type DailyCategory struct {
	Credits          float64 `bson:"credits" json:"credits"`
	TransactionCount float64 `bson:"transactionCount" json:"transactionCount"`
}

// DailyRow mirrors one ai_usage_dailies document.
type DailyRow struct {
	ChannelID          string                   `bson:"channelID"`
	CustomerID         string                   `bson:"customerId"`
	Date               string                   `bson:"date"`
	DayStart           time.Time                `bson:"dayStart"`
	SpentCredits       float64                  `bson:"spentCredits"`
	GrantedCredits     float64                  `bson:"grantedCredits"`
	NetConsumedCredits float64                  `bson:"netConsumedCredits"`
	TransactionCount   float64                  `bson:"transactionCount"`
	Categories         map[string]DailyCategory `bson:"categories"`
	RetentionTier      Tier                     `bson:"retentionTier"`
	ExpiresAt          time.Time                `bson:"expiresAt"`
	CreatedAt          time.Time                `bson:"created_at,omitempty"`
	UpdatedAt          time.Time                `bson:"updated_at,omitempty"`
}

// DailyAggregateRow is one row from the receipts aggregate used by
// rebuildUtcDailyAggregates and computeDashboard.
type DailyAggregateRow struct {
	Date           string    `bson:"date" json:"date"`
	Category       string    `bson:"category" json:"category"`
	EntryKind      string    `bson:"kind" json:"kind"`
	AdjustmentType string    `bson:"adjustmentType" json:"adjustmentType"`
	Spent          float64   `bson:"spent" json:"spent"`
	Granted        float64   `bson:"granted" json:"granted"`
	Debited        float64   `bson:"debited" json:"debited"`
	Count          float64   `bson:"count" json:"count"`
	Adjustments    float64   `bson:"adjustments" json:"adjustments"`
	ExpiresAt      time.Time `bson:"expiresAt" json:"expiresAt"`
}

// ReceiptQuery is the filter for loadAiUsageLedgerTransactions.
type ReceiptQuery struct {
	ChannelID             string
	CustomerID            string
	StartTimestamp        time.Time
	EndTimestampExclusive time.Time
	Now                   time.Time
	IncludeCostUSD        bool
}

// BackfillWrite describes one receipt batch upsert for backfillAiUsageLedger.
type BackfillWrite struct {
	ChannelID      string
	CustomerID     string
	Key            ReceiptKey
	Document       ReceiptDocument
	Source         *string
	AdjustmentType *string
}

// DashboardRequest mirrors DashboardRequest in ai_usage_dashboard.ts.
type DashboardRequest struct {
	ChannelID        string            `json:"channelID" bson:"channelID"`
	CustomerID       string            `json:"customerId" bson:"customerId"`
	PlanTier         string            `json:"planTier" bson:"planTier"`
	AccountCreatedAt string            `json:"accountCreatedAt" bson:"accountCreatedAt"`
	Window           AiUsageWindowJSON `json:"window" bson:"window"`
}

// DashboardDocument is an ai_usage_dashboards document.
type DashboardDocument struct {
	ID          any              `bson:"_id,omitempty"`
	Key         string           `bson:"key"`
	ChannelID   string           `bson:"channelID"`
	CustomerID  string           `bson:"customerId"`
	PlanTier    string           `bson:"planTier"`
	Request     DashboardRequest `bson:"request"`
	Data        DashboardData    `bson:"data"`
	Dirty       bool             `bson:"dirty"`
	RefreshedAt time.Time        `bson:"refreshedAt"`
	ExpiresAt   time.Time        `bson:"expiresAt"`
	CreatedAt   time.Time        `bson:"created_at,omitempty"`
	UpdatedAt   time.Time        `bson:"updated_at,omitempty"`
}

// DashboardData is the computed dashboard payload.
type DashboardData struct {
	Summary *DashboardSummary     `json:"summary" bson:"summary"`
	History *AiUsagePacingHistory `json:"history" bson:"history"`
}

// DashboardSummary mirrors the summary object computed in ai_usage_dashboard.ts.
type DashboardSummary struct {
	SchemaVersion            int                   `json:"schemaVersion" bson:"schemaVersion"`
	ItemizationStartedAt     string                `json:"itemizationStartedAt" bson:"itemizationStartedAt"`
	Period                   SummaryPeriod         `json:"period" bson:"period"`
	TotalSpentCredits        float64               `json:"totalSpentCredits" bson:"totalSpentCredits"`
	AverageDailySpentCredits float64               `json:"averageDailySpentCredits" bson:"averageDailySpentCredits"`
	GrantedCredits           float64               `json:"grantedCredits" bson:"grantedCredits"`
	AdjustmentDebitedCredits float64               `json:"adjustmentDebitedCredits" bson:"adjustmentDebitedCredits"`
	NetConsumedCredits       float64               `json:"netConsumedCredits" bson:"netConsumedCredits"`
	TransactionCount         float64               `json:"transactionCount" bson:"transactionCount"`
	Daily                    []SummaryDaily        `json:"daily" bson:"daily"`
	Categories               []DashboardCategory   `json:"categories" bson:"categories"`
	Adjustments              []DashboardAdjustment `json:"adjustments" bson:"adjustments"`
}

// DashboardCategory is one category row in a dashboard summary.
type DashboardCategory struct {
	Category         string  `json:"category" bson:"category"`
	Credits          float64 `json:"credits" bson:"credits"`
	TransactionCount float64 `json:"transactionCount" bson:"transactionCount"`
	Percentage       float64 `json:"percentage" bson:"percentage"`
}

// DashboardAdjustment is one adjustment row in a dashboard summary.
type DashboardAdjustment struct {
	Type             string  `json:"type" bson:"type"`
	GrantedCredits   float64 `json:"grantedCredits" bson:"grantedCredits"`
	DebitedCredits   float64 `json:"debitedCredits" bson:"debitedCredits"`
	TransactionCount float64 `json:"transactionCount" bson:"transactionCount"`
}

// DashboardResult is the getAiUsageDashboard return shape.
type DashboardResult struct {
	Summary     *DashboardSummary     `json:"summary"`
	History     *AiUsagePacingHistory `json:"history"`
	RefreshedAt string                `json:"refreshedAt"`
	Cached      bool                  `json:"cached"`
}

// DashboardAggregateFilter filters the receipts aggregate for dashboards.
type DashboardAggregateFilter struct {
	ChannelID  string
	CustomerID string
	Start      time.Time
	End        time.Time
	TimeZone   string
	Now        time.Time
}

// UsageQueue mirrors one USAGE_QUEUES entry.
type UsageQueue struct {
	Name       string
	Queue      string
	Processing string
	Dead       string
}

// UsageQueues is the exact USAGE_QUEUES array order.
var UsageQueues = []UsageQueue{
	{Name: "receipts", Queue: "cron:ai-usage-receipts:queue", Processing: "cron:ai-usage-receipts:processing", Dead: "cron:ai-usage-receipts:queue:dead"},
	{Name: "backfills", Queue: "cron:ai-usage-backfills:queue", Processing: "cron:ai-usage-backfills:processing", Dead: "cron:ai-usage-backfills:dead"},
}

// QueueStatus mirrors monitorAiUsageQueues status objects.
type QueueStatus struct {
	Queue                string   `json:"queue"`
	Pending              int64    `json:"pending"`
	Processing           int64    `json:"processing"`
	Dead                 int64    `json:"dead"`
	OldestAgeSeconds     float64  `json:"oldestAgeSeconds"`
	ProcessingAgeSeconds float64  `json:"processingAgeSeconds"`
	Failures             float64  `json:"failures"`
	Reasons              []string `json:"reasons"`
	CheckedAt            string   `json:"checkedAt"`
}

// Fields returns the status as log fields, matching `{...status}` spread.
func (s QueueStatus) Fields() map[string]any {
	reasons := make([]any, len(s.Reasons))
	for i, reason := range s.Reasons {
		reasons[i] = reason
	}
	return map[string]any{
		"queue": s.Queue, "pending": s.Pending, "processing": s.Processing, "dead": s.Dead,
		"oldestAgeSeconds": s.OldestAgeSeconds, "processingAgeSeconds": s.ProcessingAgeSeconds,
		"failures": s.Failures, "reasons": reasons, "checkedAt": s.CheckedAt,
	}
}

// AiUsageBackfillJob mirrors AiUsageBackfillJob.
type AiUsageBackfillJob struct {
	ID            string `json:"id"`
	ChannelID     string `json:"channelID"`
	CustomerID    string `json:"customerId"`
	PlanTier      Tier   `json:"planTier"`
	CoverageStart string `json:"coverageStart"`
	RequestedAt   string `json:"requestedAt"`
	Reason        string `json:"reason"`
	Attempts      int    `json:"attempts"`
	DedupeKey     string `json:"dedupeKey"`
}

// AiUsageBackfillResult mirrors AiUsageBackfillResult.
type AiUsageBackfillResult struct {
	Status           string  `json:"status"`
	ChannelID        string  `json:"channelID"`
	CoverageStart    string  `json:"coverageStart"`
	FetchedFrom      *string `json:"fetchedFrom"`
	TransactionCount int     `json:"transactionCount"`
}

// BackfillSyncOptions carries the module-level env values read by
// ai_usage_backfill.ts. Zero values use the TS defaults/clamps.
type BackfillSyncOptions struct {
	OverlapDays int
	FreshnessMS int64
}

// BackfillEnqueueInput mirrors enqueueAiUsageBackfill input.
type BackfillEnqueueInput struct {
	ChannelID     string
	CustomerID    string
	PlanTier      any
	CoverageStart *time.Time
	Reason        string
	Now           *time.Time
	DedupeSeconds int
}

// BackfillEnqueueResult mirrors enqueueAiUsageBackfill result.
type BackfillEnqueueResult struct {
	Enqueued bool
	Job      AiUsageBackfillJob
}

// AiUsageEvent is one Polar event object as decoded JSON.
type AiUsageEvent map[string]any

// PolarEventsPage mirrors PolarEventsPageLike.
type PolarEventsPage struct {
	Items      []AiUsageEvent  `json:"items"`
	Pagination PolarPagination `json:"pagination"`
}

// PolarPagination mirrors pagination in Polar event pages.
type PolarPagination struct {
	MaxPage     *float64 `json:"maxPage"`
	HasNextPage *bool    `json:"hasNextPage"`
	TotalCount  *float64 `json:"total_count"`
}

// PolarEventsListRequest mirrors the request object passed to listEvents.
type PolarEventsListRequest struct {
	CustomerID     string    `json:"customerId"`
	Name           string    `json:"name"`
	Source         string    `json:"source"`
	StartTimestamp time.Time `json:"startTimestamp"`
	EndTimestamp   time.Time `json:"endTimestamp"`
	Page           int       `json:"page"`
	Limit          int       `json:"limit"`
	Sorting        []string  `json:"sorting"`
}

// PolarUsageEventsList is the listEvents dependency.
type PolarUsageEventsList func(ctx context.Context, request PolarEventsListRequest) (PolarEventsPage, error)

// PolarSubscriptionPeriod mirrors PolarSubscriptionPeriodLike.
type PolarSubscriptionPeriod struct {
	Status             *string
	CurrentPeriodStart any
	CurrentPeriodEnd   any
}

// PolarCustomerState mirrors PolarCustomerStateLike.
type PolarCustomerState struct {
	ActiveSubscriptions []PolarSubscriptionPeriod
}

// PolarCustomerStateGetter is the getCustomerState dependency.
type PolarCustomerStateGetter func(ctx context.Context, customerID string) (PolarCustomerState, error)
