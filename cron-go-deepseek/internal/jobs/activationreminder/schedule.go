package activationreminder

import (
	"time"

	"dimacron/internal/platform"
)

// delayToNextUTCMidnight mirrors getDelayToNextUtcMidnight: setUTCHours(24)
// always schedules the following UTC day, so exactly midnight waits 24 hours.
func delayToNextUTCMidnight(now time.Time) time.Duration {
	return platform.UntilNextUTCMidnight(now)
}
