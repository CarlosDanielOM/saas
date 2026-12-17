// Package freereset implements anniversary-based replenishment for Free accounts.
package freereset

import (
	"math"
	"time"

	"dimacron/internal/billing"
)

type Period struct{ Start, End time.Time }

// ResolvePeriod always uses the original UTC day, even after a shorter month.
func ResolvePeriod(anchor, now time.Time) (Period, bool) {
	anchor = anchor.UTC().Truncate(time.Millisecond)
	now = now.UTC()
	if anchor.IsZero() || anchor.After(now) {
		return Period{}, false
	}
	anniversary := func(month time.Month) time.Time {
		last := time.Date(now.Year(), month+1, 0, 0, 0, 0, 0, time.UTC).Day()
		return time.Date(now.Year(), month, min(anchor.Day(), last), anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), time.UTC)
	}
	month := now.Month()
	if anniversary(month).After(now) {
		month--
	}
	return Period{anniversary(month), anniversary(month + 1)}, true
}

type Record struct {
	PeriodStart time.Time  `bson:"periodStart"`
	PeriodEnd   time.Time  `bson:"periodEnd"`
	Status      string     `bson:"status"`
	Credits     float64    `bson:"credits"`
	ExternalID  string     `bson:"externalId"`
	UpdatedAt   time.Time  `bson:"updatedAt"`
	CompletedAt *time.Time `bson:"completedAt"`
}

const (
	Initialize   = "initialize"
	Skip         = "skip"
	Grant        = "grant"
	CompleteZero = "complete_zero"
)

type Decision struct {
	Action, ExternalID string
	Credits            float64
}

func Decide(userID string, period Period, previous *Record, used float64) Decision {
	if period.Start.IsZero() || userID == "" {
		return Decision{Action: Skip}
	}
	id := "free-credit-reset-" + userID + "-" + period.Start.UTC().Format(time.DateOnly)
	if previous == nil || previous.PeriodStart.IsZero() {
		return Decision{Action: Initialize, ExternalID: id}
	}
	if previous.PeriodStart.After(period.Start) {
		return Decision{Action: Skip}
	}
	credits := min(float64(billing.FreeLimit), math.Floor(used))
	if previous.Status == "pending" {
		// Finish the old claim even if this scan is in a later period.
		id = previous.ExternalID
		credits = math.Floor(previous.Credits)
	} else if previous.PeriodStart.Equal(period.Start) {
		return Decision{Action: Skip}
	}
	if id == "" || math.IsNaN(credits) || math.IsInf(credits, 0) {
		return Decision{Action: Skip}
	}
	if credits > 0 {
		return Decision{Grant, id, credits}
	}
	return Decision{Action: CompleteZero, ExternalID: id}
}
