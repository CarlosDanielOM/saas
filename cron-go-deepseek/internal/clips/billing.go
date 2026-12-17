package clips

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/platform"
)

// AI credit constants mirrored from billing.ts / referral.ts.
const (
	AICreditsMeterID      = "5103e79b-fd74-4ba8-a287-f95574f9addf"
	AICreditsFreeLimit    = 25000.0
	AICreditsPremiumLimit = 200000.0
	AICreditsProLimit     = 800000.0
	AICreditsCacheVersion = 3
	AICreditsCacheTTL     = 5 * 60 * time.Second
	AICreditsMaxResponse  = 32 << 20
)

var aiCreditLimits = map[string]float64{
	"free":    AICreditsFreeLimit,
	"premium": AICreditsPremiumLimit,
	"pro":     AICreditsProLimit,
}

var polarProductIDs = map[string]struct{}{
	"fccf0669-adab-447d-89c8-d77d8b83bea5": {},
	"55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134": {},
	"1468eea1-7ad0-40d2-b828-4d4cd6b4abdc": {},
}

// AcceptPlanCreditsLua is the exact plan-cache fencing script.
const AcceptPlanCreditsLua = `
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

// AiCreditsData mirrors AiCreditsData.
type AiCreditsData struct {
	Version       int     `json:"version"`
	Used          float64 `json:"used"`
	Limit         float64 `json:"limit"`
	Balance       float64 `json:"balance"`
	MeterID       string  `json:"meterId"`
	UpdatedAt     string  `json:"updatedAt"`
	Available     bool    `json:"available"`
	Status        string  `json:"status"`
	HasCreditPack bool    `json:"hasCreditPack,omitempty"`
}

type cachedAiCreditsPayload struct {
	Version          int     `json:"version"`
	Used             float64 `json:"used"`
	Limit            float64 `json:"limit"`
	Balance          float64 `json:"balance"`
	MeterID          string  `json:"meterId"`
	UpdatedAt        string  `json:"updatedAt"`
	Available        bool    `json:"available"`
	Status           string  `json:"status"`
	HasCreditPack    bool    `json:"hasCreditPack,omitempty"`
	PolarPlanVersion string  `json:"__polar_plan_version"`
}

// CreditCache is the narrow Redis surface used by getAiCredits.
type CreditCache interface {
	Get(ctx context.Context, key string) (string, error)
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
	Exists(ctx context.Context, key string) (int64, error)
}

// CreditReader ports getAiCredits over bounded cache, Mongo and Polar hooks.
type CreditReader struct {
	Cache          CreditCache
	GetCurrentPlan func(ctx context.Context, channelID, customerID string) (*User, error)
	GetState       func(ctx context.Context, customerID string) (map[string]any, error)
	Clock          platform.Clock
	Log            platform.Logger
}

func isoMillis(value time.Time) string {
	return value.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
}

func planCacheFenceKey(channelID string) string {
	return "twitch:" + channelID + ":ai:credits:plan-version"
}

func planCacheVersion(at *time.Time, key string) string {
	if at == nil || key == "" {
		return ""
	}
	return fmt.Sprintf("%013d:%s", at.UnixMilli(), key)
}

func creditLimitForPlan(planTier string) float64 {
	if limit, ok := aiCreditLimits[planTier]; ok {
		return limit
	}
	return AICreditsFreeLimit
}

// CreditLimitForPlan exposes the plan AI credit limit mapping.
func CreditLimitForPlan(planTier string) float64 {
	return creditLimitForPlan(planTier)
}

func unavailableAiCredits(now time.Time) AiCreditsData {
	return AiCreditsData{
		Version:   AICreditsCacheVersion,
		Used:      0,
		Limit:     AICreditsFreeLimit,
		Balance:   0,
		MeterID:   AICreditsMeterID,
		UpdatedAt: isoMillis(now),
		Available: false,
		Status:    "unavailable",
	}
}

func resultIsOne(value any) bool {
	switch typed := value.(type) {
	case int64:
		return typed == 1
	case int:
		return typed == 1
	case int32:
		return typed == 1
	case uint64:
		return typed == 1
	case float64:
		return typed == 1
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return err == nil && parsed == 1
	case []byte:
		parsed, err := strconv.ParseInt(strings.TrimSpace(string(typed)), 10, 64)
		return err == nil && parsed == 1
	default:
		return false
	}
}

// IncludesPolarPlanCredits mirrors includesPolarPlanCredits over decoded JSON.
func IncludesPolarPlanCredits(subscriptions any) bool {
	array, ok := subscriptions.([]any)
	if !ok {
		// Missing/null is optional chained to undefined ?? true.
		return true
	}
	for _, item := range array {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		product := mapString(entry, "product_id")
		if product == "" {
			product = mapString(entry, "productId")
		}
		if _, known := polarProductIDs[product]; known {
			return true
		}
	}
	return false
}

func toFiniteMeterNumber(value any, fallback float64) float64 {
	var number float64
	switch typed := value.(type) {
	case float64:
		number = typed
	case float32:
		number = float64(typed)
	case int:
		number = float64(typed)
	case int64:
		number = float64(typed)
	case bool:
		if typed {
			number = 1
		}
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			number = 0
		} else {
			parsed, err := strconv.ParseFloat(trimmed, 64)
			if err != nil {
				return fallback
			}
			number = parsed
		}
	case nil:
		number = 0
	default:
		return fallback
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return fallback
	}
	return number
}

func meterToFinite(meter map[string]any, key string, fallback float64) float64 {
	if meter == nil {
		return fallback
	}
	value, exists := meter[key]
	if !exists {
		return fallback
	}
	return toFiniteMeterNumber(value, fallback)
}

// BuildAiCreditsDataFromMeter ports buildAiCreditsDataFromMeter.
func BuildAiCreditsDataFromMeter(meter map[string]any, includesPlanCredits bool, planTier string, updatedAt time.Time) AiCreditsData {
	polarLimit := meterToFinite(meter, "limit", 0)
	creditedUnits := meterToFinite(meter, "credited_units", 0)
	planLimit := creditLimitForPlan(planTier)
	consumedUnits := meterToFinite(meter, "consumed_units", math.NaN())
	balanceValue := meterToFinite(meter, "balance", math.NaN())

	used := 0.0
	if finite(consumedUnits) && consumedUnits > 0 {
		used = consumedUnits
	} else if creditedUnits > 0 && finite(balanceValue) {
		used = math.Max(0, creditedUnits-balanceValue)
	} else if finite(balanceValue) && balanceValue < 0 {
		used = math.Abs(balanceValue)
	} else if finite(consumedUnits) {
		used = math.Max(0, consumedUnits)
	}
	roundedUsed := math.Max(0, math.Round(used))
	remainingFromPolar := 0.0
	if finite(balanceValue) {
		remainingFromPolar = math.Max(0, math.Round(balanceValue))
	}
	freePack := planTier == "free" && !includesPlanCredits && creditedUnits > 0
	baseLimit := planLimit
	if freePack {
		baseLimit = planLimit + creditedUnits
	}
	limit := math.Max(0, math.Round(math.Max(math.Max(baseLimit, polarLimit), math.Max(creditedUnits, remainingFromPolar))))
	var remaining float64
	if balanceValue > 0 {
		remaining = math.Max(limit-roundedUsed, remainingFromPolar)
	} else {
		remaining = limit - roundedUsed
	}
	hasCreditPack := false
	threshold := 0.0
	if includesPlanCredits {
		threshold = planLimit
	}
	if planTier == "free" && creditedUnits > threshold {
		hasCreditPack = true
	}
	status := "available"
	if remaining <= 0 {
		status = "exhausted"
	}
	return AiCreditsData{
		Version:       AICreditsCacheVersion,
		Used:          roundedUsed,
		Limit:         limit,
		Balance:       remaining,
		MeterID:       AICreditsMeterID,
		UpdatedAt:     isoMillis(updatedAt),
		Available:     true,
		Status:        status,
		HasCreditPack: hasCreditPack,
	}
}

func (r *CreditReader) now() time.Time {
	if r != nil {
		return ClockNow(r.Clock)
	}
	return time.Now()
}

func (r *CreditReader) logError(ctx context.Context, message string, fields map[string]any) {
	if r == nil || r.Log == nil {
		return
	}
	_ = r.Log.Log(ctx, platform.LogLevelError, "getAiCredits", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

// GetAiCredits ports getAiCredits including cached plan fencing and the
// plan-limit fallback when Polar is unavailable.
func (r *CreditReader) GetAiCredits(ctx context.Context, user *User, channelID string) (AiCreditsData, error) {
	ctx = ensureContext(ctx)
	if r == nil || r.Cache == nil {
		return AiCreditsData{}, errors.New("AI credit cache is not configured")
	}
	cache := r.Cache
	cacheKey := "twitch:" + channelID + ":ai:credits"
	exhaustKey := "twitch:" + channelID + ":ai:exhaust"
	legacyExhaustKey := channelID + ":ai:exhaust"
	fenceKey := planCacheFenceKey(channelID)

	accept := func(payload AiCreditsData, version, raw, mode string) (bool, error) {
		exhaustedFlag := "0"
		if payload.Status == "exhausted" {
			exhaustedFlag = "1"
		}
		result, err := cache.Eval(ctx, AcceptPlanCreditsLua, []string{cacheKey, exhaustKey, legacyExhaustKey, fenceKey},
			version, raw, mode, exhaustedFlag, strconv.Itoa(int(AICreditsCacheTTL/time.Second)))
		if err != nil {
			return false, err
		}
		return resultIsOne(result), nil
	}

	cached, err := cache.Get(ctx, cacheKey)
	if err != nil {
		return AiCreditsData{}, err
	}
	if cached != "" {
		accepted := false
		var payload AiCreditsData
		var version string
		func() {
			var parsed map[string]any
			if json.Unmarshal([]byte(cached), &parsed) != nil {
				return
			}
			versionNumber, versionOK := parsed["version"].(float64)
			used, usedOK := parsed["used"].(float64)
			limit, limitOK := parsed["limit"].(float64)
			if !versionOK || versionNumber != AICreditsCacheVersion || !usedOK || !limitOK {
				return
			}
			balance := math.Max(0, limit-used)
			if balanceValue, ok := parsed["balance"].(float64); ok {
				balance = balanceValue
			}
			meterID, _ := parsed["meterId"].(string)
			if meterID == "" {
				meterID = AICreditsMeterID
			}
			updatedAt, _ := parsed["updatedAt"].(string)
			if updatedAt == "" {
				updatedAt = isoMillis(r.now())
			}
			status := "available"
			if parsedStatus, ok := parsed["status"].(string); ok && parsedStatus == "exhausted" {
				status = "exhausted"
			} else if balance <= 0 {
				status = "exhausted"
			}
			hasCreditPack := JSTruthy(parsed["hasCreditPack"])
			candidate := AiCreditsData{
				Version:       AICreditsCacheVersion,
				Used:          used,
				Limit:         limit,
				Balance:       balance,
				MeterID:       meterID,
				UpdatedAt:     updatedAt,
				Available:     true,
				Status:        status,
				HasCreditPack: hasCreditPack,
			}
			rawVersion := parsed["__polar_plan_version"]
			parsedVersion := ""
			if rawVersion != nil {
				if text, ok := rawVersion.(string); ok {
					parsedVersion = text
				} else if n, ok := rawVersion.(float64); ok {
					parsedVersion = FormatJSNumber(n)
				}
			}
			ok, acceptErr := accept(candidate, parsedVersion, cached, "read")
			if acceptErr == nil && ok {
				payload = candidate
				version = parsedVersion
				accepted = true
			}
		}()
		_ = version
		if accepted {
			return payload, nil
		}
	}

	fence := ""
	currentUser := user
	version := ""
	fetch := func() (AiCreditsData, error) {
		fenceValue, fenceErr := cache.Get(ctx, fenceKey)
		if fenceErr != nil {
			return AiCreditsData{}, fenceErr
		}
		fence = fenceValue
		if fence != "" {
			if r.GetCurrentPlan == nil {
				return AiCreditsData{}, errors.New("current plan lookup is not configured")
			}
			current, planErr := r.GetCurrentPlan(ctx, channelID, user.PolarCustomerID)
			if planErr != nil {
				return AiCreditsData{}, planErr
			}
			if current == nil {
				return unavailableAiCredits(r.now()), nil
			}
			version = planCacheVersion(current.PlanEventAt, current.PlanEventKey)
			if version < fence {
				return unavailableAiCredits(r.now()), nil
			}
			currentUser = current
		}
		if currentUser == nil || currentUser.PolarCustomerID == "" {
			if fence != "" {
				return unavailableAiCredits(r.now()), nil
			}
			payload := unavailableAiCredits(r.now())
			limit := creditLimitForPlan(user.PlanTier)
			payload.Limit = limit
			payload.Balance = limit
			return payload, nil
		}
		if r.GetState == nil {
			return AiCreditsData{}, errors.New("Polar customer state lookup is not configured")
		}
		state, stateErr := r.GetState(ctx, currentUser.PolarCustomerID)
		if stateErr != nil {
			return AiCreditsData{}, stateErr
		}
		var aiMeter map[string]any
		if meters, ok := state["active_meters"].([]any); ok {
			for _, rawMeter := range meters {
				meter, ok := rawMeter.(map[string]any)
				if !ok {
					continue
				}
				if mapString(meter, "meter_id") == AICreditsMeterID {
					aiMeter = meter
					break
				}
			}
		}
		includesPlan := IncludesPolarPlanCredits(state["active_subscriptions"])
		payload := BuildAiCreditsDataFromMeter(aiMeter, includesPlan, currentUser.PlanTier, r.now())
		rawPayload := cachedAiCreditsPayload{
			Version:          payload.Version,
			Used:             payload.Used,
			Limit:            payload.Limit,
			Balance:          payload.Balance,
			MeterID:          payload.MeterID,
			UpdatedAt:        payload.UpdatedAt,
			Available:        payload.Available,
			Status:           payload.Status,
			HasCreditPack:    payload.HasCreditPack,
			PolarPlanVersion: version,
		}
		encoded, marshalErr := MarshalJSONNoEscape(rawPayload)
		if marshalErr != nil {
			return AiCreditsData{}, marshalErr
		}
		ok, acceptErr := accept(payload, version, string(encoded), "write")
		if acceptErr != nil {
			return AiCreditsData{}, acceptErr
		}
		if !ok {
			return unavailableAiCredits(r.now()), nil
		}
		return payload, nil
	}

	if payload, fetchErr := fetch(); fetchErr == nil {
		return payload, nil
	} else {
		r.logError(ctx, "getAiCredits: Polar fetch failed, returning fallback from plan limit", map[string]any{
			"channelID": channelID,
			"error":     fetchErr.Error(),
		})
	}

	if fence == "" {
		fenceValue, fenceErr := cache.Get(ctx, fenceKey)
		if fenceErr != nil {
			return unavailableAiCredits(r.now()), nil
		}
		fence = fenceValue
	}
	if fence != "" {
		return unavailableAiCredits(r.now()), nil
	}
	limit := AICreditsFreeLimit
	if currentUser != nil {
		limit = creditLimitForPlan(currentUser.PlanTier)
	}
	exhausted := false
	canonicalCount, canonicalErr := cache.Exists(ctx, exhaustKey)
	legacyCount, legacyErr := cache.Exists(ctx, legacyExhaustKey)
	if canonicalErr == nil && legacyErr == nil && (canonicalCount == 1 || legacyCount == 1) {
		exhausted = true
	}
	result := AiCreditsData{
		Version:   AICreditsCacheVersion,
		Used:      0,
		Limit:     limit,
		Balance:   limit,
		MeterID:   AICreditsMeterID,
		UpdatedAt: isoMillis(r.now()),
		Available: exhausted,
		Status:    "unavailable",
	}
	if exhausted {
		result.Used = limit
		result.Balance = 0
		result.Status = "exhausted"
	}
	return result, nil
}

// CreditsGetter is the credit lookup boundary used by billing decisions.
type CreditsGetter interface {
	GetAiCredits(ctx context.Context, user *User, channelID string) (AiCreditsData, error)
}

// BillingOperations is the bounded billing boundary used by the workflow.
type BillingOperations interface {
	EnsureCreditsAvailable(ctx context.Context, user *User, channelID string, credits float64) error
	ChargeCredits(ctx context.Context, user *User, channelID string, credits float64, reason, externalID string, verifyBalance bool) error
}

// BillingService ports ensureCreditsAvailable and chargeCredits over
// env.Polar. AI usage event units, reason, idempotency and queue semantics are
// owned by platform.Polar.
type BillingService struct {
	Credits CreditsGetter
	Polar   platform.Polar
}

// NewBillingService constructs the billing service.
func NewBillingService(credits CreditsGetter, polar platform.Polar) *BillingService {
	return &BillingService{Credits: credits, Polar: polar}
}

// EnsureCreditsAvailable ports ensureCreditsAvailable.
func (s *BillingService) EnsureCreditsAvailable(ctx context.Context, user *User, channelID string, credits float64) error {
	if s == nil || s.Credits == nil {
		return errors.New("AI credit lookup is not configured")
	}
	currentCredits, err := s.Credits.GetAiCredits(ctx, user, channelID)
	if err != nil {
		return err
	}
	if currentCredits.Balance < credits {
		return fmt.Errorf("Not enough AI credits. Required %s, available %s.", FormatJSNumber(credits), FormatJSNumber(currentCredits.Balance))
	}
	if user == nil || user.PolarCustomerID == "" {
		return errors.New("A billing customer is required to charge clip recommendation credits.")
	}
	return nil
}

// ChargeCredits ports chargeCredits using env.Polar.SendAIUsage. The credit
// price is a fixed-price charge with no provider cost; platform.Polar derives
// cost USD and credits with the shared accounting contract. Legacy stored
// fractional CostCredits keep their unrounded price in cents while Polar bills
// ceil(credits) independently.
func (s *BillingService) ChargeCredits(ctx context.Context, user *User, channelID string, credits float64, reason, externalID string, verifyBalance bool) error {
	if verifyBalance {
		if err := s.EnsureCreditsAvailable(ctx, user, channelID, credits); err != nil {
			return err
		}
	}
	if s == nil || s.Polar == nil {
		return errors.New("Polar integration is not configured")
	}
	if user == nil || user.PolarCustomerID == "" {
		return errors.New("A billing customer is required to charge clip recommendation credits.")
	}
	usage := platform.AIUsage{
		CustomerID: user.PolarCustomerID,
		ChannelID:  channelID,
		EntryID:    externalID,
		Reason:     reason,
		Credits:    int64(math.Ceil(credits)),
		Mode:       "immediate",
		Usage: map[string]any{
			"requestId":    externalID,
			"category":     "clip_recommendation",
			"operation":    "analyze_vod",
			"source":       "clip_recommendation",
			"provider":     "openrouter",
			"resourceType": "vod_analysis",
			"resourceId":   externalID,
		},
	}
	if finite(credits) {
		priceCents := credits / 1000
		usage.FixedPriceCents = &priceCents
	}
	delivery, err := s.Polar.SendAIUsage(ctx, usage)
	if err != nil {
		return err
	}
	if !delivery.Recorded {
		message := delivery.Message
		if message == "" {
			message = "Failed to charge AI credits"
		}
		return errors.New(message)
	}
	return nil
}

// NewPolarCustomerStateGetter builds the bounded GET /v1/customers/{id}/state
// transport over env.HTTP using the TS POLARSH_* variables.
func NewPolarCustomerStateGetter(env *platform.Env) func(ctx context.Context, customerID string) (map[string]any, error) {
	var vars platform.Vars = platform.OSVars{}
	var doer platform.Doer
	if env != nil {
		if env.Vars != nil {
			vars = env.Vars
		}
		doer = env.HTTP
	}
	return func(ctx context.Context, customerID string) (map[string]any, error) {
		token := vars.Get("POLARSH_OAT")
		if token == "" {
			return nil, errors.New("POLARSH_OAT is not set")
		}
		baseURL := vars.Get("POLARSH_API_BASE_URL")
		if baseURL != "" {
			baseURL = strings.TrimRight(baseURL, "/")
		} else if vars.Get("POLARSH_ENVIRONMENT") == "sandbox" {
			baseURL = "https://sandbox-api.polar.sh"
		} else {
			baseURL = "https://api.polar.sh"
		}
		if doer == nil {
			return nil, errors.New("HTTP client is not configured")
		}
		requestCtx, cancel := context.WithTimeout(ensureContext(ctx), 15*time.Second)
		defer cancel()
		target := baseURL + "/v1/customers/" + url.PathEscape(customerID) + "/state"
		req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response, err := doer.Do(req)
		if err != nil {
			return nil, err
		}
		if response == nil {
			return nil, errors.New("Polar request returned no response")
		}
		defer response.Body.Close()
		body, readErr := io.ReadAll(io.LimitReader(response.Body, AICreditsMaxResponse+1))
		if readErr != nil {
			return nil, readErr
		}
		if len(body) > AICreditsMaxResponse {
			return nil, errors.New("Polar response body is too large")
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			message := strings.TrimSpace(string(body))
			if len(message) > 500 {
				message = message[:500]
			}
			return nil, fmt.Errorf("Polar API error %d: %s", response.StatusCode, message)
		}
		var state map[string]any
		if err := json.Unmarshal(body, &state); err != nil {
			return nil, err
		}
		if state == nil {
			state = map[string]any{}
		}
		return state, nil
	}
}
