package domain

// WatchStreakMessages preserves chat_notification_defaults.ts exactly.
var WatchStreakMessages = map[string]string{
	"en": "$(user) has a streak of $(twitch.streak) days!",
	"es": "¡$(user) tiene una racha de $(twitch.streak) días!",
}

// ModiversaryMessages preserves chat_notification_defaults.ts exactly.
var ModiversaryMessages = map[string]string{
	"en": "Happy mod anniversary, $(user)! Thank you for $(twitch.modiversary) months of moderating!",
	"es": "¡Feliz aniversario de moderación, $(user)! ¡Gracias por tus $(twitch.modiversary) meses como moderador!",
}

// IsSupportedChatNotice reports whether notice_type is one of the two notices
// this consumer announces.
func IsSupportedChatNotice(noticeType any) bool {
	value, ok := noticeType.(string)
	return ok && (value == "watch_streak" || value == "modiversary")
}

func chatLanguage(language string) string {
	if language == "es" {
		return "es"
	}
	return "en"
}

// ResolveWatchStreakMessage ports resolveWatchStreakMessage: empty values and
// either built-in default follow the channel language.
func ResolveWatchStreakMessage(message, language string) string {
	lang := chatLanguage(language)
	if chatTrim(message) == "" || message == WatchStreakMessages["en"] || message == WatchStreakMessages["es"] {
		return WatchStreakMessages[lang]
	}
	return message
}

// ResolveChatNotificationMessage ports resolveChatNotificationMessage.
func ResolveChatNotificationMessage(noticeType any, config ChatEventsubConfig, language string) string {
	notice, _ := noticeType.(string)
	if notice == "watch_streak" {
		if config.WatchStreakEnabled != nil && !*config.WatchStreakEnabled {
			return ""
		}
		return ResolveWatchStreakMessage(config.Message, language)
	}
	if notice != "modiversary" {
		return ""
	}
	if config.ModiversaryEnabled != nil && !*config.ModiversaryEnabled {
		return ""
	}
	lang := chatLanguage(language)
	message := config.ModiversaryMessage
	if chatTrim(message) == "" || message == ModiversaryMessages["en"] || message == ModiversaryMessages["es"] {
		return ModiversaryMessages[lang]
	}
	return message
}

// IsForeignSharedChatEvent reports whether a chat message or notification is
// a shared-chat copy whose source broadcaster differs from the receiver.
func IsForeignSharedChatEvent(eventType string, rawEvent map[string]any, receiverID string) bool {
	if eventType != "channel.chat.message" && eventType != "channel.chat.notification" {
		return false
	}
	if rawEvent == nil {
		return false
	}
	source, ok := rawEvent["source_broadcaster_user_id"].(string)
	return ok && source != "" && source != receiverID
}

func defaultChatEventsubConfig(originalType string) ChatEventsubConfig {
	tiers := []any{}
	return ChatEventsubConfig{
		Enabled:       true,
		Message:       "",
		Type:          originalType,
		CheerTiers:    tiers,
		HasCheerTiers: true,
		TodayFollows:  false,
		Document: map[string]any{
			"enabled":      true,
			"message":      "",
			"type":         originalType,
			"cheerTiers":   tiers,
			"todayFollows": false,
		},
	}
}

func chatEventsubDocument(config ChatEventsubConfig) map[string]any {
	if config.Document != nil {
		return config.Document
	}
	tiers := config.CheerTiers
	if !config.HasCheerTiers && tiers == nil {
		tiers = []any{}
	}
	document := map[string]any{
		"enabled":      config.Enabled,
		"message":      config.Message,
		"type":         config.Type,
		"cheerTiers":   tiers,
		"todayFollows": config.TodayFollows,
	}
	if config.ID != "" {
		document["_id"] = config.ID
	}
	if config.WatchStreakEnabled != nil {
		document["watchStreakEnabled"] = *config.WatchStreakEnabled
	}
	if config.ModiversaryMessage != "" {
		document["modiversaryMessage"] = config.ModiversaryMessage
	}
	if config.ModiversaryEnabled != nil {
		document["modiversaryEnabled"] = *config.ModiversaryEnabled
	}
	return document
}
