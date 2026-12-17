package defense

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

var defenseMessages = map[string]map[string]string{
	"en": {
		"protection": "⚠️ Follow flood detected! Follow protection enabled. Use !defmode to activate attack mode.",
		"attack":     "🚨 Attack mode activated! Banning all followers from this wave.",
	},
	"es": {
		"protection": "⚠️ ¡Avalancha de follows detectada! Protección de follows activada. Usa !defmode para activar el modo ataque.",
		"attack":     "🚨 ¡Modo ataque activado! Baneando todos los follows de esta ola.",
	},
}

const defaultModerationReasonAttack = "DimaBot follow defense attack mode"

// marshalNoEscape matches JSON.stringify's UTF-8 output, including literal
// HTML characters and U+2028/U+2029.
func marshalNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

func parseFollowDate(value string) (int64, bool) {
	if value == "" {
		return 0, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

func parseStoredFollow(raw string) *FollowPayload {
	if raw == "" {
		return nil
	}
	value, ok := parseJSONAny(raw)
	if !ok || !jsTruthy(value) {
		return nil
	}
	var follow FollowPayload
	if err := json.Unmarshal([]byte(raw), &follow); err != nil {
		return nil
	}
	return &follow
}

func parseStoredRaidMarker(raw string) *RaidMarker {
	if raw == "" {
		return nil
	}
	value, ok := parseJSONAny(raw)
	if !ok || !jsTruthy(value) {
		return nil
	}
	var marker RaidMarker
	if err := json.Unmarshal([]byte(raw), &marker); err != nil {
		return nil
	}
	return &marker
}

func parseStoredBanResult(raw string) *BanCacheResult {
	if raw == "" {
		return nil
	}
	value, ok := parseJSONAny(raw)
	if !ok || !jsTruthy(value) {
		return nil
	}
	var result BanCacheResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return nil
	}
	return &result
}

// jsStringOrEmpty mirrors String(value || ”): falsy values become empty.
func jsStringOrEmpty(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		if !typed {
			return ""
		}
		return "true"
	case int:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int8:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int16:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int32:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		if typed == 0 {
			return ""
		}
		return strconv.FormatInt(typed, 10)
	case uint:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint8:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint16:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint32:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(uint64(typed), 10)
	case uint64:
		if typed == 0 {
			return ""
		}
		return strconv.FormatUint(typed, 10)
	case float32:
		number := float64(typed)
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return wire.FormatNumber(number)
	case float64:
		if typed == 0 || math.IsNaN(typed) {
			return ""
		}
		return wire.FormatNumber(typed)
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			return typed.String()
		}
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return wire.FormatNumber(number)
	case bson.Decimal128:
		number, err := strconv.ParseFloat(typed.String(), 64)
		if err != nil {
			return typed.String()
		}
		if number == 0 || math.IsNaN(number) {
			return ""
		}
		return wire.FormatNumber(number)
	default:
		return fmt.Sprint(typed)
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func trimRunes(s string, n int) string {
	return doc.LimitRunes(s, n)
}

func stringsTrim(s string) string {
	return wire.TrimSpace(s)
}
