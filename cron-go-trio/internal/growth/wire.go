// Package growth implements the private growth engine's cron producers and delivery roles.
package growth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type M = bson.M

func validID(s string, size int) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= size && doc.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Empty strings represent absent optional fields. All present parts are nonempty.
func mac(key, domain string, parts ...string) string {
	h := hmac.New(sha256.New, []byte(key))
	for _, p := range append([]string{"dima-growth/v1/" + domain}, parts...) {
		if p == "" {
			h.Write([]byte{0})
			continue
		}
		var head [5]byte
		head[0] = 1
		binary.BigEndian.PutUint32(head[1:], uint32(len(p)))
		h.Write(head[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func vetoKey(ref string) string {
	sum := sha256.Sum256([]byte("growth-queue/v1/" + ref))
	return hex.EncodeToString(sum[:])
}

func iso(t time.Time) string { return doc.ISOTime(t) }

func text(v any) string {
	s, _ := v.(string)
	if doc.TrimSpace(s) == "" {
		return ""
	}
	return s
}

func number(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	case float64:
		return n
	case float32:
		return float64(n)
	}
	return math.NaN()
}

func in(s, options string) bool {
	for option := range strings.FieldsSeq(options) {
		if option == s {
			return true
		}
	}
	return false
}

func lowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, ch := range s {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

// The stored JSON is also the conflict check. Preserve the source's field order.
type shape struct{ required, optional string }

var shapes = map[string]shape{
	"feature_configured": {"creator_ref platform channel_ref module", ""},
	"module_used":        {"platform channel_ref scope module", "creator_ref stream_ref count plan_at_use command_kind tts_characters voice_tier input_origin measured_by credits_spent overlay_seconds action reason initiator outcome"},
	"module_metric":      {"platform channel_ref scope module metric value", "creator_ref stream_ref"},
	"stream_ended":       {"platform channel_ref stream_ref scope stream_seconds", "creator_ref"},
	"stream_observed":    {"platform creator_ref channel_ref stream_ref bot_state", "plan_at_use"},
	"subscription_paid":  {"creator_ref plan subscription_ref cadence", "amount_cents period_end"},
	"subscription_state": {"creator_ref plan subscription_ref status cadence", "period_end amount_cents"},
	"pack_paid":          {"creator_ref plan", "amount_cents credits"},
	"usage":              {"creator_ref plan feature credits", "cost_nanos"},
	"grant":              {"creator_ref plan credits kind", ""},
	"debit":              {"creator_ref plan credits", ""},
}
var enums = map[string]string{
	"platform": "twitch kick", "scope": "authorized ecosystem",
	"module":    "commands timers overlays triggers tts moderation alerts ai rewards sounds widgets analytics goals roulettes pets clips games",
	"bot_state": "enabled disabled unknown", "plan_at_use": "free premium pro", "command_kind": "custom built_in",
	"input_origin": "twitch kick creator_template dashboard unknown", "measured_by": "provider cdom", "voice_tier": "standard quality ai",
	"action": "ban timeout message_deleted attack_mitigated", "reason": "follow_bot spam ads self_promotion profanity insults scam raid rule other", "initiator": "automatic manual", "outcome": "applied",
	"plan": "free premium pro unknown", "cadence": "monthly yearly", "status": "trialing active past_due canceling ended", "feature": "tts ai moderation clips other", "kind": "pack plan other",
}
var metrics = map[string]string{
	"commands": "created enabled", "timers": "active", "overlays": "connected component active_seconds", "triggers": "activated actions",
	"tts": "credits characters", "ai": "requests credits tokens", "pets": "sessions interactions active_seconds", "alerts": "delivered",
}
var moduleFields = map[string]string{
	"command_kind": "commands", "tts_characters": "tts", "voice_tier": "tts", "input_origin": "tts", "measured_by": "tts", "credits_spent": "tts",
	"overlay_seconds": "overlays", "action": "moderation", "reason": "moderation", "initiator": "moderation", "outcome": "moderation",
}
var bounds = map[string]float64{
	"value": 1e9, "count": 1e6, "tts_characters": 1e6, "credits_spent": 9999999, "overlay_seconds": 86400, "stream_seconds": 604800,
	"amount_cents": 1e9, "credits": 1e12, "cost_nanos": 1e14,
}
var stamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`)
var invalidEvent = errors.New("invalid growth event")

func validField(e M, k string, v any) bool {
	s := text(v)
	if limit := bounds[k]; limit > 0 {
		n := number(v)
		return math.Trunc(n) == n && n <= limit && (n >= 1 || n == 0 && (k == "cost_nanos" || k == "credits" && e["type"] == "usage"))
	}
	switch k {
	case "type":
		return true
	case "event_id":
		return lowerHex(s, 32)
	case "creator_ref", "channel_ref", "stream_ref", "subscription_ref":
		return lowerHex(s, 64)
	case "occurred_at", "period_end":
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil && stamp.MatchString(s)
	case "metric":
		return in(s, metrics[text(e["module"])])
	case "plan":
		if strings.HasPrefix(text(e["type"]), "subscription_") {
			return in(s, "premium pro")
		}
	case "plan_at_use":
		if e["creator_ref"] == nil {
			return false
		}
	case "measured_by":
		if e["tts_characters"] == nil {
			return false
		}
	case "input_origin":
		if in(s, "twitch kick") && s != e["platform"] {
			return false
		}
	}
	return in(s, enums[k])
}

func serialize(e M) (string, error) {
	spec, ok := shapes[text(e["type"])]
	if !ok {
		return "", invalidEvent
	}
	ordered := make(bson.D, 0, len(e))
	moderation := 0
	for i, names := range []string{"event_id occurred_at type " + spec.required, spec.optional} {
		for k := range strings.FieldsSeq(names) {
			v, exists := e[k]
			if !exists && i == 1 {
				continue
			}
			if !exists || !validField(e, k, v) {
				return "", invalidEvent
			}
			if module := moduleFields[k]; module != "" {
				if module != e["module"] {
					return "", invalidEvent
				}
				if module == "moderation" {
					moderation++
				}
			}
			ordered = append(ordered, bson.E{Key: k, Value: v})
		}
	}
	if len(e) != len(ordered) || moderation != 0 && (moderation != 4 || e["count"] != nil && number(e["count"]) != 1) {
		return "", invalidEvent
	}
	body, err := doc.MarshalString(ordered)
	if err != nil || len(body) > 2048 {
		return "", invalidEvent
	}
	return body, nil
}
