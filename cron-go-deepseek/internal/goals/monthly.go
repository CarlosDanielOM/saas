package goals

import (
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode/utf8"
)

// GoalMonth is one calendar month in a goal's IANA time zone (milliseconds).
type GoalMonth struct {
	Key      string `json:"key"`
	StartsAt int64  `json:"startsAt"`
	EndsAt   int64  `json:"endsAt"`
}

var goalMonthKeyPattern = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

// GoalTimeZone validates an IANA time zone name (no offsets or surrounding spaces).
func GoalTimeZone(value any) (string, error) {
	name, ok := value.(string)
	if !ok || !utf8.ValidString(name) || trimJS(name) == "" || name != trimJS(name) || strings.HasPrefix(name, "+") || strings.HasPrefix(name, "-") {
		return "", goalError("invalid", "Choose an IANA time zone")
	}
	if name == "Local" {
		return "", goalError("invalid", "Choose an IANA time zone")
	}
	if _, err := time.LoadLocation(name); err != nil {
		return "", goalError("invalid", "Choose an IANA time zone")
	}
	return name, nil
}

func loadGoalLocation(timeZone string) (*time.Location, error) {
	validated, err := GoalTimeZone(timeZone)
	if err != nil {
		return nil, err
	}
	location, err := time.LoadLocation(validated)
	if err != nil {
		return nil, goalError("invalid", "Choose an IANA time zone")
	}
	return location, nil
}

func localGoalMonthIndex(atMs int64, location *time.Location) int64 {
	local := time.UnixMilli(atMs).In(location)
	return int64(local.Year()*12 + int(local.Month()) - 1)
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

func floorMod(a, b int64) int64 {
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		r += b
	}
	return r
}

func startOfGoalMonthIndex(index int64, location *time.Location) int64 {
	year := floorDiv(index, 12)
	month := floorMod(index, 12)
	nominal := time.Date(int(year), time.Month(month+1), 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	lo := nominal - 48*3600_000
	hi := nominal + 48*3600_000
	for lo < hi {
		middle := lo + (hi-lo)/2
		if localGoalMonthIndex(middle, location) < index {
			lo = middle + 1
		} else {
			hi = middle
		}
	}
	return lo
}

func goalMonthForKeyWithLocation(key string, location *time.Location) GoalMonth {
	year := int64(key[0]-'0')*1000 + int64(key[1]-'0')*100 + int64(key[2]-'0')*10 + int64(key[3]-'0')
	month := int64(key[5]-'0')*10 + int64(key[6]-'0')
	index := year*12 + month - 1
	return GoalMonth{
		Key:      key,
		StartsAt: startOfGoalMonthIndex(index, location),
		EndsAt:   startOfGoalMonthIndex(index+1, location),
	}
}

// GoalMonthForKey returns the month boundaries for a YYYY-MM key in timeZone.
func GoalMonthForKey(key, timeZone string) (GoalMonth, error) {
	if !goalMonthKeyPattern.MatchString(key) {
		return GoalMonth{}, goalError("invalid", "Invalid goal month")
	}
	location, err := loadGoalLocation(timeZone)
	if err != nil {
		return GoalMonth{}, err
	}
	return goalMonthForKeyWithLocation(key, location), nil
}

// GoalMonthAt returns the calendar month containing atMs in timeZone.
func GoalMonthAt(atMs int64, timeZone string) (GoalMonth, error) {
	location, err := loadGoalLocation(timeZone)
	if err != nil {
		return GoalMonth{}, err
	}
	index := localGoalMonthIndex(atMs, location)
	year := floorDiv(index, 12)
	month := floorMod(index, 12) + 1
	key := formatGoalMonthKey(year, month)
	return goalMonthForKeyWithLocation(key, location), nil
}

func formatGoalMonthKey(year, month int64) string {
	var buffer [4]byte
	buffer[0] = byte('0' + (year/1000)%10)
	buffer[1] = byte('0' + (year/100)%10)
	buffer[2] = byte('0' + (year/10)%10)
	buffer[3] = byte('0' + year%10)
	return string(buffer[:]) + "-" + string([]byte{byte('0' + month/10), byte('0' + month%10)})
}

// NextGoalMonth returns the month after key.
func NextGoalMonth(key, timeZone string) (GoalMonth, error) {
	period, err := GoalMonthForKey(key, timeZone)
	if err != nil {
		return GoalMonth{}, err
	}
	return GoalMonthAt(period.EndsAt, timeZone)
}
