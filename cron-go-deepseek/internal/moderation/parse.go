package moderation

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func parseStringList(value any) []string {
	items := doc.Array(value)
	if items == nil {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := anyString(item); ok {
			out = append(out, text)
		}
	}
	return out
}

func parseMatches(value any) []ModerationMatch {
	items := doc.Array(value)
	if items == nil {
		return nil
	}
	out := make([]ModerationMatch, 0, len(items))
	for _, item := range items {
		object := doc.Map(item)
		if object == nil {
			continue
		}
		out = append(out, ModerationMatch{
			MatcherID: doc.String(object, "matcherID"),
			Text:      doc.String(object, "text"),
			Start:     int(doc.Int(object, "start")),
			End:       int(doc.Int(object, "end")),
		})
	}
	return out
}

func parseContextMessages(value any) []ModerationContextMessage {
	items := doc.Array(value)
	if items == nil {
		return nil
	}
	out := make([]ModerationContextMessage, 0, len(items))
	for _, item := range items {
		object := doc.Map(item)
		if object == nil {
			continue
		}
		message := ModerationContextMessage{
			MessageID: doc.String(object, "messageID"),
			Username:  doc.String(object, "username"),
			Message:   doc.String(object, "message"),
			Timestamp: doc.Int(object, "timestamp"),
		}
		if rawFlag, exists := object["isBroadcaster"]; exists {
			if flag, ok := rawFlag.(bool); ok {
				message.IsBroadcaster = BoolPtr(flag)
			}
		}
		out = append(out, message)
	}
	return out
}

func parsePatterns(value any) []ModerationPattern {
	items := doc.Array(value)
	if items == nil {
		return nil
	}
	out := make([]ModerationPattern, 0, len(items))
	for _, item := range items {
		object := doc.Map(item)
		if object == nil {
			continue
		}
		out = append(out, ModerationPattern{
			ID:         doc.String(object, "id"),
			Source:     doc.String(object, "source"),
			Boundary:   doc.String(object, "boundary"),
			IgnoreCase: doc.Bool(object, "ignoreCase"),
		})
	}
	return out
}

func ParseSemanticPolicyMap(raw bson.M) SemanticPolicy {
	threshold := DefaultSpamThreshold
	policy := SemanticPolicy{
		Enabled:          doc.Bool(raw, "enabled"),
		Policy:           doc.String(raw, "policy"),
		Examples:         []SemanticExample{},
		OnUncertain:      doc.String(raw, "onUncertain"),
		ThresholdPercent: &threshold,
	}
	if value, exists := raw["thresholdPercent"]; exists && value != nil {
		if number, ok := finiteNumber(value); ok {
			policy.ThresholdPercent = FloatPtr(number)
		}
	}
	if value, exists := raw["categories"]; exists && value != nil {
		items := doc.Array(value)
		if items != nil {
			categories := make([]SpamCategory, 0, len(items))
			for _, item := range items {
				if text, ok := anyString(item); ok {
					categories = append(categories, SpamCategory(text))
				}
			}
			policy.Categories = &categories
		}
	}
	policy.BroadcasterInvitation = doc.Bool(raw, "broadcasterInvitation")
	policy.BroadcasterLogin = doc.String(raw, "broadcasterLogin")
	if examples := doc.Array(raw, "examples"); examples != nil {
		list := make([]SemanticExample, 0, len(examples))
		for _, item := range examples {
			object := doc.Map(item)
			if object == nil {
				continue
			}
			list = append(list, SemanticExample{
				Message: doc.String(object, "message"),
				Label:   doc.String(object, "label"),
			})
		}
		policy.Examples = list
	}
	return policy
}

// ParseGeneratedVariation decodes one stored generated variation.
func ParseGeneratedVariation(raw any) (GeneratedVariation, bool) {
	object := doc.Map(raw)
	if object == nil {
		return GeneratedVariation{}, false
	}
	patternObject := doc.Map(object, "pattern")
	pattern := ModerationPattern{}
	if patternObject != nil {
		pattern = ModerationPattern{
			ID:         doc.String(patternObject, "id"),
			Source:     doc.String(patternObject, "source"),
			Boundary:   doc.String(patternObject, "boundary"),
			IgnoreCase: doc.Bool(patternObject, "ignoreCase"),
		}
	}
	spellings := []string{}
	if list := parseStringList(doc.Get(object, "spellings")); list != nil {
		spellings = list
	}
	return GeneratedVariation{
		Term:          doc.String(object, "term"),
		Spellings:     spellings,
		Pattern:       pattern,
		Version:       doc.String(object, "version"),
		AllowSpaces:   doc.Bool(object, "allowSpaces"),
		SymbolVersion: doc.String(object, "symbolVersion"),
	}, true
}

func ParseVariationsMap(raw bson.M) ModerationVariations {
	variations := ModerationVariations{
		Mode:    VariationMode(doc.String(raw, "mode")),
		Entries: []GeneratedVariation{},
	}
	if entries := doc.Array(raw, "entries"); entries != nil {
		list := make([]GeneratedVariation, 0, len(entries))
		for _, item := range entries {
			if entry, ok := ParseGeneratedVariation(item); ok {
				list = append(list, entry)
			}
		}
		variations.Entries = list
	}
	if overrides := doc.Array(raw, "overrides"); overrides != nil {
		list := make([]VariationOverride, 0, len(overrides))
		for _, item := range overrides {
			object := doc.Map(item)
			if object == nil {
				continue
			}
			list = append(list, VariationOverride{
				Term:   doc.String(object, "term"),
				Source: doc.String(object, "source"),
			})
		}
		variations.Overrides = list
	}
	if rawAllow, exists := raw["allowSpaces"]; exists {
		if flag, ok := rawAllow.(bool); ok {
			variations.AllowSpaces = BoolPtr(flag)
		}
	}
	return variations
}

func ParseRuleMap(raw bson.M) ModerationRule {
	rule := ModerationRule{
		ID:                doc.String(raw, "id"),
		Type:              doc.String(raw, "type"),
		Enabled:           doc.Bool(raw, "enabled"),
		Reason:            doc.String(raw, "reason"),
		ExemptUserLevel:   doc.Int(raw, "exemptUserLevel"),
		CapsThresholdMode: doc.String(raw, "capsThresholdMode"),
		MinCapsCount:      doc.Int(raw, "minCapsCount"),
		MaxCapsPercentage: doc.Int(raw, "maxCapsPercentage"),
		MinMessageLength:  doc.Int(raw, "minMessageLength"),
		MaxEmoteCount:     doc.Int(raw, "maxEmoteCount"),
	}
	if expression, exists := raw["exemptExpression"]; exists {
		rule.ExemptExpression = expression
	}
	parseStep := func(key string) OffenseStep {
		object := doc.Map(raw, key)
		if object == nil {
			return OffenseStep{}
		}
		return OffenseStep{
			Action:         doc.String(object, "action"),
			TimeoutSeconds: doc.Int(object, "timeoutSeconds"),
		}
	}
	rule.FirstOffense = parseStep("firstOffense")
	rule.SecondOffense = parseStep("secondOffense")
	rule.ThirdOffense = parseStep("thirdOffense")
	if domains := parseStringList(doc.Get(raw, "allowlistDomains")); domains != nil {
		rule.AllowlistDomains = domains
	}
	if terms := parseStringList(doc.Get(raw, "terms")); terms != nil {
		rule.Terms = terms
	}
	if patterns := doc.Get(raw, "patterns"); patterns != nil {
		rule.Patterns = parsePatterns(patterns)
	}
	if semantic := doc.Map(raw, "semantic"); semantic != nil {
		parsed := ParseSemanticPolicyMap(semantic)
		rule.Semantic = &parsed
	}
	if variations := doc.Map(raw, "variations"); variations != nil {
		parsed := ParseVariationsMap(variations)
		rule.Variations = &parsed
	}
	return rule
}

func ParseSpamProtectionMap(raw bson.M) *SpamProtection {
	if raw == nil {
		return nil
	}
	protection := &SpamProtection{
		Enabled:           true,
		ReviewAllMessages: doc.Bool(raw, "reviewAllMessages"),
	}
	if value, exists := raw["enabled"]; exists {
		if flag, ok := value.(bool); ok {
			protection.Enabled = flag
		}
	}
	if value, exists := raw["categories"]; exists && value != nil {
		if items := doc.Array(value); items != nil {
			categories := make([]SpamCategory, 0, len(items))
			for _, item := range items {
				if text, ok := anyString(item); ok {
					categories = append(categories, SpamCategory(text))
				}
			}
			protection.Categories = categories
		}
	}
	if value, exists := raw["thresholdPercent"]; exists && value != nil {
		if number, ok := finiteNumber(value); ok {
			protection.ThresholdPercent = FloatPtr(number)
		}
	}
	if value, exists := raw["exemptTags"]; exists && value != nil {
		if items := doc.Array(value); items != nil {
			tags := make([]SpamTag, 0, len(items))
			for _, item := range items {
				if text, ok := anyString(item); ok {
					tags = append(tags, SpamTag(text))
				}
			}
			protection.ExemptTags = tags
		}
	}
	return protection
}

// SettingsFromDoc decodes channel moderation settings.
func SettingsFromDoc(raw bson.M) *ChannelModerationSettings {
	if raw == nil {
		return nil
	}
	settings := &ChannelModerationSettings{
		ChannelID:            doc.String(raw, "channelID"),
		Channel:              doc.String(raw, "channel"),
		Enabled:              doc.Bool(raw, "enabled"),
		OffenseWindowSeconds: doc.Int(raw, "offenseWindowSeconds"),
		Rules:                []ModerationRule{},
		SettingsVersion:      doc.Int(raw, "settingsVersion"),
		CreatedAt:            doc.Time(raw, "createdAt"),
		UpdatedAt:            doc.Time(raw, "updatedAt"),
	}
	if protection := ParseSpamProtectionMap(doc.Map(raw, "spamProtection")); protection != nil {
		settings.SpamProtection = protection
	}
	if rules := doc.Array(raw, "rules"); rules != nil {
		list := make([]ModerationRule, 0, len(rules))
		for _, item := range rules {
			object := doc.Map(item)
			if object == nil {
				continue
			}
			list = append(list, ParseRuleMap(object))
		}
		settings.Rules = list
	}
	return settings
}

// OwnerFromDoc decodes the owner projection for a channel.
func OwnerFromDoc(raw bson.M) *Owner {
	if raw == nil {
		return nil
	}
	owner := &Owner{
		PlanTier:          doc.String(raw, "plan_tier"),
		PolarSHCustomerID: doc.String(raw, "polar_sh_customer_id"),
		Accounts:          []OwnerAccount{},
	}
	if accounts := doc.Array(raw, "accounts"); accounts != nil {
		for _, item := range accounts {
			object := doc.Map(item)
			if object == nil {
				continue
			}
			owner.Accounts = append(owner.Accounts, OwnerAccount{
				Type: doc.String(object, "type"),
				ID:   doc.String(object, "id"),
				Name: doc.String(object, "name"),
			})
		}
	}
	return owner
}

// PlanRecordFromDoc decodes the plan projection read behind the fence.
func PlanRecordFromDoc(raw bson.M) *PlanRecord {
	if raw == nil {
		return nil
	}
	return &PlanRecord{
		PlanTier:          doc.String(raw, "plan_tier"),
		PolarSHCustomerID: doc.String(raw, "polar_sh_customer_id"),
		PolarPlanEventAt:  doc.Time(raw, "polar_plan_event_at"),
		PolarPlanEventKey: doc.String(raw, "polar_plan_event_key"),
	}
}

// VariationJobFromDoc decodes one variation job document.
func VariationJobFromDoc(raw bson.M) *VariationJob {
	if raw == nil {
		return nil
	}
	job := &VariationJob{
		ID:             doc.String(raw, "_id"),
		ChannelID:      doc.String(raw, "channelID"),
		Terms:          parseStringList(doc.Get(raw, "terms")),
		State:          doc.String(raw, "state"),
		Entries:        []GeneratedVariation{},
		Error:          doc.String(raw, "error"),
		Attempts:       doc.Int(raw, "attempts"),
		CreatedAt:      doc.Time(raw, "createdAt"),
		Deadline:       doc.Time(raw, "deadline"),
		ExpiresAt:      doc.Time(raw, "expiresAt"),
		Model:          doc.String(raw, "model"),
		Version:        doc.String(raw, "version"),
		CreditsCharged: doc.Int(raw, "creditsCharged"),
	}
	if job.Terms == nil {
		job.Terms = []string{}
	}
	if entries := doc.Array(raw, "entries"); entries != nil {
		list := make([]GeneratedVariation, 0, len(entries))
		for _, item := range entries {
			if entry, ok := ParseGeneratedVariation(item); ok {
				list = append(list, entry)
			}
		}
		job.Entries = list
	}
	if usage := doc.Array(raw, "providerUsage"); usage != nil {
		job.ProviderUsage = append([]any{}, usage...)
	} else {
		job.ProviderUsage = []any{}
	}
	return job
}

// DecisionFromDoc decodes the stored moderation decision.
func DecisionFromDoc(raw bson.M) *ModerationDecision {
	if raw == nil {
		return nil
	}
	decision := &ModerationDecision{
		ID:                    doc.String(raw, "_id"),
		ChannelID:             doc.String(raw, "channelID"),
		UserID:                doc.String(raw, "userID"),
		Username:              doc.String(raw, "username"),
		MessageID:             doc.String(raw, "messageID"),
		MessageText:           doc.String(raw, "messageText"),
		RuleID:                doc.String(raw, "ruleID"),
		SettingsVersion:       doc.Int(raw, "settingsVersion"),
		Mode:                  doc.String(raw, "mode"),
		ReviewSource:          doc.String(raw, "reviewSource"),
		State:                 doc.String(raw, "state"),
		Verdict:               doc.String(raw, "verdict"),
		Status:                doc.String(raw, "status"),
		Model:                 doc.String(raw, "model"),
		Provider:              doc.String(raw, "provider"),
		DecisionPolicyVersion: doc.String(raw, "decisionPolicyVersion"),
		ProviderRequestID:     doc.String(raw, "providerRequestID"),
		InputTokens:           doc.Int(raw, "inputTokens"),
		Cost:                  doc.Float(raw, "cost"),
		LatencyMS:             doc.Int(raw, "latencyMs"),
		Deadline:              doc.Time(raw, "deadline"),
		CreatedAt:             doc.Time(raw, "createdAt"),
		ExpiresAt:             doc.Time(raw, "expiresAt"),
	}
	if value, exists := raw["userLogin"]; exists {
		if text, ok := anyString(value); ok {
			decision.UserLogin = text
			decision.UserLoginPresent = true
		}
	}
	if value, exists := raw["settingsVersion"]; !exists {
		decision.SettingsVersion = -1
	} else if _, numeric := numberValue(value); !numeric {
		decision.SettingsVersion = -1
	}
	if ordinal, exists := raw["messageOrdinal"]; exists {
		if number, ok := safeInteger(ordinal); ok {
			decision.MessageOrdinal = &number
		}
	}
	if rule := doc.Map(raw, "rule"); rule != nil {
		decision.Rule = ParseRuleMap(rule)
	}
	decision.Matches = parseMatches(doc.Get(raw, "matches"))
	decision.Context = parseContextMessages(doc.Get(raw, "context"))
	if scores := doc.Map(raw, "scores"); scores != nil {
		decision.Scores = make(map[string]any, len(scores))
		for key, value := range scores {
			decision.Scores[key] = value
		}
	}
	if charge := doc.Map(raw, "charge"); charge != nil {
		decision.Charge.Status = doc.String(charge, "status")
		if credits, ok := numberValue(doc.Get(charge, "credits")); ok {
			decision.Charge.Credits = int64(credits)
		}
		if value, exists := charge["billableCostUSD"]; exists && value != nil {
			if number, ok := finiteNumber(value); ok {
				decision.Charge.BillableCostUSD = FloatPtr(number)
			}
		}
		decision.Charge.PricingVersion = doc.String(charge, "pricingVersion")
		if value, exists := charge["usdPerMillionInputTokens"]; exists && value != nil {
			if number, ok := finiteNumber(value); ok {
				decision.Charge.USDPerMillionInput = FloatPtr(number)
			}
		}
		decision.Charge.ExternalID = doc.String(charge, "externalID")
		decision.Charge.CustomerID = doc.String(charge, "customerID")
	}
	if consequence := doc.Map(raw, "consequence"); consequence != nil {
		decision.Consequence.Status = doc.String(consequence, "status")
		decision.Consequence.Action = doc.String(consequence, "action")
		if value, exists := consequence["offenseNumber"]; exists && value != nil {
			if number, ok := safeInteger(value); ok {
				decision.Consequence.OffenseNumber = &number
			}
		}
		if value, exists := consequence["success"]; exists {
			if flag, ok := value.(bool); ok {
				decision.Consequence.Success = BoolPtr(flag)
			}
		}
		if value, exists := consequence["errorMessage"]; exists {
			if value == nil {
				decision.Consequence.ErrorMessage = nil
			} else if text, ok := anyString(value); ok {
				decision.Consequence.ErrorMessage = &text
			}
		}
	}
	return decision
}

// TimeFromMillis converts a JS millisecond timestamp to UTC time.
func TimeFromMillis(ms int64) time.Time {
	return time.UnixMilli(ms).UTC()
}
