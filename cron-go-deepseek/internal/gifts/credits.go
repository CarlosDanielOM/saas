package gifts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/doc"
)

const (
	aiCreditsCacheSchemaVersion  = 3
	aiCreditsCacheTTLSeconds     = 5 * 60
	planCacheVersionField        = "__polar_plan_version"
	planCacheFenceKeyFormat      = "twitch:%s:ai:credits:plan-version"
	aiCreditsCacheKeyFormat      = "twitch:%s:ai:credits"
	aiCreditsExhaustKeyFormat    = "twitch:%s:ai:exhaust"
	legacyAiCreditsExhaustFormat = "%s:ai:exhaust"
	aiCreditsFreeLimit           = 25000
	aiCreditsPremiumLimit        = 200000
	aiCreditsProLimit            = 800000
	productFreeID                = "fccf0669-adab-447d-89c8-d77d8b83bea5"
	productPremiumID             = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	productProID                 = "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"
)

// Exact ACCEPT_PLAN_CREDITS_SCRIPT from plan_cache_fence.ts.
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

// AiCreditsData mirrors AiCreditsData from billing.ts. HasCreditPack is only
// present when true.
type AiCreditsData struct {
	Version       int     `json:"version"`
	Used          float64 `json:"used"`
	HasCreditPack bool    `json:"hasCreditPack,omitempty"`
	Limit         float64 `json:"limit"`
	Balance       float64 `json:"balance"`
	MeterID       string  `json:"meterId"`
	UpdatedAt     string  `json:"updatedAt"`
	Available     bool    `json:"available"`
	Status        string  `json:"status"`
}

type wireAiCreditsData struct {
	Version       int     `json:"version"`
	Used          float64 `json:"used"`
	HasCreditPack bool    `json:"hasCreditPack,omitempty"`
	Limit         float64 `json:"limit"`
	Balance       float64 `json:"balance"`
	MeterID       string  `json:"meterId"`
	UpdatedAt     string  `json:"updatedAt"`
	Available     bool    `json:"available"`
	Status        string  `json:"status"`
	PlanVersion   string  `json:"__polar_plan_version"`
}

func includesPolarPlanCredits(subscriptions []any) bool {
	if subscriptions == nil {
		return true
	}
	for _, subscription := range subscriptions {
		product := doc.Get(subscription, "product_id")
		if product == nil {
			product = doc.Get(subscription, "productId")
		}
		id, ok := product.(string)
		if !ok {
			continue
		}
		switch id {
		case productFreeID, productPremiumID, productProID:
			return true
		}
	}
	return false
}

func aiCreditLimitForPlan(planTier string) float64 {
	switch planTier {
	case "premium":
		return aiCreditsPremiumLimit
	case "pro":
		return aiCreditsProLimit
	default:
		return aiCreditsFreeLimit
	}
}

func numberFromAny(value any) (float64, bool) {
	switch v := value.(type) {
	case nil:
		return 0, true // JS Number(null) === 0
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0, true
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.NaN(), true
		}
		return parsed, true
	default:
		return math.NaN(), true
	}
}

func finiteNumberOr(value any, fallback float64) float64 {
	number, _ := numberFromAny(value)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return fallback
	}
	return number
}

func jsRound(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value + 0.5)
}

// BuildAiCreditsDataFromMeter mirrors buildAiCreditsDataFromMeter in
// billing.ts. The meter includesPlanCredits flag distinguishes plan allowance
// from purchased/gifted packs on Free accounts.
func BuildAiCreditsDataFromMeter(meter map[string]any, planTier string, includesPlanCredits bool, updatedAt string) AiCreditsData {
	if updatedAt == "" {
		updatedAt = defaultISO(time.Now())
	}
	polarLimit := 0.0
	creditedUnits := 0.0
	balanceValue := math.NaN()
	consumedUnits := math.NaN()
	if meter != nil {
		polarLimit = finiteNumberOr(meter["limit"], 0)
		creditedUnits = finiteNumberOr(meter["credited_units"], 0)
		if value, ok := meter["balance"]; ok {
			balanceValue = finiteNumberOr(value, math.NaN())
		}
		if value, ok := meter["consumed_units"]; ok {
			consumedUnits = finiteNumberOr(value, math.NaN())
		}
	}
	planLimit := aiCreditLimitForPlan(planTier)
	used := 0.0
	balanceFinite := !math.IsNaN(balanceValue) && !math.IsInf(balanceValue, 0)
	consumedFinite := !math.IsNaN(consumedUnits) && !math.IsInf(consumedUnits, 0)
	if consumedFinite && consumedUnits > 0 {
		used = consumedUnits
	} else if creditedUnits > 0 && balanceFinite {
		used = math.Max(0, creditedUnits-balanceValue)
	} else if balanceFinite && balanceValue < 0 {
		used = math.Abs(balanceValue)
	} else if consumedFinite {
		used = math.Max(0, consumedUnits)
	}
	roundedUsed := math.Max(0, jsRound(used))
	remainingFromPolar := 0.0
	if balanceFinite {
		remainingFromPolar = math.Max(0, jsRound(balanceValue))
	}
	freePack := planTier == "free" && !includesPlanCredits && creditedUnits > 0
	limitBase := planLimit
	if freePack {
		limitBase = planLimit + creditedUnits
	}
	limit := math.Max(0, jsRound(math.Max(math.Max(limitBase, polarLimit), math.Max(creditedUnits, remainingFromPolar))))
	remaining := limit - roundedUsed
	if balanceValue > 0 {
		remaining = math.Max(limit-roundedUsed, remainingFromPolar)
	}
	data := AiCreditsData{
		Version:   aiCreditsCacheSchemaVersion,
		Used:      roundedUsed,
		Limit:     limit,
		Balance:   remaining,
		MeterID:   AICreditsMeterID,
		UpdatedAt: updatedAt,
		Available: true,
		Status:    "available",
	}
	packThreshold := 0.0
	if includesPlanCredits {
		packThreshold = planLimit
	}
	if planTier == "free" && creditedUnits > packThreshold {
		data.HasCreditPack = true
	}
	if remaining <= 0 {
		data.Status = "exhausted"
	}
	return data
}

func defaultISO(now time.Time) string {
	return now.UTC().Format("2006-01-02T15:04:05.000Z")
}

func planCacheVersion(at *time.Time, key string) string {
	if at == nil || key == "" {
		return ""
	}
	return fmt.Sprintf("%013d:%s", at.UnixMilli(), key)
}

func unavailableAiCredits(updatedAt string) AiCreditsData {
	return AiCreditsData{
		Version:   aiCreditsCacheSchemaVersion,
		Used:      0,
		Limit:     aiCreditsFreeLimit,
		Balance:   0,
		MeterID:   AICreditsMeterID,
		UpdatedAt: updatedAt,
		Available: false,
		Status:    "unavailable",
	}
}

func parseCachedCredits(raw string) (AiCreditsData, string, bool) {
	var document map[string]any
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		return AiCreditsData{}, "", false
	}
	version, versionOK := document["version"].(float64)
	used, usedOK := document["used"].(float64)
	limit, limitOK := document["limit"].(float64)
	if !versionOK || version != aiCreditsCacheSchemaVersion || !usedOK || !limitOK {
		return AiCreditsData{}, "", false
	}
	balance := math.Max(0, limit-used)
	if value, ok := document["balance"].(float64); ok {
		balance = value
	}
	available := false
	if flag, ok := document["available"].(bool); ok {
		available = flag
	}
	statusValue, _ := document["status"].(string)
	meterID, _ := document["meterId"].(string)
	if meterID == "" {
		meterID = AICreditsMeterID
	}
	updatedAt, _ := document["updatedAt"].(string)
	if updatedAt == "" {
		updatedAt = defaultISO(time.Now())
	}
	hasCreditPack := jsTruthy(document["hasCreditPack"])
	planVersion, _ := document[planCacheVersionField].(string)
	payload := AiCreditsData{
		Version:       aiCreditsCacheSchemaVersion,
		Used:          used,
		HasCreditPack: hasCreditPack,
		Limit:         limit,
		Balance:       balance,
		MeterID:       meterID,
		UpdatedAt:     updatedAt,
		Available:     available,
		Status:        "available",
	}
	if !available {
		payload.Status = "unavailable"
	} else if statusValue == "exhausted" || balance <= 0 {
		payload.Status = "exhausted"
	}
	return payload, planVersion, true
}

func evalResultIsOne(result any) bool {
	switch value := result.(type) {
	case int64:
		return value == 1
	case int:
		return value == 1
	case int32:
		return value == 1
	case float64:
		return value == 1
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		return err == nil && parsed == 1
	case []byte:
		parsed, err := strconv.ParseInt(strings.TrimSpace(string(value)), 10, 64)
		return err == nil && parsed == 1
	default:
		return false
	}
}

func (c *Client) cacheClient(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if c == nil || c.env == nil || c.env.Cache == nil {
		return nil, errors.New("gifts: cache client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := c.env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("gifts: cache client is nil")
	}
	return client, nil
}

func (c *Client) acceptPlanCredits(ctx context.Context, cache redis.UniversalClient, channelID string, payload AiCreditsData, version, raw, mode string) (bool, error) {
	exhausted := "0"
	if payload.Status == "exhausted" {
		exhausted = "1"
	}
	keys := []string{
		fmt.Sprintf(aiCreditsCacheKeyFormat, channelID),
		fmt.Sprintf(aiCreditsExhaustKeyFormat, channelID),
		fmt.Sprintf(legacyAiCreditsExhaustFormat, channelID),
		fmt.Sprintf(planCacheFenceKeyFormat, channelID),
	}
	result, err := cache.Eval(ctx, acceptPlanCreditsScript, keys, version, raw, mode, exhausted, strconv.Itoa(aiCreditsCacheTTLSeconds)).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return evalResultIsOne(result), nil
}

func (c *Client) getAiCredits(ctx context.Context, user User, channelID string, requireVerified bool) (AiCreditsData, error) {
	nowText := defaultISO(c.now())
	cache, err := c.cacheClient(ctx, "getAiCredits")
	if err != nil {
		return AiCreditsData{}, err
	}
	cacheKey := fmt.Sprintf(aiCreditsCacheKeyFormat, channelID)
	cached, err := cache.Get(ctx, cacheKey).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return AiCreditsData{}, err
	}
	if cached != "" {
		if parsed, version, ok := parseCachedCredits(cached); ok {
			available := !requireVerified || (parsed.Available && parsed.Status != "unavailable")
			payload := parsed
			payload.Available = available
			if !available {
				payload.Status = "unavailable"
			} else if parsed.Status == "exhausted" || parsed.Balance <= 0 {
				payload.Status = "exhausted"
			} else {
				payload.Status = "available"
			}
			accepted, acceptErr := c.acceptPlanCredits(ctx, cache, channelID, payload, version, cached, "read")
			if acceptErr == nil && accepted {
				return payload, nil
			}
		}
	}

	currentUser := user
	fence := ""
	version := ""
	payload := unavailableAiCredits(nowText)
	updated := false
	fenceKey := fmt.Sprintf(planCacheFenceKeyFormat, channelID)
	fenceValue, fenceErr := cache.Get(ctx, fenceKey).Result()
	if fenceErr == nil || errors.Is(fenceErr, redis.Nil) {
		fence = fenceValue
		var currentErr error
		if fence != "" {
			current, err := c.store.FindCurrentPlanUser(ctx, channelID, user.PolarSHCustomerID)
			if err != nil {
				currentErr = err
			} else if current == nil {
				currentErr = errors.New("missing owner")
			} else {
				version = planCacheVersion(current.PolarPlanEventAt, current.PolarPlanEventKey)
				if version < fence {
					currentErr = errors.New("stale plan")
				} else {
					currentUser = *current
				}
			}
		}
		if currentErr == nil {
			if currentUser.PolarSHCustomerID == "" {
				if fence == "" {
					limit := aiCreditLimitForPlan(currentUser.PlanTier)
					payload = unavailableAiCredits(nowText)
					payload.Limit = limit
					payload.Balance = limit
					updated = true
				}
			} else {
				state, stateErr := c.provider.GetCustomerState(ctx, currentUser.PolarSHCustomerID)
				if stateErr == nil {
					activeMeters := doc.Array(state, "active_meters")
					activeSubscriptions := doc.Array(state, "active_subscriptions")
					var meterMap map[string]any
					foundMeter := false
					for _, item := range activeMeters {
						if doc.String(item, "meter_id") == AICreditsMeterID {
							meterMap = doc.Map(item)
							foundMeter = meterMap != nil
							break
						}
					}
					payload = BuildAiCreditsDataFromMeter(meterMap, currentUser.PlanTier, includesPolarPlanCredits(activeSubscriptions), nowText)
					if requireVerified && !foundMeter {
						payload.Available = false
						payload.Status = "unavailable"
					}
					wire := wireAiCreditsData{
						Version:       payload.Version,
						Used:          payload.Used,
						HasCreditPack: payload.HasCreditPack,
						Limit:         payload.Limit,
						Balance:       payload.Balance,
						MeterID:       payload.MeterID,
						UpdatedAt:     payload.UpdatedAt,
						Available:     payload.Available,
						Status:        payload.Status,
						PlanVersion:   version,
					}
					raw, marshalErr := marshalJSON(wire)
					if marshalErr == nil {
						accepted, acceptErr := c.acceptPlanCredits(ctx, cache, channelID, payload, version, string(raw), "write")
						if acceptErr == nil && accepted {
							updated = true
						}
					}
				}
			}
		}
	}
	if updated {
		return payload, nil
	}

	// Fallback from plan limit; never revive a paid allowance after a plan
	// fence or a fence created during provider failure.
	fallback := unavailableAiCredits(nowText)
	if fence != "" {
		return fallback, nil
	}
	if again, getErr := cache.Get(ctx, fenceKey).Result(); getErr == nil && again != "" {
		return fallback, nil
	} else if getErr != nil && !errors.Is(getErr, redis.Nil) {
		return fallback, nil
	}
	limit := aiCreditLimitForPlan(currentUser.PlanTier)
	exhausted := false
	canonical, canonErr := cache.Exists(ctx, fmt.Sprintf(aiCreditsExhaustKeyFormat, channelID)).Result()
	legacy, legacyErr := cache.Exists(ctx, fmt.Sprintf(legacyAiCreditsExhaustFormat, channelID)).Result()
	if canonErr == nil && legacyErr == nil && (canonical == 1 || legacy == 1) {
		exhausted = true
	}
	if exhausted {
		return AiCreditsData{
			Version:   aiCreditsCacheSchemaVersion,
			Used:      limit,
			Limit:     limit,
			Balance:   0,
			MeterID:   AICreditsMeterID,
			UpdatedAt: nowText,
			Available: true,
			Status:    "exhausted",
		}, nil
	}
	return AiCreditsData{
		Version:   aiCreditsCacheSchemaVersion,
		Used:      0,
		Limit:     limit,
		Balance:   limit,
		MeterID:   AICreditsMeterID,
		UpdatedAt: nowText,
		Available: false,
		Status:    "unavailable",
	}, nil
}

// refreshRecipientCredits mirrors refreshRecipientCredits in credit_gifts.ts:
// pin the recipient's Polar customer mapping, clear the cached credit
// snapshot, then rebuild the real meter snapshot (including any existing
// debt) through getAiCredits(requireVerified: true).
func (c *Client) refreshRecipientCredits(ctx context.Context, gift *Gift) error {
	if gift == nil {
		return errors.New("Gift delivery failed")
	}
	matched, err := c.store.UpdateUserCustomerMapping(ctx, gift.RecipientID, gift.RecipientCustomerID, c.now())
	if err != nil {
		return err
	}
	if matched == 0 {
		return errors.New("Gift recipient customer mapping changed")
	}
	cache, err := c.cacheClient(ctx, "credit-gift-delivery")
	if err != nil {
		return err
	}
	channelID := gift.RecipientChannelID
	if err := cache.Del(ctx, fmt.Sprintf(aiCreditsCacheKeyFormat, channelID)).Err(); err != nil {
		return err
	}
	user, err := c.store.FindUserByID(ctx, gift.RecipientID)
	if err != nil {
		return err
	}
	if user == nil {
		return errors.New("Gift recipient account disappeared")
	}
	_, err = c.getAiCredits(ctx, *user, channelID, true)
	if err != nil {
		return err
	}
	return nil
}
