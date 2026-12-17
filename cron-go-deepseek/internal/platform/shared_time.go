package platform

import (
	"fmt"
	"math"
	"time"
)

// MillisecondsDuration converts milliseconds to a Duration, clamping negative
// values to zero and overflowing values to the maximum Duration.
func MillisecondsDuration(ms float64) time.Duration {
	if ms <= 0 {
		return 0
	}
	if ms > float64(math.MaxInt64)/float64(time.Millisecond) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// SecondsDuration converts seconds to a Duration, clamping negative values to
// zero and overflowing values to the maximum Duration.
func SecondsDuration(seconds float64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	if seconds > float64(math.MaxInt64)/float64(time.Second) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(seconds * float64(time.Second))
}

// NextUTCMidnight returns the next 00:00 UTC strictly after now.
func NextUTCMidnight(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC)
}

// UntilNextUTCMidnight returns the delay to the next 00:00 UTC. Exactly
// midnight waits a full UTC day.
func UntilNextUTCMidnight(now time.Time) time.Duration {
	utc := now.UTC()
	delay := NextUTCMidnight(now).Sub(utc)
	if delay < 0 {
		return 0
	}
	return delay
}

// PlanCacheVersion formats the plan freshness fence version.
func PlanCacheVersion(at time.Time, key string) string {
	if at.IsZero() || key == "" {
		return ""
	}
	return fmt.Sprintf("%013d:%s", at.UnixMilli(), key)
}
