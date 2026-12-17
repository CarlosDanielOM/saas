package functions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const (
	chatBotAccountID           = "698614112"
	chatInternalAPITimeout     = 10 * time.Second
	chatPublicAPITimeout       = 30 * time.Second
	chatMaxHTTPResponseBytes   = 8 << 20
	chatMediaPublicAPIBase     = "https://api.domdimabot.com"
	chatChannelTTSSettingsColl = "channel_tts_settings"
)

func chatEnvVars(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

func chatEnvVar(env *platform.Env, key string) string {
	return chatEnvVars(env).Get(key)
}

func chatTrimJS(value string) string {
	return strings.TrimFunc(value, chatJSSpace)
}

func chatJSSpace(r rune) bool {
	return unicode.IsSpace(r) || r == '\uFEFF'
}

func chatFields(text string) []string {
	return strings.FieldsFunc(text, chatJSSpace)
}

func chatNormalizeWhitespace(text string) string {
	var builder strings.Builder
	builder.Grow(len(text))
	inSpace := false
	for _, r := range text {
		if chatJSSpace(r) {
			if !inSpace {
				builder.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		builder.WriteRune(r)
		inSpace = false
	}
	return chatTrimJS(builder.String())
}

func chatMarshalJSONNoEscape(value any) ([]byte, error) {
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

func chatInternalAPIBase(env *platform.Env) string {
	if configured := chatEnvVar(env, "INTERNAL_API_URL"); configured != "" {
		return configured
	}
	if chatEnvVar(env, "NODE_ENV") == "production" {
		return "http://dima-server:3000"
	}
	if chatEnvVar(env, "ENVIRONMENT") == "production" {
		return chatMediaPublicAPIBase
	}
	return "http://localhost:3000"
}

func chatEncodeURIComponent(value string) string {
	const hexDigits = "0123456789ABCDEF"
	var builder strings.Builder
	builder.Grow(len(value))
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			strings.IndexByte("-_.!~*'()", ch) >= 0 {
			builder.WriteByte(ch)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(hexDigits[ch>>4])
		builder.WriteByte(hexDigits[ch&0x0f])
	}
	return builder.String()
}

func chatDoRequest(
	ctx context.Context,
	env *platform.Env,
	method string,
	requestURL string,
	headers map[string]string,
	body []byte,
) (int, http.Header, []byte, error) {
	if env == nil || env.HTTP == nil {
		return 0, nil, nil, errors.New("http client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, requestURL, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := env.HTTP.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	if response == nil {
		return 0, nil, nil, errors.New("http response is nil")
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	var data []byte
	if response.Body != nil {
		data, err = io.ReadAll(io.LimitReader(response.Body, chatMaxHTTPResponseBytes+1))
		if err != nil {
			return response.StatusCode, response.Header, nil, err
		}
		if len(data) > chatMaxHTTPResponseBytes {
			return response.StatusCode, response.Header, nil, errors.New("http response exceeds limit")
		}
	}
	return response.StatusCode, response.Header, data, nil
}

func chatDecodeJSONMap(body []byte) (map[string]any, bool) {
	if len(body) == 0 {
		return nil, false
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil || decoded == nil {
		return nil, false
	}
	return decoded, true
}

func chatJSONFieldString(source map[string]any, key string) string {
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

func chatJSONFieldNumber(source map[string]any, key string) (float64, bool) {
	if source == nil {
		return 0, false
	}
	value, exists := source[key]
	if !exists || value == nil {
		return 0, false
	}
	number, ok := chatNumberValue(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func chatNumberValue(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int8:
		return float64(number), true
	case int16:
		return float64(number), true
	case int32:
		return float64(number), true
	case int64:
		return float64(number), true
	case uint:
		return float64(number), true
	case uint8:
		return float64(number), true
	case uint16:
		return float64(number), true
	case uint32:
		return float64(number), true
	case uint64:
		return float64(number), true
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func chatUUIDv4() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		now := time.Now().UnixNano()
		for i := range raw {
			raw[i] = byte(now >> (8 * (i % 8)))
		}
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

type chatAccountTokenLookup interface {
	GetAccountTokenByID(ctx context.Context, id, accountType, rejectedAccessToken string) (string, error)
}

type chatAccountRecordLookup interface {
	GetTwitchAccountByID(ctx context.Context, id string) (*twitchint.Account, error)
}

// chatStreamerToken reads a channel owner token through the shared Twitch
// account directory, returning "" when the baseline helper would return null.
func chatStreamerToken(ctx context.Context, env *platform.Env, channelID string) string {
	if env != nil && env.Twitch != nil {
		if lookup, ok := env.Twitch.(chatAccountTokenLookup); ok {
			token, err := lookup.GetAccountTokenByID(ctx, channelID, "twitch", "")
			if err != nil {
				return ""
			}
			return token
		}
	}
	client := twitchint.New(env)
	token, err := client.GetAccountTokenByID(ctx, channelID, "twitch", "")
	if err != nil {
		return ""
	}
	return token
}

// chatStreamerAccount mirrors TwitchStreamers.getTwitchAccountById, which
// swallows lookup failures and returns null.
func chatStreamerAccount(ctx context.Context, env *platform.Env, channelID string) *twitchint.Account {
	if env != nil && env.Twitch != nil {
		if lookup, ok := env.Twitch.(chatAccountRecordLookup); ok {
			account, err := lookup.GetTwitchAccountByID(ctx, channelID)
			if err != nil {
				return nil
			}
			return account
		}
	}
	client := twitchint.New(env)
	account, err := client.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		return nil
	}
	return account
}

func chatActivityEnabled(env *platform.Env) bool {
	return chatEnvVar(env, "ACTIVITY_LOG_ENABLED") != "false"
}

// chatRecordActivity queues one owner activity row best-effort; failures never
// change a function result.
func chatRecordActivity(ctx context.Context, env *platform.Env, input ast.ActivityInput) {
	if !chatActivityEnabled(env) {
		return
	}
	defer func() {
		_ = recover()
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	recorder := ast.NewMongoActivityRecorder(env)
	_ = recorder.Record(ctx, input)
}

func chatMongoIDString(value any) string {
	switch id := value.(type) {
	case bson.ObjectID:
		return id.Hex()
	case *bson.ObjectID:
		if id == nil {
			return ""
		}
		return id.Hex()
	case string:
		return id
	case nil:
		return ""
	default:
		return fmt.Sprint(id)
	}
}

func chatMongoIDQueryValue(value any) any {
	switch id := value.(type) {
	case bson.ObjectID:
		return id
	case *bson.ObjectID:
		if id == nil {
			return nil
		}
		return *id
	case string:
		if parsed, err := bson.ObjectIDFromHex(id); err == nil {
			return parsed
		}
		return id
	default:
		return value
	}
}

func chatMongoTruthyID(value any) (any, bool) {
	switch id := value.(type) {
	case nil:
		return nil, false
	case bson.ObjectID:
		return id, true
	case *bson.ObjectID:
		if id == nil {
			return nil, false
		}
		return *id, true
	case string:
		if id == "" {
			return nil, false
		}
		return chatMongoIDQueryValue(id), true
	default:
		return value, true
	}
}

func chatMongoDatabase(ctx context.Context, env *platform.Env, caller string) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("mongo adapter is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	database, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("mongo database is unavailable")
	}
	return database, nil
}

func chatFormatNumber(value float64) string {
	return ValueString(value)
}

func chatParseTimeoutContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, timeout)
}

func chatResolveURLPath(base, path string) string {
	return strings.TrimRight(base, "/") + path
}

func chatQueryEscape(value string) string {
	return url.QueryEscape(value)
}
