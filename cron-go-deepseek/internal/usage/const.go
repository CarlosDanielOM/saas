package usage

import "dimacron/internal/giftproducts"

// Shared constants ported from ai_usage_ledger.ts, ai_usage_receipts.ts,
// ai_usage_queue_health.ts, ai_usage_backfill_queue.ts, ai_usage_event.ts,
// ai_usage_classification.ts, billing.ts, credit_packs.ts and
// credit_gift_provider.ts. Keys, collection names and wire values are exact.

const (
	AIUsageReceiptSchemaVersion = 1
	AIUsageItemizationStartedAt = "2026-09-18T19:30:00.000Z"
	AIUsageMaxRangeDays         = 90
	aiUsageDefaultRangeDays     = 30
	aiUsageDefaultMaxRangeDays  = 31
	aiUsageMaxSubscriptionDates = 32
	AIUsagePageSize             = 100
	AIUsageMaxPolarPages        = 100
	AIUsageCacheTTLSeconds      = 120
	millisecondsPerDay          = 86_400_000
	MillisecondsPerDay          = millisecondsPerDay
	minimumPacingHistoryDays    = 7

	AIUsageSchemaVersion  = 1
	AIUsagePricingVersion = "legacy-polar-math-v1"

	AIUsageReceiptQueueKey      = "cron:ai-usage-receipts:queue"
	AIUsageReceiptProcessingKey = "cron:ai-usage-receipts:processing"
	AIUsageReceiptDeadKey       = "cron:ai-usage-receipts:queue:dead"
	AIUsageReportVersion        = 3

	AIUsageBackfillQueueKey      = "cron:ai-usage-backfills:queue"
	AIUsageBackfillProcessingKey = "cron:ai-usage-backfills:processing"
	AIUsageBackfillDeadKey       = "cron:ai-usage-backfills:dead"
	AIUsageBackfillDedupePrefix  = "cron:ai-usage-backfills:dedupe"
	AIUsageBackfillDedupeSeconds = 172_800

	AICreditsMeterID        = "5103e79b-fd74-4ba8-a287-f95574f9addf"
	AICreditsFreeLimit      = 25_000
	AICreditsPremiumLimit   = 200_000
	AICreditsProLimit       = 800_000
	CreditSourceMatchMillis = 5_000

	// Collection names follow Mongoose's pluralization exactly.
	ReceiptCollectionName       = "ai_usage_receipts"
	DailyCollectionName         = "ai_usage_dailies"
	LedgerStateCollectionName   = "ai_usage_ledger_states"
	DashboardCollectionName     = "ai_usage_dashboards"
	UsersCollectionName         = "users"
	QueueHealthHashPrefix       = "ai-usage:queue-health:"
	QueueHealthSnapshotSuffix   = ":snapshot"
	QueueHealthAlertSuffix      = ":alert"
	QueueHealthSnapshotTTL      = 300
	QueueFailureAttemptsTTL     = 604_800
	DefaultQueueMaxAgeSeconds   = 900
	DefaultProcessingMaxAgeSecs = 900
	DefaultFailureThreshold     = 3
)

// AdjustmentTypes are the valid adjustment classifications.
var AdjustmentTypes = []string{
	"manual_grant", "monthly_reset", "subscription_credits", "purchased_pack",
	"gifted_credits", "native_grant", "refund", "correction", "activation", "other",
}

var receiptCategories = map[string]bool{
	"tts": true, "ai_chat": true, "ai_agent": true, "memory": true,
	"clip_recommendation": true, "credit_adjustment": true, "other": true,
}

var validLedgerCategories = map[string]bool{
	"tts": true, "ai_chat": true, "ai_agent": true, "memory": true,
	"clip_recommendation": true, "credit_adjustment": true, "other": true,
	"uncategorized": true,
}

// RetentionDays maps a retention tier to the number of days a receipt lives.
var RetentionDays = map[Tier]int{
	TierFree:    30,
	TierPremium: 60,
	TierPro:     90,
}

// CreditPackDefinition mirrors CREDIT_PACK_DEFINITIONS.
type CreditPackDefinition struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Size  string `json:"size"`
	Order int    `json:"order"`
}

// CreditPackDefinitions are the stable Polar product IDs.
var CreditPackDefinitions = []CreditPackDefinition{
	{ID: "45c32959-3fa2-41a6-855c-bbeafcf9ce3c", Kind: "credits", Size: "sample", Order: 0},
	{ID: "2f446a84-69a9-42f6-96ed-6be2b31fdf0c", Kind: "credits", Size: "starter", Order: 1},
	{ID: "4315e89b-bf47-4ddd-a889-e6be6056853d", Kind: "credits", Size: "medium", Order: 2},
	{ID: "44d391d1-8952-408d-ad51-06200404d3ad", Kind: "recharge", Size: "small", Order: 0},
	{ID: "44a6baba-e057-4af7-82c4-ec8ddd528913", Kind: "recharge", Size: "starter", Order: 1},
	{ID: "ac85860a-dee1-4399-9c32-932229d112c1", Kind: "recharge", Size: "medium", Order: 2},
}

// GiftPackPair mirrors GIFT_PACK_PAIRS.
type GiftPackPair struct {
	ProductID            string
	FulfillmentProductID string
	Credits              int64
}

// GiftPackPairs are the stable Polar gift product pairs from the shared
// giftproducts catalog.
var GiftPackPairs = func() []GiftPackPair {
	pairs := make([]GiftPackPair, 0, len(giftproducts.Pairs))
	for _, pair := range giftproducts.Pairs {
		pairs = append(pairs, GiftPackPair{
			ProductID:            pair.ProductID,
			FulfillmentProductID: pair.FulfillmentProductID,
			Credits:              pair.Credits,
		})
	}
	return pairs
}()

// GetCreditPackDefinition mirrors getCreditPackDefinition.
func GetCreditPackDefinition(productID string) *CreditPackDefinition {
	for i := range CreditPackDefinitions {
		if CreditPackDefinitions[i].ID == productID {
			definition := CreditPackDefinitions[i]
			return &definition
		}
	}
	return nil
}

// AICreditLimitForTier mirrors AI_CREDIT_LIMITS / getAiCreditLimitForPlan.
func AICreditLimitForTier(tier Tier) int64 {
	switch tier {
	case TierPremium:
		return AICreditsPremiumLimit
	case TierPro:
		return AICreditsProLimit
	default:
		return AICreditsFreeLimit
	}
}
