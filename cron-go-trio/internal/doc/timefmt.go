package doc

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ISOTime is JavaScript Date.prototype.toISOString(): UTC with exactly
// three fractional digits (truncated, as Date keeps whole milliseconds).
// Years outside 0..9999 use the signed six-digit form.
func ISOTime(t time.Time) string {
	t = t.UTC()
	year := t.Year()
	var yearText string
	switch {
	case year >= 0 && year <= 9999:
		yearText = fmt.Sprintf("%04d", year)
	case year < 0:
		yearText = fmt.Sprintf("-%06d", -year)
	default:
		yearText = fmt.Sprintf("+%06d", year)
	}
	return fmt.Sprintf("%s-%02d-%02dT%02d:%02d:%02d.%03dZ", yearText, int(t.Month()), t.Day(),
		t.Hour(), t.Minute(), t.Second(), t.Nanosecond()/int(time.Millisecond))
}

// JSTime truncates t to the millisecond precision of a JavaScript Date and
// of a BSON date, in UTC.
func JSTime(t time.Time) time.Time {
	return t.UTC().Truncate(time.Millisecond)
}

// ParseISO parses the ISO 8601 forms JavaScript Date.parse accepts from
// toISOString and common producers: YYYY, YYYY-MM, YYYY-MM-DD (all UTC),
// and date-time forms with HH:mm, optional :ss and .fraction, and an
// optional Z or ±HH:mm offset (no offset means UTC here, a deliberate
// choice because cron hosts run in UTC). Signed six-digit years work.
// Fractions beyond milliseconds are truncated like Date.
func ParseISO(text string) (time.Time, bool) {
	s := text
	year, rest, ok := parseYear(s)
	if !ok {
		return time.Time{}, false
	}
	month, day := 1, 1
	if strings.HasPrefix(rest, "-") {
		if month, rest, ok = fixedDigits(rest[1:], 2); !ok {
			return time.Time{}, false
		}
		if strings.HasPrefix(rest, "-") {
			if day, rest, ok = fixedDigits(rest[1:], 2); !ok {
				return time.Time{}, false
			}
		}
	}
	hour, minute, second, nanos := 0, 0, 0, 0
	location := time.UTC
	if rest != "" {
		if rest[0] != 'T' && rest[0] != 't' {
			return time.Time{}, false
		}
		rest = rest[1:]
		if hour, rest, ok = fixedDigits(rest, 2); !ok || !strings.HasPrefix(rest, ":") {
			return time.Time{}, false
		}
		if minute, rest, ok = fixedDigits(rest[1:], 2); !ok {
			return time.Time{}, false
		}
		if strings.HasPrefix(rest, ":") {
			if second, rest, ok = fixedDigits(rest[1:], 2); !ok {
				return time.Time{}, false
			}
			if strings.HasPrefix(rest, ".") {
				end := 1
				for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
					end++
				}
				fraction := rest[1:end]
				if fraction == "" {
					return time.Time{}, false
				}
				if len(fraction) > 3 {
					fraction = fraction[:3]
				}
				for len(fraction) < 3 {
					fraction += "0"
				}
				millis, _ := strconv.Atoi(fraction)
				nanos = millis * int(time.Millisecond)
				rest = rest[end:]
			}
		}
		switch {
		case rest == "Z" || rest == "z":
			rest = ""
		case rest == "":
		case rest[0] == '+' || rest[0] == '-':
			sign := 1
			if rest[0] == '-' {
				sign = -1
			}
			var offsetHours, offsetMinutes int
			if offsetHours, rest, ok = fixedDigits(rest[1:], 2); !ok || !strings.HasPrefix(rest, ":") {
				return time.Time{}, false
			}
			if offsetMinutes, rest, ok = fixedDigits(rest[1:], 2); !ok || rest != "" || offsetHours > 23 || offsetMinutes > 59 {
				return time.Time{}, false
			}
			location = time.FixedZone("", sign*(offsetHours*3600+offsetMinutes*60))
		default:
			return time.Time{}, false
		}
		if rest != "" {
			return time.Time{}, false
		}
	}
	if month < 1 || month > 12 || day < 1 || day > daysIn(year, month) || hour > 24 || minute > 59 || second > 59 ||
		(hour == 24 && (minute != 0 || second != 0 || nanos != 0)) {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, hour, minute, second, nanos, location).UTC(), true
}

func parseYear(s string) (int, string, bool) {
	if s != "" && (s[0] == '+' || s[0] == '-') {
		year, rest, ok := fixedDigits(s[1:], 6)
		if !ok || (s[0] == '-' && year == 0) {
			return 0, "", false
		}
		if s[0] == '-' {
			year = -year
		}
		return year, rest, true
	}
	return fixedDigits(s, 4)
}

func fixedDigits(s string, width int) (int, string, bool) {
	if len(s) < width {
		return 0, "", false
	}
	value := 0
	for i := 0; i < width; i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, "", false
		}
		value = value*10 + int(s[i]-'0')
	}
	return value, s[width:], true
}

func daysIn(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
