package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/billing"
)

const acceptPlanCreditsScript = `
local fence = redis.call('GET', KEYS[4])
if fence and fence > ARGV[1] then return 0 end
if ARGV[3] == 'read' then
    if redis.call('GET', KEYS[1]) ~= ARGV[2] then return 0 end
else
    redis.call('SET', KEYS[1], ARGV[2], 'EX', ARGV[5])
end
if ARGV[4] == '1' then
    redis.call('SET', KEYS[2], 'true')
    redis.call('SET', KEYS[3], 'true')
else
    redis.call('DEL', KEYS[2], KEYS[3])
end
return 1
`

const aiCreditsCacheTTLSeconds = 300

func planCacheFenceKey(channelID string) string {
	return "twitch:" + channelID + ":ai:credits:plan-version"
}

func creditsCacheKey(channelID string) string {
	return "twitch:" + channelID + ":ai:credits"
}

func nowISO(now time.Time) string {
	return now.UTC().Format("2006-01-02T15:04:05.000Z")
}

// PlanCacheVersion formats the plan freshness fence version.
func PlanCacheVersion(at time.Time, key string) string {
	if at.IsZero() || key == "" {
		return ""
	}
	return fmt.Sprintf("%013d:%s", at.UnixMilli(), key)
}

func creditLimitForPlan(planTier string) float64 {
	switch planTier {
	case "premium":
		return float64(billing.AICreditsPremiumLimit)
	case "pro":
		return float64(billing.AICreditsProLimit)
	default:
		return float64(billing.AICreditsFreeLimit)
	}
}

func unavailableCredits(now time.Time) AICredits {
	return AICredits{
		Version:   3,
		Used:      0,
		Limit:     float64(billing.AICreditsFreeLimit),
		Balance:   0,
		MeterID:   billing.AICreditsMeterID,
		UpdatedAt: nowISO(now),
		Available: false,
		Status:    "unavailable",
	}
}

func jsToNumber(value any, fallback float64) float64 {
	if value == nil {
		return 0
	}
	switch typed := value.(type) {
	case bool:
		if typed {
			return 1
		}
		return 0
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return fallback
		}
		return typed
	case float32:
		return jsToNumber(float64(typed), fallback)
	case int:
		return float64(typed)
	case int8:
		return float64(typed)
	case int16:
		return float64(typed)
	case int32:
		return float64(typed)
	case int64:
		return float64(typed)
	case uint:
		return float64(typed)
	case uint8:
		return float64(typed)
	case uint16:
		return float64(typed)
	case uint32:
		return float64(typed)
	case uint64:
		return float64(typed)
	case string:
		trimmed := TrimJS(typed)
		if trimmed == "" {
			return 0
		}
		switch trimmed {
		case "Infinity", "+Infinity", "-Infinity", "NaN":
			return fallback
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return fallback
		}
		return parsed
	default:
		return fallback
	}
}

func numberField(values map[string]any, key string, fallback float64) float64 {
	if values == nil {
		return fallback
	}
	value, exists := values[key]
	if !exists {
		return fallback
	}
	return jsToNumber(value, fallback)
}

// BuildAICreditsDataFromMeter mirrors buildAiCreditsDataFromMeter.
func BuildAICreditsDataFromMeter(meter map[string]any, planTier string, updatedAt string) AICredits {
	polarLimit := numberField(meter, "limit", 0)
	creditedUnits := numberField(meter, "credited_units", 0)
	planLimit := creditLimitForPlan(planTier)
	consumedUnits := numberField(meter, "consumed_units", math.NaN())
	balanceValue := numberField(meter, "balance", math.NaN())
	used := 0.0
	if !math.IsNaN(consumedUnits) && consumedUnits > 0 {
		used = consumedUnits
	} else if creditedUnits > 0 && !math.IsNaN(balanceValue) {
		used = math.Max(0, creditedUnits-balanceValue)
	} else if !math.IsNaN(balanceValue) && balanceValue < 0 {
		used = math.Abs(balanceValue)
	} else if !math.IsNaN(consumedUnits) {
		used = math.Max(0, consumedUnits)
	}
	roundedUsed := math.Max(0, jsRound(used))
	remainingFromPolar := 0.0
	if !math.IsNaN(balanceValue) {
		remainingFromPolar = math.Max(0, jsRound(balanceValue))
	}
	includesPlanCredits := false
	if meter != nil {
		if flag, ok := meter["includesPlanCredits"].(bool); ok {
			includesPlanCredits = flag
		}
	}
	freePack := planTier == "free" && !includesPlanCredits && creditedUnits > 0
	limitCandidate := planLimit
	if freePack {
		limitCandidate = planLimit + creditedUnits
	}
	limit := math.Max(limitCandidate, math.Max(polarLimit, math.Max(creditedUnits, remainingFromPolar)))
	limit = math.Max(0, jsRound(limit))
	remaining := limit - roundedUsed
	if balanceValue > 0 {
		remaining = math.Max(remaining, remainingFromPolar)
	}
	packThreshold := 0.0
	if includesPlanCredits {
		packThreshold = planLimit
	}
	hasCreditPack := planTier == "free" && creditedUnits > packThreshold
	status := "available"
	if remaining <= 0 {
		status = "exhausted"
	}
	return AICredits{
		Version:       3,
		Used:          roundedUsed,
		HasCreditPack: hasCreditPack,
		Limit:         limit,
		Balance:       remaining,
		MeterID:       billing.AICreditsMeterID,
		UpdatedAt:     updatedAt,
		Available:     true,
		Status:        status,
	}
}

func includesPlanCreditsValue(value any) bool {
	if value == nil {
		return true
	}
	items := arrayValue(value)
	if items == nil {
		return true
	}
	for _, item := range items {
		object := mapValue(item)
		if object == nil {
			continue
		}
		var product any
		if direct, exists := object["product_id"]; exists && direct != nil {
			product = direct
		} else {
			product = object["productId"]
		}
		id, ok := product.(string)
		if !ok {
			continue
		}
		if id == billing.ProductFreeID || id == billing.ProductPremiumID || id == billing.ProductProID {
			return true
		}
	}
	return false
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	case float32:
		return truthy(float64(typed))
	case int:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return true
	}
}

func encodeCreditsCache(payload AICredits, version string) string {
	record := struct {
		Version       int     `json:"version"`
		Used          float64 `json:"used"`
		Limit         float64 `json:"limit"`
		Balance       float64 `json:"balance"`
		MeterID       string  `json:"meterId"`
		UpdatedAt     string  `json:"updatedAt"`
		Available     bool    `json:"available"`
		Status        string  `json:"status"`
		HasCreditPack bool    `json:"hasCreditPack,omitempty"`
		PlanVersion   string  `json:"__polar_plan_version"`
	}{
		Version:       payload.Version,
		Used:          payload.Used,
		Limit:         payload.Limit,
		Balance:       payload.Balance,
		MeterID:       payload.MeterID,
		UpdatedAt:     payload.UpdatedAt,
		Available:     payload.Available,
		Status:        payload.Status,
		HasCreditPack: payload.HasCreditPack,
		PlanVersion:   version,
	}
	encoded, err := marshalJSONNoEscape(record)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func acceptCredits(ctx context.Context, cache redis.UniversalClient, channelID string, version, raw, mode string, exhausted bool) (bool, error) {
	flag := "0"
	if exhausted {
		flag = "1"
	}
	keys := []string{
		creditsCacheKey(channelID),
		"twitch:" + channelID + ":ai:exhaust",
		channelID + ":ai:exhaust",
		planCacheFenceKey(channelID),
	}
	result, err := cache.Eval(ctx, acceptPlanCreditsScript, keys,
		version, raw, mode, flag, strconv.Itoa(aiCreditsCacheTTLSeconds),
	).Result()
	if err != nil {
		return false, err
	}
	value, ok := redisInt(result)
	return ok && value == 1, nil
}

// IsAICreditsExhausted mirrors isAiCreditsExhausted over incomplete cache state.
func IsAICreditsExhausted(ctx context.Context, cache redis.UniversalClient, channelID string) (bool, error) {
	if channelID == "" {
		return false, nil
	}
	if cache == nil {
		return false, errors.New("moderation: cache client is not configured")
	}
	canonical, err := cache.Exists(ctx, "twitch:"+channelID+":ai:exhaust").Result()
	if err != nil {
		return false, err
	}
	legacy, err := cache.Exists(ctx, channelID+":ai:exhaust").Result()
	if err != nil {
		return false, err
	}
	if canonical == 1 || legacy == 1 {
		if canonical != 1 || legacy != 1 {
			if err := syncExhaustion(ctx, cache, channelID); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	cached, err := cache.Get(ctx, creditsCacheKey(channelID)).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if cached == "" {
		return false, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(cached), &parsed); err != nil {
		return false, nil
	}
	status, _ := parsed["status"].(string)
	exhausted := status == "exhausted"
	if available, ok := parsed["available"].(bool); ok && available {
		if balance, ok := numberValue(parsed["balance"]); ok && balance <= 0 {
			exhausted = true
		}
	}
	if exhausted {
		if err := syncExhaustion(ctx, cache, channelID); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func syncExhaustion(ctx context.Context, cache redis.UniversalClient, channelID string) error {
	if err := cache.Set(ctx, "twitch:"+channelID+":ai:exhaust", "true", 0).Err(); err != nil {
		return err
	}
	return cache.Set(ctx, channelID+":ai:exhaust", "true", 0).Err()
}

// CreditReaderDeps are the bounded dependencies of getAiCredits.
type CreditReaderDeps struct {
	Cache          redis.UniversalClient
	Now            func() time.Time
	GetState       func(ctx context.Context, customerID string) (map[string]any, error)
	GetCurrentPlan func(ctx context.Context, channelID, customerID string) (*PlanRecord, error)
	LogError       func(channelID string, err error)
}

func creditNow(deps CreditReaderDeps) time.Time {
	if deps.Now != nil {
		return deps.Now()
	}
	return time.Now()
}

// GetAICredits implements getAiCredits with plan-fence validation and the
// provider-failure fallback from the channel's plan limit.
func GetAICredits(ctx context.Context, deps CreditReaderDeps, owner PlanRecord, channelID string, requireVerified bool) (AICredits, error) {
	if deps.Cache == nil {
		return AICredits{}, errors.New("moderation: cache client is not configured")
	}
	now := creditNow(deps)
	cacheKey := creditsCacheKey(channelID)
	cached, err := deps.Cache.Get(ctx, cacheKey).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return AICredits{}, err
	}
	if cached != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(cached), &parsed) == nil {
			versionNumber, hasVersion := numberValue(parsed["version"])
			usedNumber, hasUsed := numberValue(parsed["used"])
			limitNumber, hasLimit := numberValue(parsed["limit"])
			if hasVersion && versionNumber == 3 && hasUsed && hasLimit &&
				!math.IsNaN(usedNumber) && !math.IsNaN(limitNumber) &&
				!math.IsInf(usedNumber, 0) && !math.IsInf(limitNumber, 0) {
				used := usedNumber
				limit := limitNumber
				parsedAvailable, _ := parsed["available"].(bool)
				parsedStatus, _ := parsed["status"].(string)
				available := !requireVerified || (parsedAvailable && parsedStatus != "unavailable")
				balanceValue, hasBalance := numberValue(parsed["balance"])
				hasBalance = hasBalance && !math.IsNaN(balanceValue) && !math.IsInf(balanceValue, 0)
				balance := limit - used
				if hasBalance {
					balance = balanceValue
				} else {
					balance = math.Max(0, balance)
				}
				meterID, _ := parsed["meterId"].(string)
				if meterID == "" {
					meterID = billing.AICreditsMeterID
				}
				updatedAt, _ := parsed["updatedAt"].(string)
				if updatedAt == "" {
					updatedAt = nowISO(now)
				}
				status := "available"
				if !available {
					status = "unavailable"
				} else {
					checkBalance := limit - used
					if hasBalance {
						checkBalance = balanceValue
					}
					if parsedStatus == "exhausted" || checkBalance <= 0 {
						status = "exhausted"
					}
				}
				payload := AICredits{
					Version:       3,
					Used:          used,
					HasCreditPack: truthy(parsed["hasCreditPack"]),
					Limit:         limit,
					Balance:       balance,
					MeterID:       meterID,
					UpdatedAt:     updatedAt,
					Available:     available,
					Status:        status,
				}
				rawVersion, _ := parsed["__polar_plan_version"].(string)
				if accepted, acceptErr := acceptCredits(ctx, deps.Cache, channelID, rawVersion, cached, "read", payload.Status == "exhausted"); acceptErr == nil && accepted {
					return payload, nil
				}
			}
		}
	}

	currentUser := owner
	version := ""
	fence := ""
	fenceKnown := false
	resolveUncached := func() (AICredits, bool, error) {
		value, fenceErr := deps.Cache.Get(ctx, planCacheFenceKey(channelID)).Result()
		if fenceErr != nil && !errors.Is(fenceErr, redis.Nil) {
			return AICredits{}, false, fenceErr
		}
		fenceKnown = true
		if fenceErr == nil {
			fence = value
		} else {
			fence = ""
		}
		if fence != "" {
			if deps.GetCurrentPlan == nil {
				return AICredits{}, false, errors.New("moderation: current plan reader is not configured")
			}
			current, planErr := deps.GetCurrentPlan(ctx, channelID, owner.PolarSHCustomerID)
			if planErr != nil {
				return AICredits{}, false, planErr
			}
			if current == nil {
				return unavailableCredits(now), true, nil
			}
			version = PlanCacheVersion(current.PolarPlanEventAt, current.PolarPlanEventKey)
			if version < fence {
				return unavailableCredits(now), true, nil
			}
			currentUser = *current
		}
		if currentUser.PolarSHCustomerID == "" {
			if fence != "" {
				return unavailableCredits(now), true, nil
			}
			limit := creditLimitForPlan(currentUser.PlanTier)
			result := unavailableCredits(now)
			result.Limit = limit
			result.Balance = limit
			return result, true, nil
		}
		if deps.GetState == nil {
			return AICredits{}, false, errors.New("moderation: Polar state reader is not configured")
		}
		state, stateErr := deps.GetState(ctx, currentUser.PolarSHCustomerID)
		if stateErr != nil {
			return AICredits{}, false, stateErr
		}
		if state == nil {
			state = map[string]any{}
		}
		activeMeters := arrayValue(state["active_meters"])
		if activeMeters == nil {
			activeMeters = []any{}
		}
		var aiMeter map[string]any
		for _, rawMeter := range activeMeters {
			meter := mapValue(rawMeter)
			if meter == nil {
				continue
			}
			if id, _ := meter["meter_id"].(string); id == billing.AICreditsMeterID {
				aiMeter = meter
				break
			}
		}
		includesPlan := includesPlanCreditsValue(state["active_subscriptions"])
		var meterCopy map[string]any
		if aiMeter != nil {
			meterCopy = make(map[string]any, len(aiMeter)+1)
			for key, value := range aiMeter {
				meterCopy[key] = value
			}
			meterCopy["includesPlanCredits"] = includesPlan
		}
		payload := BuildAICreditsDataFromMeter(meterCopy, currentUser.PlanTier, nowISO(now))
		if requireVerified && aiMeter == nil {
			payload.Available = false
			payload.Status = "unavailable"
		}
		raw := encodeCreditsCache(payload, version)
		accepted, acceptErr := acceptCredits(ctx, deps.Cache, channelID, version, raw, "write", payload.Status == "exhausted")
		if acceptErr != nil {
			return AICredits{}, false, acceptErr
		}
		if !accepted {
			return unavailableCredits(now), true, nil
		}
		return payload, true, nil
	}
	result, done, resolveErr := resolveUncached()
	if resolveErr == nil && done {
		return result, nil
	}
	if deps.LogError != nil {
		deps.LogError(channelID, resolveErr)
	}
	if fenceKnown && fence != "" {
		return unavailableCredits(now), nil
	}
	value, fenceErr := deps.Cache.Get(ctx, planCacheFenceKey(channelID)).Result()
	if fenceErr != nil && !errors.Is(fenceErr, redis.Nil) {
		return unavailableCredits(now), nil
	}
	if fenceErr == nil && value != "" {
		return unavailableCredits(now), nil
	}
	limit := creditLimitForPlan(currentUser.PlanTier)
	exhausted := false
	canonical, canonicalErr := deps.Cache.Exists(ctx, "twitch:"+channelID+":ai:exhaust").Result()
	legacy, legacyErr := deps.Cache.Exists(ctx, channelID+":ai:exhaust").Result()
	if canonicalErr == nil && legacyErr == nil {
		exhausted = canonical == 1 || legacy == 1
	}
	used := 0.0
	balance := limit
	status := "unavailable"
	if exhausted {
		used = limit
		balance = 0
		status = "exhausted"
	}
	return AICredits{
		Version:   3,
		Used:      used,
		Limit:     limit,
		Balance:   balance,
		MeterID:   billing.AICreditsMeterID,
		UpdatedAt: nowISO(now),
		Available: exhausted,
		Status:    status,
	}, nil
}
