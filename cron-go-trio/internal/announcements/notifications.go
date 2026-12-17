package announcements

import "dimacron/internal/doc"

// WatchStreakMessages are the localized built-in templates for watch_streak notices.
var WatchStreakMessages = map[string]string{
	"en": "$(user) has a streak of $(twitch.streak) days!",
	"es": "¡$(user) tiene una racha de $(twitch.streak) días!",
}

// ModiversaryMessages are the localized built-in templates for modiversary notices.
var ModiversaryMessages = map[string]string{
	"en": "Happy mod anniversary, $(user)! Thank you for $(twitch.modiversary) months of moderating!",
	"es": "¡Feliz aniversario de moderación, $(user)! ¡Gracias por tus $(twitch.modiversary) meses como moderador!",
}

// IsSupportedChatNotice reports whether noticeType is a chat notice announced
// by chat-announcements-v1.
func IsSupportedChatNotice(noticeType any) bool {
	s, ok := noticeType.(string)
	if !ok {
		return false
	}
	return s == "watch_streak" || s == "modiversary"
}

func normalizeLanguage(lang string) string {
	if lang == "es" {
		return "es"
	}
	return "en"
}

// ResolveWatchStreakMessage returns the channel-localized default when the
// stored message is blank or matches either built-in default.
func ResolveWatchStreakMessage(message, language string) string {
	lang := normalizeLanguage(language)
	if doc.TrimSpace(message) == "" || message == WatchStreakMessages["en"] || message == WatchStreakMessages["es"] {
		return WatchStreakMessages[lang]
	}
	return message
}

// ResolveChatNotificationMessage resolves the message template for a supported
// channel.chat.notification notice type, respecting per-notice switches.
func ResolveChatNotificationMessage(noticeType any, cfg *EventsubConfig, language string) string {
	if cfg == nil {
		return ""
	}
	lang := normalizeLanguage(language)
	s, ok := noticeType.(string)
	if !ok {
		return ""
	}
	if s == "watch_streak" {
		if cfg.WatchStreakEnabled != nil && !*cfg.WatchStreakEnabled {
			return ""
		}
		return ResolveWatchStreakMessage(cfg.Message, lang)
	}
	if s != "modiversary" || (cfg.ModiversaryEnabled != nil && !*cfg.ModiversaryEnabled) {
		return ""
	}
	msg := cfg.ModiversaryMessage
	if doc.TrimSpace(msg) == "" || msg == ModiversaryMessages["en"] || msg == ModiversaryMessages["es"] {
		return ModiversaryMessages[lang]
	}
	return msg
}

// accountHealthMessage selects the highest-priority localized account-health
// warning for a streamer, or "" when the account is healthy.
func accountHealthMessage(streamer *StreamerState, language string) string {
	if streamer == nil {
		return ""
	}
	lang := normalizeLanguage(language)
	if !streamer.Actived {
		if lang == "es" {
			return "Tu cuenta fue desactivada. Por favor reactiva tu cuenta en https://domdimabot.com para seguir usando el bot."
		}
		return "Your account got deactivated, please go ahead and reactivate your account on https://domdimabot.com to continue using the bot."
	}
	if !streamer.HasPermissions || !streamer.HasRefreshToken {
		if lang == "es" {
			return "Tu token ha expirado y el bot no tiene permisos para gestionar tu canal. Por favor vuelve a autenticarte en el dashboard en https://domdimabot.com."
		}
		return "Your token has expired and the bot does not have permissions to manage your channel, please reauthenticate on the dashboard at https://domdimabot.com."
	}
	if !streamer.UpToDatePermissions {
		if lang == "es" {
			return "Hay nuevas funciones que requieren nuevos permisos de acceso. Por favor vuelve a autenticarte para darles acceso en https://domdimabot.com."
		}
		return "There are new features that require new permission access, please reauthenticate to give access to them at https://domdimabot.com."
	}
	return ""
}
