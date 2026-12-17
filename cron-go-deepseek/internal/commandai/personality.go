package commandai

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const oldStockSpanishPersonality = "You are a friendly Twitch chat moderator who speaks in Spanish by default but can adapt to other languages. You have a good sense of humor and can be playful with chat users."

var stockPersonalityNamePattern = regexp.MustCompile(`^You are a friendly and playful Twitch chat moderator for ([a-zA-Z0-9_]{1,25}(?: channel)?)\. `)

func moderatorText(channel, instruction string) string {
	return "You are a friendly and playful Twitch chat moderator for " + channel + ". " + instruction + " You have a good sense of humor and enjoy interacting with chat users. You maintain a fun and engaging atmosphere while still being able to moderate when necessary."
}

func defaultPersonalityText(channel, language string) string {
	if channel == "" {
		channel = "this channel"
	}
	instruction := "Reply in the language of the viewer’s current message unless they explicitly request another language."
	switch language {
	case "en":
		instruction = "Reply in English by default, even if earlier chat messages or your previous replies are in another language. Switch languages only when the viewer explicitly asks."
	case "es":
		instruction = "Reply in Spanish by default, even if earlier chat messages or your previous replies are in another language. Switch languages only when the viewer explicitly asks."
	}
	return moderatorText(channel, instruction)
}

func isStockPersonality(text string) bool {
	if text == oldStockSpanishPersonality {
		return true
	}
	match := stockPersonalityNamePattern.FindStringSubmatch(text)
	if len(match) < 2 {
		return false
	}
	name := match[1]
	return text == moderatorText(name, "You speak in Spanish by default but can adapt to other languages.") ||
		text == defaultPersonalityText(name, "") ||
		text == defaultPersonalityText(name, "en") ||
		text == defaultPersonalityText(name, "es")
}

func localizePersonalityText(text, channel, language string) string {
	if isStockPersonality(text) {
		return defaultPersonalityText(channel, language)
	}
	return text
}

func personalityLanguageValue(value any) string {
	if text, ok := value.(string); ok && (text == "en" || text == "es") {
		return text
	}
	return ""
}

func needsOwnerLanguage(doc map[string]any) bool {
	if doc == nil {
		return false
	}
	if personalityLanguageValue(doc["language"]) != "" {
		return false
	}
	if isStockPersonality(stringField(doc, "personality")) {
		return true
	}
	for _, raw := range toArray(doc["profiles"]) {
		profile := toMap(raw)
		if profile != nil && isStockPersonality(stringField(profile, "personality")) {
			return true
		}
	}
	return false
}

func localizeDefaultPersonality(doc map[string]any, ownerLanguage string) map[string]any {
	if doc == nil {
		return nil
	}
	language := personalityLanguageValue(doc["language"])
	if language == "" {
		language = ownerLanguage
	}
	if language != "en" && language != "es" {
		language = ""
	}
	channel := stringField(doc, "channel")
	localized := defaultPersonalityText(channel, language)

	view := make(map[string]any, len(doc))
	for key, value := range doc {
		view[key] = value
	}
	if isStockPersonality(stringField(doc, "personality")) {
		view["personality"] = localized
	}
	if profilesRaw, exists := doc["profiles"]; exists && profilesRaw != nil {
		if profiles := toArray(profilesRaw); profiles != nil {
			updated := make([]any, len(profiles))
			for i, raw := range profiles {
				profile := toMap(raw)
				if profile == nil {
					updated[i] = raw
					continue
				}
				copyProfile := make(map[string]any, len(profile))
				for key, value := range profile {
					copyProfile[key] = value
				}
				if isStockPersonality(stringField(profile, "personality")) {
					copyProfile["personality"] = localized
				}
				updated[i] = copyProfile
			}
			view["profiles"] = updated
		}
	}
	return view
}

func defaultVoiceProfile() map[string]any {
	return map[string]any{
		"tone":         "friendly and playful",
		"cadence":      "short and dynamic",
		"style":        "chat-native and expressive",
		"catchphrases": []any{},
	}
}

func defaultLearningConfig() map[string]any {
	return map[string]any{
		"enabled":                             true,
		"autoConfirmEnabled":                  true,
		"autoConfirmThreshold":                0.82,
		"minMessageLength":                    12,
		"maxPendingMemories":                  250,
		"maxConfirmedMemories":                2000,
		"postStreamSummaryEnabled":            true,
		"weeklyMaintenanceEnabled":            true,
		"monthlyMaintenanceEnabled":           true,
		"autoApplyCreates":                    true,
		"autoApplyEdits":                      true,
		"autoApplyArchives":                   true,
		"autoApplyPermanentDeletes":           true,
		"summaryMinDurationMinutes":           20,
		"summaryMinChatMessages":              30,
		"createMinConfidence":                 0.72,
		"editMinConfidence":                   0.74,
		"archiveMinConfidence":                0.8,
		"deleteMinConfidence":                 0.88,
		"maxActionsPerRun":                    20,
		"maxDeletesPerRun":                    5,
		"minMemoryAgeDaysForDelete":           30,
		"minUnusedDaysForDelete":              21,
		"semanticChatHistoryEnabled":          true,
		"semanticChatHistoryLimit":            nil,
		"semanticChatHistoryPrimaryMinScore":  0.75,
		"semanticChatHistoryFallbackMinScore": 0.69,
	}
}

func defaultMemoryPolicy() map[string]any {
	return map[string]any{
		"prioritizeRecentChat":        true,
		"allowSensitiveMemories":      false,
		"allowUserPreferenceMemories": true,
		"allowRunningJokes":           true,
	}
}

func defaultKnownUsers(now time.Time) []any {
	return []any{
		map[string]any{
			"username":        "cdom201",
			"description":     "Creator, Owner and Developer of you, bot",
			"relationship":    "professional",
			"lastInteraction": now,
		},
	}
}

func defaultProfileRecord(profileID, personality string, now time.Time) map[string]any {
	return map[string]any{
		"profileID":        profileID,
		"name":             "Default Personality",
		"personality":      personality,
		"personaMode":      "original",
		"personaReference": "",
		"tonePreset":       "balanced",
		"voiceProfile":     defaultVoiceProfile(),
		"createdAt":        now,
		"updatedAt":        now,
	}
}

func buildNewPersonalityDocument(channelID, channel string, contextWindow int, language string, now time.Time) map[string]any {
	profileID := bson.NewObjectID().Hex()
	personality := defaultPersonalityText(channel, language)
	return map[string]any{
		"channelID":              channelID,
		"channel":                channel,
		"enabled":                true,
		"streamSummariesEnabled": true,
		"recommendationsEnabled": true,
		"profiles":               []any{defaultProfileRecord(profileID, personality, now)},
		"activeProfileId":        profileID,
		"personality":            personality,
		"personaMode":            "original",
		"personaReference":       "",
		"tonePreset":             "balanced",
		"language":               nil,
		"voiceProfile":           defaultVoiceProfile(),
		"learningConfig":         defaultLearningConfig(),
		"memoryPolicy":           defaultMemoryPolicy(),
		"rules":                  []any{"Be respectful and friendly with users"},
		"knownUsers":             defaultKnownUsers(now),
		"contextWindow":          contextWindow,
		"createdAt":              now,
		"updatedAt":              now,
	}
}

func getDefaultPersonality(channelID, channel, language string, now time.Time) map[string]any {
	return map[string]any{
		"_id":                    nil,
		"channelID":              channelID,
		"channel":                channel,
		"enabled":                true,
		"streamSummariesEnabled": true,
		"recommendationsEnabled": true,
		"profiles":               []any{},
		"activeProfileId":        "",
		"personality":            defaultPersonalityText(channel, language),
		"personaMode":            "original",
		"personaReference":       "",
		"tonePreset":             "balanced",
		"language":               nil,
		"voiceProfile":           defaultVoiceProfile(),
		"learningConfig":         defaultLearningConfig(),
		"memoryPolicy":           defaultMemoryPolicy(),
		"rules":                  []any{"Be respectful and friendly with users"},
		"knownUsers":             defaultKnownUsers(now),
		"contextWindow":          3,
		"createdAt":              now,
		"updatedAt":              now,
	}
}

func getOwnerLanguageAt(ctx context.Context, deps *Deps, channelID string) string {
	if deps == nil || deps.Personalities == nil {
		return ""
	}
	language, err := deps.Personalities.OwnerLanguage(ctx, channelID)
	if err != nil {
		return ""
	}
	return language
}

func getChannelPersonality(ctx context.Context, deps *Deps, channelID string, streamer *Streamer) (map[string]any, error) {
	if deps == nil || deps.Cache == nil {
		return nil, errCacheUnavailable
	}
	key := "twitch:" + channelID + ":chatbot:personality"
	cached, found, err := deps.Cache.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if found && cached != "" {
		if err := json.Unmarshal([]byte(cached), &document); err != nil {
			return nil, err
		}
	}
	if document == nil {
		stored, findErr := deps.Personalities.Find(ctx, channelID)
		if findErr != nil {
			return nil, findErr
		}
		if stored != nil {
			document = stored
			encoded, encodeErr := marshalJSONNoEscape(document)
			if encodeErr != nil {
				return nil, encodeErr
			}
			if setErr := deps.Cache.Set(ctx, key, string(encoded), PersonalityTTL); setErr != nil {
				return nil, setErr
			}
		}
	}
	if document != nil {
		ownerLanguage := ""
		if needsOwnerLanguage(document) {
			ownerLanguage = getOwnerLanguageAt(ctx, deps, channelID)
		}
		return localizeDefaultPersonality(document, ownerLanguage), nil
	}

	channel := "Unknown"
	if streamer != nil && streamer.Name != "" {
		channel = streamer.Name
	}
	language := getOwnerLanguageAt(ctx, deps, channelID)
	contextWindow := 7
	planTier := "free"
	if streamer != nil {
		if streamer.PlanTier == "pro" {
			contextWindow = 35
			planTier = "pro"
		} else if streamer.PlanTier == "premium" {
			contextWindow = 15
			planTier = "premium"
		} else if streamer.PlanTier != "" {
			planTier = streamer.PlanTier
		}
	}
	now := deps.rawClock().Now()
	newDocument := buildNewPersonalityDocument(channelID, channel, contextWindow, language, now)
	created, createErr := deps.Personalities.Create(ctx, newDocument)
	if createErr != nil {
		return nil, createErr
	}
	if created == nil {
		return getDefaultPersonality(channelID, channel, language, now), nil
	}
	encoded, encodeErr := marshalJSONNoEscape(created)
	if encodeErr != nil {
		return nil, encodeErr
	}
	if setErr := deps.Cache.Set(ctx, key, string(encoded), PersonalityTTL); setErr != nil {
		return nil, setErr
	}
	deps.debug(ctx, "", "[AI Harness] Created default channel personality", map[string]any{
		"message":       "[AI Harness] Created default channel personality",
		"channelID":     channelID,
		"channel":       channel,
		"planTier":      planTier,
		"contextWindow": contextWindow,
	}, platform.LogDestinationBoth, channelID)
	return localizeDefaultPersonality(created, language), nil
}

var errCacheUnavailable = cacheUnavailableError("commandai: cache client is not configured")

type cacheUnavailableError string

func (e cacheUnavailableError) Error() string { return string(e) }

func personalityLearningConfigValue(document map[string]any, key string) (any, bool) {
	config := doc.Map(document, "learningConfig")
	if config == nil {
		return nil, false
	}
	value, exists := config[key]
	if !exists || value == nil {
		return nil, false
	}
	return value, true
}

func personalityBoolValue(document map[string]any, section, key string, fallback bool) bool {
	container := doc.Map(document, section)
	if container == nil {
		return fallback
	}
	value, exists := container[key]
	if !exists || value == nil {
		return fallback
	}
	return jsTruthy(value)
}

func personalityNumberValue(document map[string]any, section, key string, fallback float64) float64 {
	container := doc.Map(document, section)
	if container == nil {
		return fallback
	}
	value, exists := container[key]
	if !exists || value == nil {
		return fallback
	}
	number := jsNumber(value)
	if number != number {
		return fallback
	}
	return number
}

func trimmedLower(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
