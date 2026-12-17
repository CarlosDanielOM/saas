// Package roles ports the reusable temporary-role operations used by the
// temporary-roles cron worker: Twitch VIP/moderator removal, the moderator
// cache invalidation that follows a removal, cached live status, chat
// announcements, and the pending-announcement queue.
package roles

import (
	"time"

	"dimacron/internal/wire"
)

// isoTimestamp formats one instant like JavaScript's Date#toISOString:
// UTC, millisecond precision and a literal Z suffix.
func isoTimestamp(at time.Time) string {
	return wire.FormatISO(at)
}

// marshalJSONNoEscape mirrors JSON.stringify without escaping HTML characters
// or appending a newline.
func marshalJSONNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

// jsTrim trims the whitespace JavaScript's String#trim removes.
func jsTrim(value string) string {
	return wire.TrimSpace(value)
}
