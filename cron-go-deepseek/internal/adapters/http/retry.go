package httpx

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ParseRetryAfter parses an HTTP Retry-After header value as either
// non-negative delta-seconds (seconds, optionally fractional, matching the
// existing TS Number() handling) or an HTTP date. It returns the delay from now
// and true when the value is valid; an HTTP date in the past yields 0, true.
func ParseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
			return 0, false
		}
		const maxSeconds = float64(math.MaxInt64) / float64(time.Second)
		if seconds > maxSeconds {
			return time.Duration(math.MaxInt64), true
		}
		return time.Duration(seconds * float64(time.Second)), true
	}
	date, ok := parseRetryHTTPDate(value)
	if !ok {
		return 0, false
	}
	delay := date.Sub(now)
	if delay < 0 {
		delay = 0
	}
	return delay, true
}

// RetryAfterFromHeader reads Retry-After from an http.Header.
func RetryAfterFromHeader(header http.Header, now time.Time) (time.Duration, bool) {
	if header == nil {
		return 0, false
	}
	return ParseRetryAfter(header.Get("Retry-After"), now)
}

// RetryAfter reads Retry-After from a response. It returns 0, false for a nil
// response, a missing header or an unparseable value.
func RetryAfter(resp *http.Response, now time.Time) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	return RetryAfterFromHeader(resp.Header, now)
}

func parseRetryHTTPDate(value string) (time.Time, bool) {
	if parsed, err := http.ParseTime(value); err == nil {
		return parsed, true
	}
	// http.ParseTime covers the three HTTP-date formats required by RFC 9110.
	// Accept RFC 3339 and numeric-zone RFC 1123 as Node's Date.parse did.
	for _, layout := range []string{time.RFC3339, time.RFC1123Z} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}
