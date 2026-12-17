package doc

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ParseJSDateMs parses an ISO timestamp string into Unix milliseconds using the
// same RFC3339/RFC3339Nano acceptance as the follow-defense and raid workers.
func ParseJSDateMs(value string) (int64, bool) {
	if value == "" {
		return 0, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

// OptionalTime extracts an optional BSON date value without distinguishing
// zero instants from present values. Missing, nil and non-date values yield nil.
func OptionalTime(raw map[string]any, key string) *time.Time {
	if raw == nil {
		return nil
	}
	value, ok := raw[key]
	if !ok || value == nil {
		return nil
	}
	switch typed := value.(type) {
	case time.Time:
		copied := typed
		return &copied
	case *time.Time:
		if typed == nil {
			return nil
		}
		copied := *typed
		return &copied
	case bson.DateTime:
		copied := typed.Time()
		return &copied
	default:
		return nil
	}
}

// SameTimeMillis reports whether two optional time pointers represent the same
// instant at millisecond precision, treating two nils as equal.
func SameTimeMillis(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.UnixMilli() == b.UnixMilli()
}
