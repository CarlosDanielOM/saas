package eventsub

var eventsubConfigKeys = []string{
	"enabled",
	"message",
	"endMessage",
	"endEnabled",
	"minViewers",
	"temporalBanMessage",
	"clipEnabled",
	"delay",
	"cheerTiers",
	"todayFollows",
}

var bitsConfigKeys = []string{
	"enabled",
	"message",
	"endMessage",
	"endEnabled",
	"clipEnabled",
	"minViewers",
	"delay",
	"cheerTiers",
}

// EventsubConfigFromDoc mirrors eventsubConfig(eventsub): it copies the
// configuration fields present on the document, omitting fields not stored on
// it. A missing document returns an empty map.
func EventsubConfigFromDoc(document map[string]any) map[string]any {
	out := make(map[string]any)
	if document == nil {
		return out
	}
	for _, key := range eventsubConfigKeys {
		if value, ok := document[key]; ok {
			out[key] = value
		}
	}
	return out
}

// ConfigurationScore ranks duplicate local subscriptions; the highest score
// is kept. Exact arithmetic mirrors configurationScore in
// utils/eventsub_reconciliation.ts.
func ConfigurationScore(document map[string]any) int {
	if document == nil {
		document = map[string]any{}
	}
	score := 0
	if value, ok := document["enabled"]; ok {
		if flag, isBool := value.(bool); isBool && !flag {
			score += 10
		}
	}
	if jsTruthy(document["message"]) {
		score += 4
	}
	if jsTruthy(document["endMessage"]) {
		score += 2
	}
	if flag, ok := document["endEnabled"].(bool); ok && flag {
		score += 2
	}
	if flag, ok := document["clipEnabled"].(bool); ok && flag {
		score += 2
	}
	if jsTruthy(document["temporalBanMessage"]) {
		score += 1
	}
	if length, ok := arrayLength(document["cheerTiers"]); ok && length > 0 {
		score += 3
	}
	if value, ok := document["delay"]; ok && jsTruthy(value) && !equalsNumber(value, 0) {
		score++
	}
	minViewers := document["minViewers"]
	if !jsTruthy(minViewers) {
		minViewers = 2
	}
	if !equalsNumber(minViewers, 2) {
		score++
	}
	if flag, ok := document["todayFollows"].(bool); ok && flag {
		score++
	}
	return score
}

func equalsNumber(value any, expected float64) bool {
	if number, ok := numberValue(value); ok {
		return number == expected
	}
	return false
}

func bitIsCustomValue(key string, value any) bool {
	switch key {
	case "enabled":
		flag, ok := value.(bool)
		return ok && !flag
	case "message", "endMessage":
		text, ok := value.(string)
		return ok && jsTrim(text) != ""
	case "endEnabled", "clipEnabled":
		flag, ok := value.(bool)
		return ok && flag
	case "minViewers":
		number, ok := numberValue(value)
		return ok && isFiniteNumber(number) && number != 2
	case "delay":
		number, ok := numberValue(value)
		return ok && isFiniteNumber(number) && number != 0
	case "cheerTiers":
		length, ok := arrayLength(value)
		return ok && length > 0
	default:
		return false
	}
}

// BuildBitsEventsubConfig merges custom bits configuration from a canonical
// subscription and legacy subscriptions, preserving the exact resolution order
// from utils/eventsub_bits_config.ts.
func BuildBitsEventsubConfig(canonical map[string]any, legacy []map[string]any) map[string]any {
	out := make(map[string]any)
	for _, key := range bitsConfigKeys {
		if value, defined := resolveBitsConfigValue(canonical, legacy, key); defined {
			out[key] = value
		}
	}
	return out
}

func resolveBitsConfigValue(canonical map[string]any, legacy []map[string]any, key string) (any, bool) {
	canonicalValue, canonicalPresent := lookupField(canonical, key)
	canonicalCustom := canonicalPresent && bitIsCustomValue(key, canonicalValue)

	var legacyCustom any
	legacyCustomFound := false
	for _, item := range legacy {
		value, present := lookupField(item, key)
		if present && bitIsCustomValue(key, value) {
			legacyCustom = value
			legacyCustomFound = true
			break
		}
	}

	var legacyValue any
	legacyValueFound := false
	for _, item := range legacy {
		value, present := lookupField(item, key)
		if present {
			legacyValue = value
			legacyValueFound = true
			break
		}
	}

	if canonicalCustom {
		return canonicalValue, true
	}
	if legacyCustomFound {
		return legacyCustom, true
	}
	// canonicalValue ?? legacyValue: only undefined is omitted; null passes
	// through when the right-hand side is also nullish.
	if canonicalPresent && canonicalValue != nil {
		return canonicalValue, true
	}
	if legacyValueFound && legacyValue != nil {
		return legacyValue, true
	}
	if canonicalPresent {
		if legacyValueFound {
			return legacyValue, true
		}
		return nil, false
	}
	if legacyValueFound {
		return legacyValue, true
	}
	return nil, false
}

func lookupField(document map[string]any, key string) (any, bool) {
	if document == nil {
		return nil, false
	}
	value, ok := document[key]
	return value, ok
}
