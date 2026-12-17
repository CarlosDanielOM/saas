package functions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const twitchBotAccountID = "698614112"

// twitchRawArgument mirrors parseRawArgument in channel.functions.ts and
// clip.functions.ts: evaluator arguments joined with spaces win over the
// command argument fallback.
func twitchRawArgument(args []ast.Value, fallback string) string {
	if len(args) > 0 {
		parts := make([]string, 0, len(args))
		for _, arg := range args {
			parts = append(parts, ValueString(arg))
		}
		return strings.TrimSpace(strings.Join(parts, " "))
	}
	return strings.TrimSpace(fallback)
}

func twitchDecodeJSONObject(body []byte) (map[string]any, error) {
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, err
	}
	if decoded == nil {
		return nil, errors.New("twitch: JSON response is not an object")
	}
	return decoded, nil
}

func twitchEncodeJSONNoEscape(value any) ([]byte, error) {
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

func twitchMapField(source map[string]any, key string) map[string]any {
	if source == nil {
		return nil
	}
	switch value := source[key].(type) {
	case map[string]any:
		return value
	case map[string]string:
		out := make(map[string]any, len(value))
		for k, v := range value {
			out[k] = v
		}
		return out
	default:
		return nil
	}
}

func twitchArrayField(source map[string]any, key string) []any {
	if source == nil {
		return nil
	}
	switch value := source[key].(type) {
	case []any:
		return value
	case []map[string]any:
		out := make([]any, len(value))
		for i := range value {
			out[i] = value[i]
		}
		return out
	case []string:
		out := make([]any, len(value))
		for i := range value {
			out[i] = value[i]
		}
		return out
	default:
		return nil
	}
}

func twitchStringField(source map[string]any, key string) string {
	if source == nil {
		return ""
	}
	value, exists := source[key]
	if !exists || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ValueString(value)
}

func twitchMessageField(source map[string]any) string {
	if source == nil {
		return ""
	}
	value, exists := source["message"]
	if !exists || value == nil {
		return ""
	}
	return ValueString(value)
}

func twitchErrorField(source map[string]any) any {
	if source == nil {
		return nil
	}
	return source["error"]
}

func twitchStatusField(source map[string]any) (int, bool) {
	if source == nil {
		return 0, false
	}
	raw, exists := source["status"]
	if !exists || raw == nil {
		return 0, false
	}
	number, ok := ParseJavascriptNumber(raw)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return int(number), true
}

func twitchHTTPStatusText(status int) string {
	if text := http.StatusText(status); text != "" {
		return text
	}
	return fmt.Sprintf("HTTP %d", status)
}

func twitchNumber(value any) (float64, bool) {
	number, ok := ParseJavascriptNumber(value)
	if !ok || math.IsNaN(number) {
		return 0, false
	}
	return number, true
}

func twitchIntegerCount(value any) (int64, bool) {
	number, ok := ParseJavascriptNumber(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return 0, false
	}
	if number < 0 || number > 9007199254740991 {
		return 0, false
	}
	return int64(number), true
}

func twitchHelixCall(ctx context.Context, env *platform.Env, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	if env == nil || env.Twitch == nil {
		return platform.HelixResponse{}, errors.New("twitch integration is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return platform.HelixResponse{}, err
	}
	return env.Twitch.Helix(ctx, auth, method, path, query, body)
}

func twitchAuthFailure(err error) (string, int, bool) {
	var authErr *twitchint.AuthError
	if errors.As(err, &authErr) {
		message := authErr.Message
		if message == "" {
			message = "Internal server error"
		}
		status := authErr.Status
		if status == 0 {
			status = http.StatusForbidden
		}
		return message, status, true
	}
	return "", 0, false
}

func twitchCacheClient(ctx context.Context, env *platform.Env, caller string) (redis.UniversalClient, error) {
	if env == nil || env.Cache == nil {
		return nil, errors.New("cache integration is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("cache client is not configured")
	}
	return client, nil
}

func twitchDatabase(ctx context.Context, env *platform.Env, caller string) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("mongo integration is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("mongo database is not configured")
	}
	return db, nil
}

func twitchNow(env *platform.Env) time.Time {
	if env != nil && env.Clock != nil {
		return env.Clock.Now()
	}
	return time.Now()
}

func twitchNowMillis(env *platform.Env) int64 {
	return twitchNow(env).UnixMilli()
}

func twitchLog(ctx context.Context, env *platform.Env, level, function, message string, fields map[string]any) {
	if fields == nil {
		fields = map[string]any{}
	}
	if _, exists := fields["function"]; !exists {
		fields["function"] = function
	}
	logAstError(ctx, env, level, "ast_parser", message, fields)
}

func twitchRandomHexBytes(count int) string {
	raw := make([]byte, count)
	if _, err := rand.Read(raw); err != nil {
		now := time.Now().UnixNano()
		for i := range raw {
			raw[i] = byte(now >> (8 * (i % 8)))
		}
	}
	return hex.EncodeToString(raw)
}

func twitchRandomUUID() string {
	raw, err := hex.DecodeString(twitchRandomHexBytes(16))
	if err != nil || len(raw) != 16 {
		raw = []byte(twitchRandomHexBytes(16))
		if len(raw) > 16 {
			raw = raw[:16]
		}
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	h := hex.EncodeToString(raw)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func twitchJSONList(values []any) string {
	if len(values) == 0 {
		return ""
	}
	encoded, err := twitchEncodeJSONNoEscape(values)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func twitchTrimLower(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func twitchFirstString(values ...any) string {
	for _, value := range values {
		if Truthy(value) {
			return ValueString(value)
		}
	}
	return ""
}
