package timers

import (
	"math"
	"regexp"
	"strconv"
)

// TimerFrequencyUnit is the current stored timer unit.
const TimerFrequencyUnit = "minutes"

// MaxGrandfatheredTimerMinutes is the largest legacy five-minute tick timer.
const MaxGrandfatheredTimerMinutes = 24 * 60

// TimerPlanTier is the streamer plan used to validate timer intervals.
type TimerPlanTier = string

// TimerFrequencyValue is the frequency subset of a timer document.
type TimerFrequencyValue struct {
	Frequency     float64
	FrequencyUnit string
}

// TimerIntervalValidation is the result of validating an interval.
type TimerIntervalValidation struct {
	Valid bool
	Error string
}

// TimerEditIntervalValidation is an interval edit validation result.
type TimerEditIntervalValidation struct {
	TimerIntervalValidation
	Minutes float64
}

const (
	maxCurrentTimerMinutes  = 180
	maxLegacyFrequencyTicks = MaxGrandfatheredTimerMinutes / 5
)

var freeTimerIntervals = map[float64]bool{
	10: true, 20: true, 30: true, 40: true, 50: true, 60: true,
}

var (
	timerFrequencyInputPattern = regexp.MustCompile(`^([0-9]+)([mh])?$`)
)

func isWholeNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value
}

func numericValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	default:
		return 0, false
	}
}

// ConvertLegacyTimerFrequency converts a legacy five-minute tick value to
// minutes, returning false when the value is not an integer in [1, 288].
func ConvertLegacyTimerFrequency(frequency any) (float64, bool) {
	value, ok := numericValue(frequency)
	if !ok || !isWholeNumber(value) || value < 1 || value > maxLegacyFrequencyTicks {
		return 0, false
	}
	return value * 5, true
}

// GetTimerIntervalMinutes returns the timer interval in minutes, multiplying
// legacy five-minute tick values.
func GetTimerIntervalMinutes(timer TimerFrequencyValue) float64 {
	if timer.FrequencyUnit == TimerFrequencyUnit {
		return timer.Frequency
	}
	return timer.Frequency * 5
}

// GetTimerHeartbeatMinutes normalizes a stored heartbeat to minutes once,
// preserving values already stored in minutes.
func GetTimerHeartbeatMinutes(timer TimerFrequencyValue, storedHeartbeat float64, heartbeatUnit string) float64 {
	safeHeartbeat := storedHeartbeat
	if math.IsNaN(safeHeartbeat) || math.IsInf(safeHeartbeat, 0) || safeHeartbeat < 0 {
		safeHeartbeat = 0
	}
	if heartbeatUnit == TimerFrequencyUnit || timer.FrequencyUnit == TimerFrequencyUnit {
		return safeHeartbeat
	}
	return safeHeartbeat * 5
}

// ParseTimerFrequencyInput parses a user-entered interval such as "7", "7m"
// or "2h" into minutes. Empty, zero and malformed inputs return nil.
func ParseTimerFrequencyInput(rawValue string) *float64 {
	if rawValue == "" {
		return nil
	}
	value := TrimJSWhitespace(rawValue)
	value = toLowerASCII(value)
	match := timerFrequencyInputPattern.FindStringSubmatch(value)
	if match == nil {
		return nil
	}
	amount, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			amount, _ = strconv.ParseFloat(match[1], 64)
		} else {
			return nil
		}
	}
	if math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 {
		return nil
	}
	if match[2] == "h" {
		amount *= 60
	}
	return &amount
}

func toLowerASCII(value string) string {
	bytes := []byte(value)
	for i := range bytes {
		if bytes[i] >= 'A' && bytes[i] <= 'Z' {
			bytes[i] += 'a' - 'A'
		}
	}
	return string(bytes)
}

// ValidateTimerInterval validates a whole-minute interval for a plan tier.
func ValidateTimerInterval(minutes float64, tier string) TimerIntervalValidation {
	if !isWholeNumber(minutes) || minutes <= 0 {
		return TimerIntervalValidation{Valid: false, Error: "Frequency must be a positive whole number of minutes"}
	}
	switch tier {
	case "pro":
		if minutes > maxCurrentTimerMinutes {
			return TimerIntervalValidation{Valid: false, Error: "Pro timers must be between 1 and 180 minutes"}
		}
		return TimerIntervalValidation{Valid: true}
	case "premium":
		if minutes < 5 || minutes > maxCurrentTimerMinutes || math.Mod(minutes, 5) != 0 {
			return TimerIntervalValidation{Valid: false, Error: "Premium timers must use 5-minute intervals from 5 to 180 minutes"}
		}
		return TimerIntervalValidation{Valid: true}
	case "free":
		fallthrough
	default:
		if !freeTimerIntervals[minutes] {
			return TimerIntervalValidation{Valid: false, Error: "Free timers must use 10, 20, 30, 40, 50, or 60 minutes"}
		}
		return TimerIntervalValidation{Valid: true}
	}
}

// ValidateTimerEditInterval validates an edited interval, defaulting to the
// timer's current interval when no requested value is supplied.
func ValidateTimerEditInterval(timer TimerFrequencyValue, requestedMinutes *float64, tier string) TimerEditIntervalValidation {
	minutes := GetTimerIntervalMinutes(timer)
	if requestedMinutes != nil {
		minutes = *requestedMinutes
	}
	return TimerEditIntervalValidation{
		TimerIntervalValidation: ValidateTimerInterval(minutes, tier),
		Minutes:                 minutes,
	}
}
