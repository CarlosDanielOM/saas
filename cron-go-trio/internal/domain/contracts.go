package domain

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const maxSafe = 9007199254740991
const maxJSON = 256 * 1024

func doc(v any) bson.M                    { m, _ := v.(bson.M); return m }
func array(v any) bson.A                  { a, _ := v.(bson.A); return a }
func str(v any) string                    { s, _ := v.(string); return s }
func has(m bson.M, k string) bool         { _, ok := m[k]; return ok }
func oneOf(v any, options ...string) bool { return slices.Contains(options, str(v)) }
func text(v any) bool {
	s := str(v)
	return s != "" && strings.TrimSpace(s) == s && utf8.ValidString(s)
}
func texts(m bson.M, fields ...string) bool {
	for _, k := range fields {
		if !text(m[k]) {
			return false
		}
	}
	return true
}
func optional(m bson.M, check func(any) bool, fields ...string) bool {
	for _, k := range fields {
		if v, ok := m[k]; ok && !check(v) {
			return false
		}
	}
	return true
}
func boolean(v any) bool { _, ok := v.(bool); return ok }
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, !math.IsInf(x, 0) && !math.IsNaN(x)
	}
	return 0, false
}
func validCount(n float64, min int) bool {
	return n >= float64(min) && n <= maxSafe && math.Trunc(n) == n
}
func count(v any) bool    { n, ok := number(v); return ok && validCount(n, 0) }
func positive(v any) bool { n, ok := number(v); return ok && validCount(n, 1) }

var stamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

func date(v any) bool {
	s := str(v)
	if !stamp.MatchString(s) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}
func nullableDate(v any) bool { return v == nil || date(v) }

// Count JSON punctuation and escaping without building a second serialized
// payload. The depth limit also bounds recursion on cyclic in-memory inputs.
func quotedSize(s string) int {
	if len(s) > maxJSON || !utf8.ValidString(s) {
		return maxJSON + 1
	}
	n := len(s) + 2
	for i := range len(s) {
		switch c := s[i]; c {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			n++
		default:
			if c < 32 {
				n += 5
			}
		}
	}
	return n
}

// numberSize is the length of a number as encoding/json writes it.
func numberSize(n float64) int {
	var buf [32]byte
	if abs := math.Abs(n); abs != 0 && abs < 1e-6 {
		b := strconv.AppendFloat(buf[:0], n, 'e', -1, 64)
		if k := len(b); k >= 4 && b[k-4] == 'e' && b[k-3] == '-' && b[k-2] == '0' {
			return k - 1 // e-09 is written as e-9
		}
		return len(b)
	}
	return len(strconv.AppendFloat(buf[:0], n, 'f', -1, 64))
}
func checkJSON(v any, depth int, remaining *int) bool {
	if depth > 32 || *remaining < 0 {
		return false
	}
	switch x := v.(type) {
	case nil, bool:
		*remaining -= 5
	case string:
		*remaining -= quotedSize(x)
	case bson.M:
		*remaining -= 2
		for k, value := range x {
			if k == "__proto__" || k == "prototype" || k == "constructor" {
				return false
			}
			*remaining -= quotedSize(k) + 2
			if !checkJSON(value, depth+1, remaining) {
				return false
			}
		}
	case bson.A:
		*remaining -= 2
		for _, value := range x {
			*remaining -= 1
			if !checkJSON(value, depth+1, remaining) {
				return false
			}
		}
	default:
		n, ok := number(v)
		if !ok || math.Abs(n) > maxSafe {
			return false
		}
		*remaining -= numberSize(n)
	}
	return *remaining >= 0
}

var itemKey = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)

// Validate applies the retained (not producer-ingest) contract.
func Validate(e Event) error {
	if e.invalid != "" {
		return invalid(e.invalid)
	}
	if !text(e.EventKey) || !text(e.Source) || !text(e.SourceEventID) || !text(e.Type) || !oneOf(e.Topic, "channel", "activity", "telemetry", "domain") || !positive(e.SchemaVersion) {
		return invalid("invalid identity, topic or schema")
	}
	if (e.Topic == "channel" || e.ChannelID != "") && !text(e.ChannelID) || e.StreamID != "" && !text(e.StreamID) {
		return invalid("channelID or streamID")
	}
	if e.OwnerUserID != "" {
		if _, err := bson.ObjectIDFromHex(e.OwnerUserID); err != nil {
			return invalid("ownerUserId")
		}
	}
	s := e.Subject
	if s != nil && (!texts(s, "provider", "id") || !oneOf(s["kind"], "streaming-account", "integration-account", "customer", "resource")) {
		return invalid("subject")
	}
	if e.Topic != "channel" && s == nil && e.OwnerUserID == "" {
		return invalid("requires a subject or owner identity")
	}
	if e.OccurredAt.IsZero() || e.JournaledAt.IsZero() || e.ExpiresAt.IsZero() {
		return invalid("missing timestamps")
	}
	budget := maxJSON
	if e.Payload == nil || !checkJSON(bson.M{"payload": e.Payload, "metadata": e.Metadata}, 0, &budget) {
		return invalid("payload or metadata violates JSON contract")
	}
	switch e.Source {
	case "goals-custom":
		n, ok := number(e.Payload["quantity"])
		if e.Type != "goal.item.added" || e.Topic != "domain" || e.SchemaVersion != 1 || !text(e.ChannelID) || s["provider"] != "goals-custom" || s["kind"] != "streaming-account" || s["id"] != e.ChannelID || !itemKey.MatchString(str(e.Payload["itemKey"])) || len(e.Payload) != 2 || !ok || !validCount(n, 1) || n > 1e9 {
			return invalid("invalid goals-custom event")
		}
	case "twitch-eventsub", "twitch-eventsub-test", "polar-webhook":
		original := str(e.Metadata["originalEventType"])
		if e.SchemaVersion != 1 || !text(original) {
			return invalid("schemaVersion or originalEventType")
		}
		if e.Source == "polar-webhook" {
			return validatePolar(e, original)
		}
		return validateTwitch(e, original)
	}
	return nil
}
