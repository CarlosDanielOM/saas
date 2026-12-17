package polarevents

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/gifts"
	"dimacron/internal/wire"
)

const (
	legacyUsageMeterID        = "01d90c16-87d0-4e31-880a-4045a8da90cd"
	aiCreditsCacheTTLSeconds  = 300
	creditSnapshotMissingText = "Polar owner credit snapshot could not be persisted"
)

// Exact SYNC_CREDITS_SCRIPT from polar_billing_events.ts. The plan-version
// fence is checked before writing the polar version marker or x-raying
// computed credits, so an old credits projection cannot refill a downgraded
// plan or clear newer exhaustion state.
const syncCreditsScript = `
local currentPlanVersion = redis.call('GET', KEYS[5])
if currentPlanVersion and currentPlanVersion > ARGV[5] then return 0 end
local previous = redis.call('GET', KEYS[4])
if previous and previous > ARGV[1] then return 0 end
redis.call('SET', KEYS[4], ARGV[1])
if ARGV[2] ~= '' then redis.call('SET', KEYS[1], ARGV[2], 'EX', ARGV[4]) end
if ARGV[3] == '1' then
    redis.call('SET', KEYS[2], 'true')
    redis.call('SET', KEYS[3], 'true')
elseif ARGV[3] == '0' then
    redis.call('DEL', KEYS[2], KEYS[3])
end
return 1
`

type creditsWire struct {
	Version       int     `json:"version"`
	Used          float64 `json:"used"`
	HasCreditPack bool    `json:"hasCreditPack,omitempty"`
	Limit         float64 `json:"limit"`
	Balance       float64 `json:"balance"`
	MeterID       string  `json:"meterId"`
	UpdatedAt     string  `json:"updatedAt"`
	Available     bool    `json:"available"`
	Status        string  `json:"status"`
	PlanVersion   string  `json:"__polar_plan_version,omitempty"`
}

func looseGreaterThanZero(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		trimmed := wire.TrimSpace(typed)
		if trimmed == "" {
			return false
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return false
		}
		return !math.IsNaN(parsed) && parsed > 0
	default:
		number, ok := numericAny(typed)
		return ok && number > 0
	}
}

func polarPadStartMillis(value time.Time) string {
	text := strconv.FormatInt(value.UnixMilli(), 10)
	if len(text) < 13 {
		text = strings.Repeat("0", 13-len(text)) + text
	}
	return text
}

func findCreditMeter(meters []any, meterID string) map[string]any {
	for _, item := range meters {
		record := doc.Map(item)
		if record == nil {
			continue
		}
		if id, ok := record["meter_id"].(string); ok && id == meterID {
			return record
		}
	}
	return nil
}

// ApplyPolarCreditsProjection ports the polar-credits-v1 effect path: persist
// the guarded meter snapshot, preserve the legacy/manual free-tier evidence
// rule, then write per-Twitch credits, exhaustion flags, version marker and
// plan fence through the exact Lua script.
func (c *Client) ApplyPolarCreditsProjection(ctx context.Context, input domain.PolarCreditsProjectionInput) error {
	if ctx == nil {
		ctx = context.Background()
	}
	metersValue, exists := lookupPresent(input.Payload, "meters")
	if !exists || metersValue == nil {
		return errors.New("Polar credit snapshot is missing meters")
	}
	rawMeters := doc.Array(input.Payload, "meters")
	if rawMeters == nil {
		return errors.New("Polar credit snapshot is missing meters")
	}
	activeSubscriptions := doc.Array(input.Payload, "activeSubscriptions")
	includesPlanCredits := billing.IncludesPolarPlanCredits(activeSubscriptions)
	mappedMeters := make(bson.A, len(rawMeters))
	for index, raw := range rawMeters {
		record := doc.Map(raw)
		if record != nil {
			if id, ok := record["meter_id"].(string); ok && id == billing.AICreditsMeterID {
				creditedValue, creditedExists := lookupPresent(record, "credited_units")
				if creditedExists && creditedValue != nil && looseGreaterThanZero(creditedValue) {
					copied := make(bson.M, len(record)+1)
					for key, value := range record {
						copied[key] = value
					}
					copied["includesPlanCredits"] = includesPlanCredits
					mappedMeters[index] = copied
					continue
				}
			}
		}
		mappedMeters[index] = raw
	}
	updated, found, err := c.plans().SaveCreditSnapshot(ctx, input.Owner.ID, input.OccurredAt, input.EventKey, mappedMeters)
	if err != nil {
		return err
	}
	if !found || updated == nil {
		return &domain.PrerequisiteMissingError{Prerequisite: "owner:" + creditSnapshotMissingText}
	}
	snapshot := updated.CreditSnapshot
	if snapshot == nil {
		return errors.New(creditSnapshotMissingText)
	}
	if snapshot.OccurredAt.IsZero() {
		return errors.New("Polar credit snapshot is missing occurredAt")
	}
	creditsMeter := findCreditMeter(snapshot.Meters, billing.AICreditsMeterID)
	legacyMeter := findCreditMeter(snapshot.Meters, legacyUsageMeterID)
	// A stale delivery can encounter a pre-upgrade snapshot with no plan
	// evidence. Leave the live read intact instead of reintroducing a
	// shortfall.
	if updated.PlanTier == "free" && creditsMeter != nil {
		creditedValue, creditedExists := lookupPresent(creditsMeter, "credited_units")
		if creditedExists && creditedValue != nil && looseGreaterThanZero(creditedValue) {
			if _, includesExists := lookupPresent(creditsMeter, "includesPlanCredits"); !includesExists {
				return nil
			}
		}
	}
	var credits *gifts.AiCreditsData
	if creditsMeter != nil {
		includesPlan := false
		if value, exists := lookupPresent(creditsMeter, "includesPlanCredits"); exists {
			includesPlan = jsTruthy(value)
		}
		data := gifts.BuildAiCreditsDataFromMeter(
			creditsMeter,
			updated.PlanTier,
			includesPlan,
			domain.PolarFormatISODate(snapshot.OccurredAt),
		)
		credits = &data
	}
	exhaustion := ""
	if credits != nil {
		if credits.Balance <= 0 {
			exhaustion = "1"
		} else {
			exhaustion = "0"
		}
	} else if legacyMeter != nil {
		if balance, exists := lookupPresent(legacyMeter, "balance"); exists {
			if looseLessOrEqualZero(balance) {
				exhaustion = "1"
			} else {
				exhaustion = "0"
			}
		}
	}
	planVersion := domain.PolarPlanCacheVersion(updated.PlanEventAt, updated.PlanEventKey)
	twitchAccountIDs := make([]string, 0, len(updated.Accounts))
	for _, account := range updated.Accounts {
		if account.Type == "twitch" {
			twitchAccountIDs = append(twitchAccountIDs, account.ID)
		}
	}
	if len(twitchAccountIDs) == 0 {
		return nil
	}
	if c == nil || c.env == nil || c.env.Cache == nil {
		return errors.New("Polar cache client is not configured")
	}
	cache, err := c.env.Cache.Client(ctx, creditsProjectionCaller)
	if err != nil {
		return err
	}
	if cache == nil {
		return errors.New("Polar cache client is not configured")
	}
	version := polarPadStartMillis(snapshot.OccurredAt) + ":" + snapshot.EventKey
	creditsJSON := ""
	if credits != nil {
		wire := creditsWire{
			Version:       credits.Version,
			Used:          credits.Used,
			HasCreditPack: credits.HasCreditPack,
			Limit:         credits.Limit,
			Balance:       credits.Balance,
			MeterID:       credits.MeterID,
			UpdatedAt:     credits.UpdatedAt,
			Available:     credits.Available,
			Status:        credits.Status,
			PlanVersion:   planVersion,
		}
		encoded, marshalErr := marshalJSONNoEscape(wire)
		if marshalErr != nil {
			return marshalErr
		}
		creditsJSON = string(encoded)
	}
	ttl := strconv.Itoa(aiCreditsCacheTTLSeconds)
	for _, accountID := range twitchAccountIDs {
		keys := []string{
			"twitch:" + accountID + ":ai:credits",
			"twitch:" + accountID + ":ai:exhaust",
			accountID + ":ai:exhaust",
			"twitch:" + accountID + ":ai:credits:polar-version",
			"twitch:" + accountID + ":ai:credits:plan-version",
		}
		if evalErr := cache.Eval(ctx, syncCreditsScript, keys,
			version, creditsJSON, exhaustion, ttl, planVersion).Err(); evalErr != nil {
			return evalErr
		}
	}
	return nil
}
