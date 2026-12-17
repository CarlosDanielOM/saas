package usage

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

var (
	safeTextPattern    = regexp.MustCompile(`^[a-zA-Z0-9_.:/-]+$`)
	twitchIDPattern    = regexp.MustCompile(`^\d{1,20}$`)
	twitchLoginPattern = regexp.MustCompile(`^[a-z0-9_]{1,25}$`)
)

// marshalJSON matches JSON.stringify for the subset we serialize: compact, no
// HTML escaping, literal UTF-8 and line separators, no trailing newline.
func marshalJSON(v any) ([]byte, error) {
	return wire.MarshalJSON(v)
}

// finiteNumber mirrors the receipts/ledger finiteNumber conversion.
func finiteNumber(value any) *float64 {
	if value == nil {
		return nil
	}
	var n float64
	switch v := value.(type) {
	case float64:
		n = v
	case float32:
		n = float64(v)
	case int:
		n = float64(v)
	case int8:
		n = float64(v)
	case int16:
		n = float64(v)
	case int32:
		n = float64(v)
	case int64:
		n = float64(v)
	case uint:
		n = float64(v)
	case uint8:
		n = float64(v)
	case uint16:
		n = float64(v)
	case uint32:
		n = float64(v)
	case uint64:
		n = float64(v)
	case json.Number:
		parsed, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return nil
		}
		n = parsed
	case string:
		if v == "" {
			return nil
		}
		parsed, err := strconv.ParseFloat(wire.TrimSpace(v), 64)
		if err != nil {
			return nil
		}
		n = parsed
	case bool:
		return nil
	default:
		return nil
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	return floatPtr(n)
}

func strictNumeric(v any) (float64, bool) {
	var n float64
	switch value := v.(type) {
	case float64:
		n = value
	case float32:
		n = float64(value)
	case int:
		n = float64(value)
	case int8:
		n = float64(value)
	case int16:
		n = float64(value)
	case int32:
		n = float64(value)
	case int64:
		n = float64(value)
	case uint:
		n = float64(value)
	case uint8:
		n = float64(value)
	case uint16:
		n = float64(value)
	case uint32:
		n = float64(value)
	case uint64:
		n = float64(value)
	case json.Number:
		parsed, err := strconv.ParseFloat(string(value), 64)
		if err != nil {
			return 0, false
		}
		n = parsed
	default:
		return 0, false
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func numberFromAny(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint64:
		return float64(n), true
	case string:
		parsed, err := strconv.ParseFloat(wire.TrimSpace(n), 64)
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func int64FromAny(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
			return 0, false
		}
		return int64(n), true
	case string:
		parsed, err := strconv.ParseInt(wire.TrimSpace(n), 10, 64)
		if err == nil {
			return parsed, true
		}
	case []byte:
		parsed, err := strconv.ParseInt(wire.TrimSpace(string(n)), 10, 64)
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func safeText(value any, fallback string, maxLength int) string {
	s, ok := value.(string)
	if !ok {
		return fallback
	}
	normalized := wire.TrimSpace(s)
	if normalized == "" || !safeTextPattern.MatchString(normalized) {
		return fallback
	}
	return doc.LimitRunes(normalized, maxLength)
}

func optionalSafeText(value any, maxLength int) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	normalized := wire.TrimSpace(s)
	if normalized == "" || !safeTextPattern.MatchString(normalized) {
		return nil
	}
	return strPtr(doc.LimitRunes(normalized, maxLength))
}

func nullableString(value any) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	normalized := wire.TrimSpace(s)
	if normalized == "" {
		return nil
	}
	return strPtr(doc.LimitRunes(normalized, 128))
}

func safePart(value any) string {
	s, ok := value.(string)
	if !ok {
		return ""
	}
	return wire.TrimSpace(s)
}

func receiptCategory(value any) AiUsageReceiptCategory {
	var s string
	switch v := value.(type) {
	case AiUsageReceiptCategory:
		s = string(v)
	case string:
		s = v
	default:
		return CategoryUncategorized
	}
	if receiptCategories[s] {
		return AiUsageReceiptCategory(s)
	}
	return CategoryUncategorized
}

func safeCategory(value any) AiUsageReceiptCategory {
	var s string
	switch v := value.(type) {
	case AiUsageReceiptCategory:
		s = string(v)
	case string:
		s = v
	default:
		return CategoryUncategorized
	}
	if validLedgerCategories[s] {
		return AiUsageReceiptCategory(s)
	}
	return CategoryUncategorized
}

func costUsdValue(value any) *float64 {
	switch v := value.(type) {
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
			return floatPtr(v)
		}
	case float32:
		f := float64(v)
		if !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 {
			return floatPtr(f)
		}
	case int:
		if v >= 0 {
			return floatPtr(float64(v))
		}
	case int64:
		if v >= 0 {
			return floatPtr(float64(v))
		}
	}
	return nil
}

// sanitizeActorFields mirrors receiptActor in ai_usage_ledger.ts. actorName is
// bounded to 64 Unicode code points after stripping control characters.
func sanitizeActorFields(idValue, loginValue, nameValue any) (id, login, name *string) {
	idText, _ := idValue.(string)
	idText = wire.TrimSpace(idText)
	loginText, _ := loginValue.(string)
	loginText = strings.ToLower(wire.TrimSpace(loginText))
	if twitchIDPattern.MatchString(idText) {
		id = strPtr(idText)
	}
	if twitchLoginPattern.MatchString(loginText) {
		login = strPtr(loginText)
	}
	nameText, _ := nameValue.(string)
	if nameText != "" {
		stripped := strings.Map(func(r rune) rune {
			if r <= 0x1f || r == 0x7f {
				return -1
			}
			return r
		}, nameText)
		stripped = wire.TrimSpace(stripped)
		stripped = doc.LimitRunes(stripped, 64)
		if stripped != "" {
			name = strPtr(stripped)
		}
	}
	return
}

// parseDateValue accepts Date objects, ISO strings and numeric milliseconds.
// Returned times are truncated to milliseconds like JavaScript Date.
func parseDateValue(value any) (time.Time, bool) {
	var t time.Time
	switch v := value.(type) {
	case time.Time:
		t = v
	case *time.Time:
		if v == nil {
			return time.Time{}, false
		}
		t = *v
	case string:
		s := wire.TrimSpace(v)
		if s == "" {
			return time.Time{}, false
		}
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			parsed, err = time.Parse("2006-01-02T15:04:05.000Z0700", s)
			if err != nil {
				return time.Time{}, false
			}
		}
		t = parsed
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return time.Time{}, false
		}
		t = time.UnixMilli(int64(v))
	case int64:
		t = time.UnixMilli(v)
	case int:
		t = time.UnixMilli(int64(v))
	default:
		return time.Time{}, false
	}
	return t.UTC().Truncate(time.Millisecond), true
}

func isoMillis(t time.Time) string {
	return wire.FormatISO(t)
}

func parseISOString(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func jsRound(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value + 0.5)
}

func rounded(value float64, places int) float64 {
	multiplier := math.Pow10(places)
	return jsRound(value*multiplier) / multiplier
}

func newUUID() string {
	return wire.UUIDv4()
}

// asStringSlice converts a decoded JSON array to strings.
func asStringSlice(v any) []string {
	arr := doc.Array(v)
	if arr == nil {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func nonNilStringSlice(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
