package announcements

import (
	"fmt"
	"math"
	"regexp"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	// CanonicalBitsEventType is the modern Twitch EventSub Bits type.
	CanonicalBitsEventType = "channel.bits.use"

	MaxBitsRules   = 50
	MaxBitsAmount  = 1_000_000
	MaxRuleName    = 60
	MaxRuleMessage = 1000
)

// LegacyBitsEventTypes are older EventSub types superseded by channel.bits.use.
var LegacyBitsEventTypes = []string{"channel.cheer", "channel.bit.use"}

// BitsChatMode controls what the bot announces when a cheer matches a rule.
type BitsChatMode string

const (
	BitsChatDefault BitsChatMode = "default"
	BitsChatCustom  BitsChatMode = "custom"
	BitsChatSilent  BitsChatMode = "silent"
)

// BitsChatConfig is the chat action for a BitsRule.
type BitsChatConfig struct {
	Mode    BitsChatMode `bson:"mode" json:"mode"`
	Message string       `bson:"message" json:"message"`
}

// BitsRule mirrors dimabot/src/bits_rules/model.ts. Max == nil means "or more".
type BitsRule struct {
	ID      string         `bson:"id" json:"id"`
	Name    string         `bson:"name" json:"name"`
	Enabled bool           `bson:"enabled" json:"enabled"`
	Min     int64          `bson:"min" json:"min"`
	Max     *int64         `bson:"max" json:"max"`
	Chat    BitsChatConfig `bson:"chat" json:"chat"`
	Alert   bool           `bson:"alert" json:"alert"`
}

var validRuleIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// IsLegacyBitsEventType reports whether eventType is a legacy Bits EventSub type.
func IsLegacyBitsEventType(eventType string) bool {
	for _, legacy := range LegacyBitsEventTypes {
		if eventType == legacy {
			return true
		}
	}
	return false
}

// IsBitsEventType reports whether eventType is the canonical or a legacy Bits type.
func IsBitsEventType(eventType string) bool {
	return eventType == CanonicalBitsEventType || IsLegacyBitsEventType(eventType)
}

// GetEquivalentEventsubTypes returns all equivalent EventSub types for lookup.
func GetEquivalentEventsubTypes(eventType string) []string {
	if IsBitsEventType(eventType) {
		return []string{CanonicalBitsEventType, "channel.cheer", "channel.bit.use"}
	}
	return []string{eventType}
}

// GetBitsMessageText extracts the viewer message text from canonical
// ({text: "..."}) or legacy ("...") bits payloads.
func GetBitsMessageText(message any) string {
	if s, ok := message.(string); ok {
		return s
	}
	if m := doc.Map(message); m != nil {
		return doc.String(m, "text")
	}
	return ""
}

func ruleWidth(rule BitsRule) float64 {
	if rule.Max == nil {
		return math.Inf(1)
	}
	return float64(*rule.Max - rule.Min)
}

// CompareBitsRuleSpecificity orders the more specific rule first: narrowest
// range, then higher starting amount ("1000+" beats "100+"), then tie (0).
func CompareBitsRuleSpecificity(a, b BitsRule) int {
	wa, wb := ruleWidth(a), ruleWidth(b)
	if wa != wb {
		if wa < wb {
			return -1
		}
		return 1
	}
	if a.Min != b.Min {
		if a.Min > b.Min {
			return -1
		}
		return 1
	}
	return 0
}

const maxSafeInteger = float64((1 << 53) - 1)

// MatchBitsRule selects the single most specific enabled rule matching bits.
func MatchBitsRule(rules []BitsRule, bits float64) *BitsRule {
	if !doc.IsFinite(bits) || math.Trunc(bits) != bits || bits < 1 || bits > maxSafeInteger {
		return nil
	}
	amount := int64(bits)
	var best *BitsRule
	for i := range rules {
		rule := &rules[i]
		if !rule.Enabled || amount < rule.Min || (rule.Max != nil && amount > *rule.Max) {
			continue
		}
		if best == nil || CompareBitsRuleSpecificity(*rule, *best) < 0 {
			best = rule
		}
	}
	return best
}

// BitsChatMessage resolves the template for a non-anonymous cheer. An empty
// string means stay silent.
func BitsChatMessage(rules []BitsRule, defaultMessage string, bits float64) string {
	rule := MatchBitsRule(rules, bits)
	if rule == nil || rule.Chat.Mode == BitsChatDefault {
		return defaultMessage
	}
	if rule.Chat.Mode == BitsChatCustom {
		return rule.Chat.Message
	}
	return ""
}

func tierNumber(tier bson.M, snake, camel string) (float64, bool) {
	v, ok := tier[snake]
	if !ok || v == nil {
		v, ok = tier[camel]
	}
	if !ok || v == nil {
		return 0, false
	}
	if _, isNull := v.(bson.Null); isNull {
		return 0, false
	}
	n := doc.Number(v)
	if !doc.IsFinite(n) {
		return 0, false
	}
	return n, true
}

func jsRound(x float64) float64 {
	return math.Floor(x + 0.5)
}

// RulesFromLegacyTiers converts cheerTiers saved by the legacy editor into
// BitsRules, using native UTF-8 rune limits.
func RulesFromLegacyTiers(tiers []any) []BitsRule {
	if len(tiers) == 0 {
		return []BitsRule{}
	}
	out := make([]BitsRule, 0, min(len(tiers), MaxBitsRules))
	for index, raw := range tiers {
		if len(out) >= MaxBitsRules {
			break
		}
		tier := doc.Map(raw)
		if tier == nil {
			continue
		}
		minVal, okMin := tierNumber(tier, "min_amount", "minAmount")
		maxVal, okMax := tierNumber(tier, "max_amount", "maxAmount")
		if !okMin || !okMax {
			continue
		}
		low := int64(math.Min(MaxBitsAmount, math.Max(1, jsRound(minVal))))
		high := int64(math.Min(MaxBitsAmount, math.Max(float64(low), jsRound(maxVal))))

		id := doc.String(tier, "id")
		if !validRuleIDPattern.MatchString(id) {
			id = fmt.Sprintf("legacy-%d", index+1)
		}
		name := doc.LimitRunes(doc.TrimSpace(doc.String(tier, "name")), MaxRuleName)
		message := doc.LimitRunes(doc.String(tier, "message"), MaxRuleMessage)
		chat := BitsChatConfig{Mode: BitsChatSilent, Message: ""}
		if doc.TrimSpace(message) != "" {
			chat = BitsChatConfig{Mode: BitsChatCustom, Message: message}
		}
		maxCopy := high
		out = append(out, BitsRule{
			ID:      id,
			Name:    name,
			Enabled: true,
			Min:     low,
			Max:     &maxCopy,
			Chat:    chat,
			Alert:   true,
		})
	}
	return out
}

func decodeStoredBitsRules(rawRules []any) []BitsRule {
	if len(rawRules) == 0 {
		return []BitsRule{}
	}
	out := make([]BitsRule, 0, len(rawRules))
	for _, item := range rawRules {
		m := doc.Map(item)
		if m == nil {
			continue
		}
		rule := BitsRule{
			ID:      doc.String(m, "id"),
			Name:    doc.String(m, "name"),
			Enabled: doc.Bool(m, "enabled"),
			Min:     doc.Int(m, "min"),
			Alert:   doc.Bool(m, "alert"),
			Chat: BitsChatConfig{
				Mode:    BitsChatMode(doc.String(m, "chat", "mode")),
				Message: doc.String(m, "chat", "message"),
			},
		}
		if rawMax, ok := m["max"]; ok && rawMax != nil {
			if _, isNull := rawMax.(bson.Null); !isNull {
				n := doc.Number(rawMax)
				if doc.IsFinite(n) {
					v := int64(n)
					rule.Max = &v
				}
			}
		}
		out = append(out, rule)
	}
	return out
}

func cheerMessage(cfg *EventsubConfig, rawEvent bson.M, rules []BitsRule) string {
	bits := jsNumber(rawEvent, "bits")
	if doc.Truthy(rawEvent["is_anonymous"]) {
		if cfg.Message != "" {
			return cfg.Message
		}
		return fmt.Sprintf("Gracias por los %s bits Anonimo!", doc.FormatNumber(bits))
	}
	return BitsChatMessage(rules, cfg.Message, bits)
}
