package activationreminder

import (
	"strings"
	"time"
)

const isoMillisLayout = "2006-01-02T15:04:05.000Z"

// delayToNextUTCMidnight mirrors getDelayToNextUtcMidnight: setUTCHours(24)
// always schedules the following UTC day, so exactly midnight waits 24 hours.
func delayToNextUTCMidnight(now time.Time) time.Duration {
	utc := now.UTC()
	next := time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC)
	delay := next.Sub(utc)
	if delay < 0 {
		return 0
	}
	return delay
}

// isoMillis formats a timestamp like JavaScript Date.prototype.toISOString.
func isoMillis(t time.Time) string {
	return t.UTC().Format(isoMillisLayout)
}

// encodeURIComponent matches the JavaScript function for the characters that
// can appear in JWTs and retains UTF-8 bytes for multibyte input.
func encodeURIComponent(value string) string {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')' {
			out.WriteByte(c)
			continue
		}
		const hex = "0123456789ABCDEF"
		out.WriteByte('%')
		out.WriteByte(hex[c>>4])
		out.WriteByte(hex[c&0x0f])
	}
	return out.String()
}
