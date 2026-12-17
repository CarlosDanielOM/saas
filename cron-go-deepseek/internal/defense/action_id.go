package defense

import (
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/raids"
	"dimacron/internal/wire"
)

// DefenseActionID computes sha256(JSON.stringify([channelID, eventID, kind]))
// with the default kind "ban". It is deliberately native UTF-8: literal
// Unicode bytes are kept as-is and only JSON string escapes are emitted,
// matching JSON.stringify rather than Go's HTML-escaping JSON encoder.
func DefenseActionID(channelID, eventID string, kindArgs ...string) string {
	kind := "ban"
	if len(kindArgs) > 0 {
		kind = kindArgs[0]
	}
	return raids.RaidIdentity(channelID, eventID, kind)
}

// NewActionToken builds a random RFC 4122 version 4 UUID in the same textual
// shape as crypto.randomUUID(), preserving this package's error-returning API.
func NewActionToken() (string, error) {
	return wire.UUIDv4(), nil
}

// parseActionDate mirrors new Date(value).getTime() for the ISO timestamps
// stored by the TypeScript workers. Invalid values report ok=false.
func parseActionDate(value string) (int64, bool) {
	return doc.ParseJSDateMs(value)
}

func actionDate(ms int64) time.Time {
	return time.UnixMilli(ms).UTC()
}
