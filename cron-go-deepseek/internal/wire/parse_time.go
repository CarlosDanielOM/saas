package wire

import (
	"time"
	"unicode/utf8"
)

// ParseJSTimeMs parses an ISO-8601 timestamp string using the five layouts
// accepted by the baseline Date.parse regexes, returning Unix milliseconds.
// Empty or invalid UTF-8 input is rejected, matching the shared goals and
// interactions timestamp parser.
func ParseJSTimeMs(value string) (int64, bool) {
	if value == "" || !utf8.ValidString(value) {
		return 0, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02T15:04Z07:00",
	}
	for _, layout := range layouts {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}
