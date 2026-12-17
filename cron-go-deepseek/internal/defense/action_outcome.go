package defense

import (
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"dimacron/internal/wire"
)

var actionAlreadyBannedPattern = regexp.MustCompile(`(?i)^(The user specified in the user_id field is already banned|user is already banned)\.?$`)

// ActionBanRateLimitHeaders parses Twitch's rate-limit response headers with
// the same non-negative finite-number rules as banRateLimitHeaders.
func ActionBanRateLimitHeaders(headers http.Header, nowMs int64) (remaining, resetAt, retryAfterMs *float64) {
	if headers == nil {
		return nil, nil, nil
	}
	number := func(name string) *float64 {
		raw := headers.Get(name)
		trimmed := wire.TrimSpace(raw)
		if trimmed == "" {
			return nil
		}
		value, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return nil
		}
		return &value
	}
	reset := number("Ratelimit-Reset")
	seconds := number("Retry-After")
	if reset != nil {
		value := *reset * 1000
		resetAt = &value
	}
	if seconds != nil {
		value := *seconds * 1000
		retryAfterMs = &value
	} else if raw := headers.Get("Retry-After"); raw != "" {
		if parsed, ok := actionParseHTTPDate(raw); ok {
			value := float64(parsed.UnixMilli() - nowMs)
			if value < 0 {
				value = 0
			}
			retryAfterMs = &value
		}
	}
	return number("Ratelimit-Remaining"), resetAt, retryAfterMs
}

func actionParseHTTPDate(raw string) (time.Time, bool) {
	if parsed, err := http.ParseTime(raw); err == nil {
		return parsed, true
	}
	for _, layout := range []string{time.RFC1123, time.RFC1123Z, time.RFC850, time.ANSIC, time.RFC3339Nano} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// ActionDefenseOutcome ports defenseActionOutcome(result, failures, now).
func ActionDefenseOutcome(result ActionBanResponse, failures int, now int64) ActionOutcome {
	alreadyBanned := result.Error && result.Status == http.StatusBadRequest && actionAlreadyBannedPattern.MatchString(result.Message)
	succeeded := !result.Error || alreadyBanned
	limited := result.Status == http.StatusTooManyRequests
	failureCount := failures
	if result.Error && !limited && !succeeded {
		failureCount++
	}
	terminal := !succeeded &&
		(result.Status == http.StatusBadRequest || result.Status == http.StatusNotFound ||
			result.Status == http.StatusUnprocessableEntity || failureCount >= 8)

	reset := math.Max(pointerValueOrZero(result.RateLimitResetAt),
		float64(now)+pointerValueOrZero(result.RetryAfterMs))
	endpointLimited := limited && result.RateLimitRemaining != nil && *result.RateLimitRemaining > ActionBudgetReserve
	limitPause := math.Max(float64(now)+30_000, reset+1000)
	globalPause := 0.0
	switch {
	case limited && !endpointLimited:
		globalPause = limitPause
	case result.Status == http.StatusUnauthorized:
		globalPause = float64(now) + 60_000
	case result.RateLimitRemaining != nil && *result.RateLimitRemaining <= ActionBudgetReserve:
		globalPause = math.Max(float64(now)+1000, reset+1000)
	}
	backoff := float64(now) + math.Min(60_000, 1000*math.Pow(2, math.Min(float64(failureCount), 6)))
	if result.Status == http.StatusForbidden {
		backoff = float64(now) + 60_000
	}
	channelPolicyPause := 0.0
	if endpointLimited {
		channelPolicyPause = limitPause
	}
	retryAt := math.Max(globalPause, math.Max(channelPolicyPause, backoff))

	status := ActionStatusPending
	if succeeded {
		status = ActionStatusSucceeded
	} else if terminal {
		status = ActionStatusFailed
	}
	channelPause := 0.0
	if result.Status == http.StatusForbidden || endpointLimited {
		channelPause = retryAt
	}
	return ActionOutcome{
		Status:       status,
		Failures:     failureCount,
		GlobalPause:  globalPause,
		RetryAt:      retryAt,
		ChannelPause: channelPause,
	}
}

func pointerValueOrZero(value *float64) float64 {
	if value == nil || math.IsNaN(*value) {
		return 0
	}
	return *value
}

// ActionCurrentRate ports currentRate(state): default 5, clamped to [1, 10].
func ActionCurrentRate(state ActionPacingState) float64 {
	rate := state.RatePerSecond
	if math.IsNaN(rate) || rate == 0 {
		rate = ActionDefaultRate
	}
	if rate < 1 {
		return 1
	}
	if rate > ActionMaxRate {
		return ActionMaxRate
	}
	return rate
}

// ActionAdaptivePacing ports adaptiveDefensePacing(state, result, now, scope).
func ActionAdaptivePacing(state ActionPacingState, result ActionBanResponse, now int64, scope string) ActionPacingResult {
	rate := ActionCurrentRate(state)
	streak := state.SuccessStreak
	headersAvailable := result.RateLimitRemaining != nil && result.RateLimitResetAt != nil &&
		*result.RateLimitResetAt > float64(now)
	globalThrottle := result.Status == http.StatusTooManyRequests &&
		(result.RateLimitRemaining == nil || *result.RateLimitRemaining <= ActionBudgetReserve)

	if result.Status == http.StatusTooManyRequests && (scope == "channel" || globalThrottle) {
		rate = math.Max(1, rate/2)
		streak = 0
	} else if !result.Error && headersAvailable && *result.RateLimitRemaining > ActionBudgetReserve {
		streak++
		if streak >= 20 {
			rate = math.Min(ActionMaxRate, rate+1)
			streak = 0
		}
	} else {
		streak = 0
		if !headersAvailable {
			rate = math.Min(ActionDefaultRate, rate)
		}
	}

	budgetInterval := 0.0
	if scope == "global" && headersAvailable {
		remaining := math.Max(1, *result.RateLimitRemaining-ActionBudgetReserve)
		budgetInterval = math.Ceil((*result.RateLimitResetAt - float64(now)) / remaining)
	}
	interval := math.Max(math.Ceil(1000/rate), budgetInterval)
	return ActionPacingResult{
		RatePerSecond: rate,
		SuccessStreak: streak,
		IntervalMs:    interval,
	}
}

// ActionTruncMS matches TimeClip's integer millisecond truncation for new Date.
func ActionTruncMS(value float64) int64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return int64(math.Trunc(value))
}
