package defense

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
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
	doc := asDocument(raw)
	settings := defaultRuntimeSettings()
	settings.ChannelID = channelID

	channelValue := rawStringField(doc, "channel")
	if channelValue != "" {
		settings.Channel = channelValue
	} else if channel != "" {
		settings.Channel = channel
	}

	if value, ok := rawField(doc, "enabled"); ok && value != nil {
		settings.Enabled = jsTruthy(value)
	}
	if value, ok := rawField(doc, "silentModeEnabled"); ok && value != nil {
		settings.SilentModeEnabled = jsTruthy(value)
	}
	if value, ok := rawField(doc, "protectionModeEnabled"); ok && value != nil {
		settings.ProtectionModeEnabled = jsTruthy(value)
	}
	if value, ok := rawField(doc, "attackModeEnabled"); ok && value != nil {
		settings.AttackModeEnabled = jsTruthy(value)
	}
	if value, ok := rawField(doc, "silentThresholdX"); ok {
		settings.SilentThresholdX = toPositiveInteger(value, 10)
	}
	if value, ok := rawField(doc, "silentWindowYSeconds"); ok {
		settings.SilentWindowYSeconds = toPositiveInteger(value, 5)
	}
	if value, ok := rawField(doc, "protectionThresholdB"); ok {
		settings.ProtectionThresholdB = toPositiveInteger(value, 100)
	}
	if value, ok := rawField(doc, "attackThreshold"); ok && value != nil {
		threshold := toPositiveInteger(value, 500)
		settings.AttackThreshold = &threshold
	}
	if value, ok := rawField(doc, "silentDurationSeconds"); ok {
		settings.SilentDurationSeconds = toPositiveInteger(value, 60)
	}
	if value, ok := rawField(doc, "baselineFollowsPerHour"); ok && value != nil {
		if parsed, ok := jsNumber(value); ok && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			settings.BaselineFollowsPerHour = &parsed
		}
	}
	if value, ok := rawField(doc, "language"); ok {
		if text, ok := value.(string); ok && text == "es" {
			settings.Language = "es"
		} else {
			settings.Language = "en"
		}
	}
	if value, ok := rawField(doc, "settingsVersion"); ok {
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
	value, ok := parseJSONAny(raw)
	if !ok {
		return false
	}
	doc := asDocument(value)
	if doc == nil {
		return false
	}
	enabled, ok := rawField(doc, "enabled")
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
	switch v := value.(type) {
	case nil:
		return 0, true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := wire.TrimSpace(v)
		if trimmed == "" {
			return 0, true
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(lower, "0x"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 16, 64); err == nil {
				return float64(parsed), true
			}
			return math.NaN(), false
		case strings.HasPrefix(lower, "0b"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 2, 64); err == nil {
				return float64(parsed), true
			}
			return math.NaN(), false
		case strings.HasPrefix(lower, "0o"):
			if parsed, err := strconv.ParseUint(trimmed[2:], 8, 64); err == nil {
				return float64(parsed), true
			}
			return math.NaN(), false
		case lower == "infinity" || lower == "+infinity":
			return math.Inf(1), true
		case lower == "-infinity":
			return math.Inf(-1), true
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	case bson.Decimal128:
		// BSON decimal values are not expected in settings, but mapping them
		// through their canonical string keeps numeric handling explicit.
		parsed, err := strconv.ParseFloat(v.String(), 64)
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	default:
		return math.NaN(), false
	}
}

func jsTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	case float32:
		return typed != 0 && !math.IsNaN(float64(typed))
	case int:
		return typed != 0
	case int8:
		return typed != 0
	case int16:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case uint:
		return typed != 0
	case uint8:
		return typed != 0
	case uint16:
		return typed != 0
	case uint32:
		return typed != 0
	case uint64:
		return typed != 0
	case json.Number:
		parsed, err := typed.Float64()
		return err == nil && parsed != 0 && !math.IsNaN(parsed)
	default:
		return true
	}
}

func parseJSONAny(raw string) (any, bool) {
	if raw == "" {
		return nil, false
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, false
	}
	return value, true
}
