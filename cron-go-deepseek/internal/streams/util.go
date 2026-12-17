package streams

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/activity"
	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

func isoMillis(t time.Time) string {
	return wire.FormatISO(t)
}

func jsDateString(t time.Time) string {
	// JS Date.prototype.toDateString(), UTC in the container.
	return t.UTC().Format("Mon Jan 02 2006")
}

// parseDateLayouts approximates new Date(string). Invalid values report false.
func parseDateString(value string) (time.Time, bool) {
	value = wire.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999Z07:00",
		"2006-01-02T15:04:05",
		"2006-01-02",
		time.RFC1123Z,
		time.RFC1123,
		time.ANSIC,
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// ParseDateOrNow mirrors toDate(value): an absent or invalid value becomes now.
func ParseDateOrNow(value string) time.Time {
	if parsed, ok := parseDateString(value); ok {
		return parsed
	}
	return time.Now()
}

func parseDateOrNowAt(value string, now time.Time) time.Time {
	if parsed, ok := parseDateString(value); ok {
		return parsed
	}
	return now
}

func toDate(value *time.Time, now time.Time) time.Time {
	if value == nil {
		return now
	}
	return *value
}

func jsDateParseAny(value any) (time.Time, bool) {
	switch v := value.(type) {
	case string:
		return parseDateString(v)
	case time.Time:
		return v, !v.IsZero()
	case *time.Time:
		if v == nil || v.IsZero() {
			return time.Time{}, false
		}
		return *v, true
	case bson.DateTime:
		t := v.Time()
		return t, !t.IsZero()
	case int:
		return time.UnixMilli(int64(v)).UTC(), true
	case int32:
		return time.UnixMilli(int64(v)).UTC(), true
	case int64:
		return time.UnixMilli(v).UTC(), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return time.Time{}, false
		}
		return time.UnixMilli(int64(v)).UTC(), true
	default:
		return time.Time{}, false
	}
}

func jsRound(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value + 0.5)
}

func roundToOneDecimal(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Round(value*10) / 10
}

func jsToFixed(value float64, digits int) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	factor := math.Pow(10, float64(digits))
	return math.Round(value*factor) / factor
}

func getDurationMinutes(startedAt, endedAt time.Time) float64 {
	ms := endedAt.Sub(startedAt).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return roundToOneDecimal(float64(ms) / 60000)
}

func utcDayKey(t time.Time) string {
	year := t.UTC().Year()
	month := int(t.UTC().Month())
	day := t.UTC().Day()
	return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
}

func utcDayISO(dayKey string) string {
	return dayKey + "T00:00:00.000Z"
}

func jsToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return jsNumberString(x)
	case float32:
		return jsNumberString(float64(x))
	case int:
		return strconv.FormatInt(int64(x), 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case bson.ObjectID:
		return x.Hex()
	case *bson.ObjectID:
		if x == nil {
			return ""
		}
		return x.Hex()
	case time.Time:
		return x.UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)")
	case *time.Time:
		if x == nil {
			return ""
		}
		return jsToString(*x)
	case bson.DateTime:
		return jsToString(x.Time())
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

func jsNumberString(v float64) string {
	return wire.FormatNumber(v)
}

func jsTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0 && !math.IsNaN(x)
	case float32:
		return x != 0 && !math.IsNaN(float64(x))
	case int:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case uint:
		return x != 0
	case uint64:
		return x != 0
	case bson.ObjectID:
		return !x.IsZero()
	default:
		return true
	}
}

func jsStringOrEmpty(v any) string {
	if !jsTruthy(v) {
		return ""
	}
	return jsToString(v)
}

func toNumberJS(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return math.NaN(), false
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := wire.TrimSpace(x)
		if trimmed == "" {
			return 0, true
		}
		lower := strings.ToLower(trimmed)
		if lower == "infinity" || lower == "+infinity" {
			return math.Inf(1), true
		}
		if lower == "-infinity" {
			return math.Inf(-1), true
		}
		if strings.HasPrefix(lower, "0x") || strings.HasPrefix(lower, "0b") || strings.HasPrefix(lower, "0o") {
			base := 10
			digits := trimmed
			switch lower[1] {
			case 'x':
				base = 16
			case 'b':
				base = 2
			case 'o':
				base = 8
			}
			digits = trimmed[2:]
			if digits != "" && !strings.ContainsAny(digits, "+-") {
				if parsed, err := strconv.ParseInt(digits, base, 64); err == nil {
					return float64(parsed), true
				}
			}
			return math.NaN(), false
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case bson.Decimal128:
		return doc.Float(x), true
	default:
		return math.NaN(), false
	}
}

func toPositiveInteger(v any, fallback float64) float64 {
	parsed, ok := toNumberJS(v)
	if !ok || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return fallback
	}
	return math.Max(0, jsRound(parsed))
}

func normalizeSubTier(tier string) string {
	normalized := strings.ToLower(wire.TrimSpace(tier))
	switch normalized {
	case "prime", "1000", "tier1":
		return "tier1"
	case "2000", "tier2":
		return "tier2"
	case "3000", "tier3":
		return "tier3"
	default:
		return "unknown"
	}
}

func resolveTier(raw map[string]any) string {
	for _, key := range []string{"tier", "sub_tier", "subscription_tier"} {
		if raw == nil {
			return ""
		}
		value, exists := raw[key]
		if !exists || value == nil {
			continue
		}
		if text, ok := value.(string); ok {
			return text
		}
		return ""
	}
	return ""
}

func resolveGiftQuantity(raw map[string]any) float64 {
	var value any
	if raw != nil {
		value = raw["total"]
	}
	total, ok := toNumberJS(value)
	if ok && !math.IsNaN(total) && !math.IsInf(total, 0) && total > 0 {
		return jsRound(total)
	}
	return 1
}

func resolveBool(raw map[string]any, key string) bool {
	if raw == nil {
		return false
	}
	return jsTruthy(raw[key])
}

func resolveString(raw map[string]any, key string) string {
	if raw == nil {
		return ""
	}
	return jsStringOrEmpty(doc.Get(raw, key))
}

// ExtractTimelineEmotes delegates to the shared activity helper with native
// UTF-8 rune bounds.
func ExtractTimelineEmotes(message *ChatMessage) []EmoteAggregate {
	rows := make([]EmoteAggregate, 0)
	if message == nil {
		return rows
	}
	fragments := make([]activity.ChatFragment, 0, len(message.Fragments))
	for _, fragment := range message.Fragments {
		var emote *activity.ChatFragmentEmote
		if fragment.Emote != nil {
			emote = &activity.ChatFragmentEmote{ID: fragment.Emote.ID}
		}
		fragments = append(fragments, activity.ChatFragment{Text: fragment.Text, Type: fragment.Type, Emote: emote})
	}
	for _, row := range activity.ExtractTimelineEmotes(activity.ChatMessage{Fragments: fragments}) {
		rows = append(rows, EmoteAggregate{Key: row.Key, Label: row.Label, Count: row.Count})
	}
	return rows
}

func chunkStrings(items []string, size int) [][]string {
	if size <= 0 {
		return [][]string{items}
	}
	chunks := make([][]string, 0, (len(items)+size-1)/size)
	for i := 0; i < len(items); i += size {
		end := i + size
		if end > len(items) {
			end = len(items)
		}
		chunks = append(chunks, items[i:end])
	}
	return chunks
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
