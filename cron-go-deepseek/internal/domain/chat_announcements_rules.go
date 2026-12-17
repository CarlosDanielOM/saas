package domain

import (
	"math"
	"regexp"
	"strconv"

	"dimacron/internal/doc"
)

// Bits rule limits preserved from bits_rules/model.ts.
const (
	MaxBitsRules   = 50
	MaxBitsAmount  = 1_000_000
	MaxRuleName    = 60
	MaxRuleMessage = 1000
)

var chatBitsRuleIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ValidChatBitsRuleID reports whether value is a valid shared Bits rule ID.
func ValidChatBitsRuleID(value string) bool {
	return chatBitsRuleIDPattern.MatchString(value)
}

// RulesFromLegacyTiers ports rulesFromLegacyTiers from bits_rules/model.ts.
// Legacy tier messages are UTF-8 strings; the baseline's UTF-16 slice is
// intentionally ported as a rune limit so multibyte text is never split.
func RulesFromLegacyTiers(tiers any) []ChatBitsRule {
	items, ok := arrayValues(tiers)
	if !ok {
		return []ChatBitsRule{}
	}
	out := make([]ChatBitsRule, 0, len(items))
	for index, item := range items {
		if len(out) >= MaxBitsRules {
			break
		}
		tier, ok := plainRecord(item)
		if !ok {
			continue
		}
		minRaw := nullishField(tier, "min_amount", "minAmount")
		maxRaw := nullishField(tier, "max_amount", "maxAmount")
		min := chatNumber(minRaw)
		max := chatNumber(maxRaw)
		if !chatIsFinite(min) || !chatIsFinite(max) {
			continue
		}
		low := math.Min(float64(MaxBitsAmount), math.Max(1, chatRound(min)))
		high := math.Min(float64(MaxBitsAmount), math.Max(low, chatRound(max)))
		message := ""
		if rawMessage, exists := chatLookupRecord(tier, "message"); exists {
			if text, isString := rawMessage.(string); isString {
				message = doc.LimitRunes(text, MaxRuleMessage)
			}
		}
		id := "legacy-" + strconv.Itoa(index+1)
		if rawID, exists := chatLookupRecord(tier, "id"); exists {
			if text, isString := rawID.(string); isString && ValidChatBitsRuleID(text) {
				id = text
			}
		}
		name := ""
		if rawName, exists := chatLookupRecord(tier, "name"); exists {
			if text, isString := rawName.(string); isString {
				name = doc.LimitRunes(chatTrim(text), MaxRuleName)
			}
		}
		chat := ChatBitsChat{Mode: "silent", Message: ""}
		if chatTrim(message) != "" {
			chat = ChatBitsChat{Mode: "custom", Message: message}
		}
		lowInt := chatInt64FromNumber(low)
		highInt := chatInt64FromNumber(high)
		out = append(out, ChatBitsRule{
			ID:      id,
			Name:    name,
			Enabled: true,
			Min:     lowInt,
			Max:     &highInt,
			Chat:    chat,
			Alert:   true,
		})
	}
	return out
}

func nullishField(document map[string]any, primary, secondary string) any {
	if value := doc.Get(document, primary); value != nil {
		return value
	}
	if value := doc.Get(document, secondary); value != nil {
		return value
	}
	return nil
}

// CompareBitsRuleSpecificity returns a negative value when a is more specific
// than b: narrower range first, then the higher starting amount.
func CompareBitsRuleSpecificity(a, b ChatBitsRule) float64 {
	width := func(rule ChatBitsRule) float64 {
		if rule.Max == nil {
			return math.Inf(1)
		}
		return float64(*rule.Max - rule.Min)
	}
	aWidth := width(a)
	bWidth := width(b)
	if aWidth == bWidth {
		return float64(b.Min - a.Min)
	}
	return aWidth - bWidth
}

// MatchBitsRule returns the most specific enabled rule matching bits, or nil.
// Non-numeric, fractional, non-safe or non-positive values do not match,
// matching matchBitsRule's typeof/Number.isSafeInteger guards.
func MatchBitsRule(rules []ChatBitsRule, bits any) *ChatBitsRule {
	number, ok := numericFloat64(bits)
	if !ok {
		return nil
	}
	if !chatIsSafeInteger(number) || number < 1 {
		return nil
	}
	var best *ChatBitsRule
	for index := range rules {
		rule := &rules[index]
		if !rule.Enabled || number < float64(rule.Min) {
			continue
		}
		if rule.Max != nil && number > float64(*rule.Max) {
			continue
		}
		if best == nil || CompareBitsRuleSpecificity(*rule, *best) < 0 {
			best = rule
		}
	}
	return best
}

// BitsChatMessage ports bitsChatMessage: default-mode rules fall back to the
// configured default message, custom rules return their line, and silent
// rules suppress the announcement.
func BitsChatMessage(rules []ChatBitsRule, defaultMessage string, bits any) string {
	rule := MatchBitsRule(rules, bits)
	if rule == nil || rule.Chat.Mode == "default" {
		if defaultMessage == "" {
			return ""
		}
		return defaultMessage
	}
	if rule.Chat.Mode == "custom" {
		return rule.Chat.Message
	}
	return ""
}

// GetBitsMessageText ports getBitsMessageText: canonical bits events carry
// message.text while legacy channel.cheer uses a string.
func GetBitsMessageText(message any) string {
	if text, ok := message.(string); ok {
		return text
	}
	text, ok := doc.Get(message, "text").(string)
	if !ok {
		return ""
	}
	return text
}

// ChatCheerMessage builds the announcement line for a bits event. Anonymous
// cheers use the configured message or the Spanish anonymous default, matching
// cheerMessage.
func ChatCheerMessage(config ChatEventsubConfig, rawEvent map[string]any, rules []ChatBitsRule) string {
	if isTruthy(rawEvent["is_anonymous"]) {
		if config.Message != "" {
			return config.Message
		}
		amount := chatJSNumberString(chatNumber(rawEvent["bits"]))
		return "Gracias por los " + amount + " bits Anonimo!"
	}
	return BitsChatMessage(rules, config.Message, chatNumber(rawEvent["bits"]))
}
