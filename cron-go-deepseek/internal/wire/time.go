package wire

import "time"

// FormatISO formats an instant like Date.prototype.toISOString in the common
// four-digit-year UTC range, with millisecond precision truncated rather than
// rounded.
func FormatISO(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}
