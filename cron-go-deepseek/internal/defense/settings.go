package defense

import (
	"math"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// RuntimeSettings is the normalized follow-defense settings document used by
// detection. It is also written back to the settings cache.
type RuntimeSettings struct {
	ChannelID              string   `json:"channelID"`
	Channel                string   `json:"channel"`
	Enabled                bool     `json:"enabled"`
	SilentModeEnabled      bool     `json:"silentModeEnabled"`
	ProtectionModeEnabled  bool     `json:"protectionModeEnabled"`
	AttackModeEnabled      bool     `json:"attackModeEnabled"`
	SilentThresholdX       int64    `json:"silentThresholdX"`
	SilentWindowYSeconds   int64    `json:"silentWindowYSeconds"`
	ProtectionThresholdB   int64    `json:"protectionThresholdB"`
	AttackThreshold        *int64   `json:"attackThreshold"`
	SilentDurationSeconds  int64    `json:"silentDurationSeconds"`
	BaselineFollowsPerHour *float64 `json:"baselineFollowsPerHour"`
	Language               string   `json:"language"`
	SettingsVersion        int64    `json:"settingsVersion"`
}

func defaultRuntimeSettings() RuntimeSettings {
	return RuntimeSettings{
		Enabled:               true,
		SilentModeEnabled:     true,
		ProtectionModeEnabled: true,
		AttackModeEnabled:     true,
		SilentThresholdX:      10,
		SilentWindowYSeconds:  5,
		ProtectionThresholdB:  100,
		AttackThreshold:       nil,
		SilentDurationSeconds: 60,
		Language:              "en",
		SettingsVersion:       1,
	}
}

// NormalizeSettings mirrors normalizeSettings(channelID, channel, settings).
// raw may be a bson.M/bson.D document from Mongo, a JSON-decoded map, or nil.
func NormalizeSettings(channelID, channel string, raw any) RuntimeSettings {
	document := asDocument(raw)
	settings := defaultRuntimeSettings()
	settings.ChannelID = channelID

	channelValue := rawStringField(document, "channel")
	if channelValue != "" {
		settings.Channel = channelValue
	} else if channel != "" {
		settings.Channel = channel
	}

	if value, ok := rawField(document, "enabled"); ok && value != nil {
		settings.Enabled = platform.JSTruthy(value)
	}
	if value, ok := rawField(document, "silentModeEnabled"); ok && value != nil {
		settings.SilentModeEnabled = platform.JSTruthy(value)
	}
	if value, ok := rawField(document, "protectionModeEnabled"); ok && value != nil {
		settings.ProtectionModeEnabled = platform.JSTruthy(value)
	}
	if value, ok := rawField(document, "attackModeEnabled"); ok && value != nil {
		settings.AttackModeEnabled = platform.JSTruthy(value)
	}
	if value, ok := rawField(document, "silentThresholdX"); ok {
		settings.SilentThresholdX = toPositiveInteger(value, 10)
	}
	if value, ok := rawField(document, "silentWindowYSeconds"); ok {
		settings.SilentWindowYSeconds = toPositiveInteger(value, 5)
	}
	if value, ok := rawField(document, "protectionThresholdB"); ok {
		settings.ProtectionThresholdB = toPositiveInteger(value, 100)
	}
	if value, ok := rawField(document, "attackThreshold"); ok && value != nil {
		threshold := toPositiveInteger(value, 500)
		settings.AttackThreshold = &threshold
	}
	if value, ok := rawField(document, "silentDurationSeconds"); ok {
		settings.SilentDurationSeconds = toPositiveInteger(value, 60)
	}
	if value, ok := rawField(document, "baselineFollowsPerHour"); ok && value != nil {
		if parsed, ok := jsNumber(value); ok && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			settings.BaselineFollowsPerHour = &parsed
		}
	}
	if value, ok := rawField(document, "language"); ok {
		if text, ok := value.(string); ok && text == "es" {
			settings.Language = "es"
		} else {
			settings.Language = "en"
		}
	}
	if value, ok := rawField(document, "settingsVersion"); ok {
		settings.SettingsVersion = toPositiveInteger(value, 1)
	}
	return settings
}

// IsDisabledInCachedSettings mirrors the small cached-settings check used by
// follow-event ingress: only a literal JSON false disables it.
func IsDisabledInCachedSettings(raw string) bool {
	if raw == "" {
		return false
	}
	value, ok := doc.ParseJSONAny(raw)
	if !ok {
		return false
	}
	document := asDocument(value)
	if document == nil {
		return false
	}
	enabled, ok := rawField(document, "enabled")
	if !ok {
		return false
	}
	disabled, ok := enabled.(bool)
	return ok && !disabled
}

func asDocument(raw any) map[string]any {
	if raw == nil {
		return nil
	}
	switch value := raw.(type) {
	case map[string]any:
		return value
	case bson.M:
		return map[string]any(value)
	case bson.D:
		out := make(map[string]any, len(value))
		for _, item := range value {
			out[item.Key] = item.Value
		}
		return out
	default:
		return nil
	}
}

func rawField(doc map[string]any, key string) (any, bool) {
	if doc == nil {
		return nil, false
	}
	value, ok := doc[key]
	return value, ok
}

func rawStringField(doc map[string]any, key string) string {
	value, ok := rawField(doc, key)
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// toPositiveInteger mirrors toPositiveInteger(value, fallback): Number(value),
// non-finite or below 1 falls back; otherwise Math.round with a minimum of 1.
func toPositiveInteger(value any, fallback int64) int64 {
	parsed, ok := jsNumber(value)
	if !ok || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 1 {
		return fallback
	}
	rounded := math.Floor(parsed + 0.5)
	if rounded < 1 {
		return 1
	}
	if rounded > float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(rounded)
}

func jsNumber(value any) (float64, bool) {
	return doc.JSNumber(value)
}
