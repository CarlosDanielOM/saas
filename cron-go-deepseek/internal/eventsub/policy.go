package eventsub

import "time"

const (
	// PendingVerificationGrace is how long a webhook subscription waiting for
	// callback verification counts as healthy.
	PendingVerificationGrace = 30 * time.Minute

	defaultCircuitBreakerRatio    = 0.25
	defaultCircuitBreakerMinCount = 5
)

// RemoteIsHealthy mirrors remoteIsHealthy: enabled subscriptions are healthy;
// pending webhook verification is healthy for at most 30 minutes after
// created_at. Invalid timestamps are unhealthy.
func RemoteIsHealthy(now time.Time, remote RemoteSubscription) bool {
	if remote.Status == "enabled" {
		return true
	}
	if remote.Status != "webhook_callback_verification_pending" {
		return false
	}
	createdAt, ok := parseDateValue(remote.CreatedAt)
	if !ok {
		return false
	}
	age := now.Sub(createdAt)
	return age <= PendingVerificationGrace
}

// ShouldTripEventsubCircuitBreaker mirrors
// shouldTripEventsubCircuitBreaker(totalManaged, unhealthyManaged, ratio,
// minCount). Nil ratio/minCount use the baseline defaults 0.25 and 5.
func ShouldTripEventsubCircuitBreaker(totalManaged, unhealthyManaged int, ratio *float64, minCount *int) bool {
	if totalManaged <= 0 {
		return false
	}
	effectiveRatio := defaultCircuitBreakerRatio
	if ratio != nil {
		effectiveRatio = *ratio
	}
	effectiveMinCount := defaultCircuitBreakerMinCount
	if minCount != nil {
		effectiveMinCount = *minCount
	}
	if effectiveMinCount < 1 {
		effectiveMinCount = 1
	}
	if unhealthyManaged < effectiveMinCount {
		return false
	}
	clampedRatio := effectiveRatio
	if clampedRatio < 0 {
		clampedRatio = 0
	}
	if clampedRatio > 1 {
		clampedRatio = 1
	}
	return float64(unhealthyManaged)/float64(totalManaged) > clampedRatio
}
