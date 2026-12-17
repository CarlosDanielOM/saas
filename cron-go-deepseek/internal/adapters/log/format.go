package log

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"dimacron/internal/doc"
)

const (
	maxStringRunes = 4096
	maxDepth       = 12
	maxItems       = 256
)

type cacheEntry struct {
	Data      any     `json:"data"`
	Timestamp string  `json:"timestamp"`
	Level     string  `json:"level"`
	Platform  string  `json:"platform"`
	ChannelID *string `json:"channelId,omitempty"`
}

type consoleEntry struct {
	Level     string  `json:"level"`
	Timestamp string  `json:"timestamp"`
	Platform  string  `json:"platform"`
	ChannelID *string `json:"channelId,omitempty"`
	Data      any     `json:"data"`
}

func formatTimestamp(at time.Time) string {
	utc := at.UTC()
	hour := utc.Hour()
	displayHour := hour % 12
	if displayHour == 0 {
		displayHour = 12
	}
	period := "AM"
	if hour >= 12 {
		period = "PM"
	}
	return fmt.Sprintf("%d/%d/%d, %d:%02d:%02d %s",
		int(utc.Month()), utc.Day(), utc.Year(), displayHour, utc.Minute(), utc.Second(), period)
}

func loggerKey(platform, channelID, level, logID string) string {
	channel := channelID
	if channel == "" {
		channel = "global"
	}
	return "logger:" + platform + ":" + channel + ":" + level + ":" + logID
}

const base36Digits = "0123456789abcdefghijklmnopqrstuvwxyz"

var fallbackLogCounter atomic.Uint64

func newLogID(now time.Time) string {
	var raw [2]byte
	var value uint32
	if _, err := rand.Read(raw[:]); err == nil {
		value = uint32(raw[0])<<8 | uint32(raw[1])
	} else {
		value = uint32(fallbackLogCounter.Add(1))
	}
	const modulo = 36 * 36 * 36 * 36
	value %= modulo
	var suffix [4]byte
	for i := 3; i >= 0; i-- {
		suffix[i] = base36Digits[value%36]
		value /= 36
	}
	return fmt.Sprintf("%d-%s", now.UnixMilli(), string(suffix[:]))
}

func stringPointer(value string) *string {
	copy := value
	return &copy
}

func marshalLogJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	out := buffer.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return append([]byte(nil), out...), nil
}

func sanitizeMap(input map[string]any, depth int) map[string]any {
	out := make(map[string]any, len(input))
	if len(input) == 0 {
		return out
	}
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > maxItems {
		keys = keys[:maxItems]
	}
	for _, key := range keys {
		if isSensitiveKey(key) && !isPeriodTokenField(key, input[key]) {
			out[key] = "[redacted]"
			continue
		}
		out[key] = sanitizeValue(input[key], depth+1)
	}
	return out
}

func sanitizeValue(value any, depth int) any {
	if depth > maxDepth {
		return "[truncated]"
	}
	switch typed := value.(type) {
	case nil:
		return nil
	case string:
		return doc.LimitRunes(typed, maxStringRunes)
	case bool:
		return typed
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return nil
		}
		return typed
	case float32:
		f := float64(typed)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return f
	case int, int8, int16, int32, int64:
		return typed
	case uint, uint8, uint16, uint32, uint64:
		return typed
	case json.Number:
		return typed
	case []any:
		if len(typed) > maxItems {
			typed = typed[:maxItems]
		}
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeValue(item, depth+1)
		}
		return out
	case []string:
		if len(typed) > maxItems {
			typed = typed[:maxItems]
		}
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = doc.LimitRunes(item, maxStringRunes)
		}
		return out
	case map[string]any:
		return sanitizeMap(typed, depth+1)
	case map[string]string:
		out := make(map[string]any, len(typed))
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) > maxItems {
			keys = keys[:maxItems]
		}
		for _, key := range keys {
			if isSensitiveKey(key) && !isPeriodTokenField(key, typed[key]) {
				out[key] = "[redacted]"
				continue
			}
			out[key] = doc.LimitRunes(typed[key], maxStringRunes)
		}
		return out
	case error:
		return doc.LimitRunes(typed.Error(), maxStringRunes)
	default:
		return doc.LimitRunes(fmt.Sprintf("%v", typed), maxStringRunes)
	}
}

func normalizeSensitiveKey(key string) string {
	normalized := strings.ToLower(key)
	if !strings.ContainsAny(normalized, "_- .") {
		return normalized
	}
	var builder strings.Builder
	builder.Grow(len(normalized))
	for i := 0; i < len(normalized); i++ {
		switch normalized[i] {
		case '_', '-', ' ', '.':
		default:
			builder.WriteByte(normalized[i])
		}
	}
	return builder.String()
}

func isSensitiveKey(key string) bool {
	normalized := normalizeSensitiveKey(key)
	switch normalized {
	case "authorization", "proxyauthorization", "cookie", "setcookie", "cookies",
		"headers", "header", "body", "requestbody", "responsebody", "query", "querystring",
		"token", "accesstoken", "refreshtoken", "idtoken", "password", "passwd",
		"secret", "clientsecret", "apikey", "accesskey", "credentials", "credential",
		"auth", "bearer", "sessionid", "session":
		return true
	}
	return strings.HasSuffix(normalized, "token") ||
		strings.HasSuffix(normalized, "secret") ||
		strings.HasSuffix(normalized, "password") ||
		strings.HasSuffix(normalized, "apikey") ||
		strings.HasPrefix(normalized, "authorization")
}

// isPeriodTokenField allows the single stream-memory periodToken field through
// the token-suffix redaction rule, but only for its exact field name and a
// strictly formatted weekly (YYYY-Www) or monthly (YYYY-MM) period. Every
// other token-like key and any malformed value stays redacted.
func isPeriodTokenField(key string, value any) bool {
	if key != "periodToken" {
		return false
	}
	text, ok := value.(string)
	return ok && isMaintenancePeriodToken(text)
}

func isMaintenancePeriodToken(value string) bool {
	if len(value) != 7 && len(value) != 8 {
		return false
	}
	for i := 0; i < 4; i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	if value[4] != '-' {
		return false
	}
	if len(value) == 7 {
		if value[5] < '0' || value[5] > '9' || value[6] < '0' || value[6] > '9' {
			return false
		}
		month := int(value[5]-'0')*10 + int(value[6]-'0')
		return month >= 1 && month <= 12
	}
	if value[5] != 'W' || value[6] < '0' || value[6] > '9' || value[7] < '0' || value[7] > '9' {
		return false
	}
	week := int(value[6]-'0')*10 + int(value[7]-'0')
	return week >= 1 && week <= 53
}
