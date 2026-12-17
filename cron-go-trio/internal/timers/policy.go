package timers

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"

	"dimacron/internal/doc"
)

const Minutes = "minutes"

type Frequency struct {
	Value float64
	Unit  string
}

// Legacy frequency and heartbeat values counted five-minute ticks. A migrated
// timer or a migrated heartbeat marker is sufficient to suppress conversion.
func (f Frequency) IntervalMinutes() float64 {
	if f.Unit == Minutes {
		return f.Value
	}
	return f.Value * 5
}

var decimalHeartbeat = regexp.MustCompile(`^[+-]?[0-9]+`)

func (f Frequency) NextHeartbeat(raw, unit string) float64 {
	n, err := strconv.ParseFloat(decimalHeartbeat.FindString(doc.TrimSpace(raw)), 64)
	if err != nil || n < 0 || !doc.IsFinite(n) {
		n = 0
	}
	if unit != Minutes && f.Unit != Minutes {
		n *= 5
	}
	return n + 1
}

// ConvertLegacyFrequency is the migration's validation boundary. Existing
// timers keep their configured intervals even when they exceed current limits.
func ConvertLegacyFrequency(ticks float64) (float64, bool) {
	if ticks < 1 || ticks > 24*60/5 || ticks != math.Trunc(ticks) {
		return 0, false
	}
	return ticks * 5, true
}

var frequencyInput = regexp.MustCompile(`^([0-9]+)([mh]?)$`)

func ParseFrequency(raw string) (float64, bool) {
	match := frequencyInput.FindStringSubmatch(strings.ToLower(doc.TrimSpace(raw)))
	if match == nil {
		return 0, false
	}
	amount, err := strconv.ParseFloat(match[1], 64)
	if err != nil || amount <= 0 {
		return 0, false
	}
	if match[2] == "h" {
		amount *= 60
	}
	return amount, true
}

// ValidateEdit applies current plan limits only to edits, never to running timers.
func (f Frequency) ValidateEdit(requested *float64, tier string) (float64, error) {
	minutes := f.IntervalMinutes()
	if requested != nil {
		minutes = *requested
	}
	if !doc.IsFinite(minutes) || minutes <= 0 || math.Trunc(minutes) != minutes {
		return minutes, errors.New("Frequency must be a positive whole number of minutes")
	}
	switch tier {
	case "pro":
		if minutes > 180 {
			return minutes, errors.New("Pro timers must be between 1 and 180 minutes")
		}
	case "premium":
		if minutes > 180 || math.Mod(minutes, 5) != 0 {
			return minutes, errors.New("Premium timers must use 5-minute intervals from 5 to 180 minutes")
		}
	default:
		if minutes > 60 || math.Mod(minutes, 10) != 0 {
			return minutes, errors.New("Free timers must use 10, 20, 30, 40, 50, or 60 minutes")
		}
	}
	return minutes, nil
}
