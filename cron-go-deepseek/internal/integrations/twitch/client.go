// Package twitch implements the shared Twitch OAuth, account cache and Helix
// client used by the cron workers. It mirrors the behavior of
// dimabot/src/classes/twitch_streamers.class.ts, src/utils/tokens.ts,
// src/utils/header.ts, src/utils/twitch_helix_retry.ts and
// src/utils/oauth_debug_cache.ts.
package twitch

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

const (
	// BotAccountID is the Twitch bot account's user ID. Every moderation action
	// is performed by this account and paired with its own access token.
	BotAccountID = "698614112"
	// BotLogin is the bot account's Twitch login.
	BotLogin = "domdimabot"

	helixBaseURL  = "https://api.twitch.tv/helix/"
	oauthTokenURL = "https://id.twitch.tv/oauth2/token"

	// Refresh flow constants from twitch_streamers.class.ts.
	accountRefreshLockTTL      = 5000 * time.Millisecond
	accountRefreshWaitTimeout  = 4500 * time.Millisecond
	accountRefreshWaitPoll     = 150 * time.Millisecond
	accountRefreshWaitMaxPolls = 30
	accountExpirySkewSeconds   = int64(300)
	accountWaitExpirySkewSecs  = int64(60)

	refreshMaxAttempts = 3

	// Request timeouts owned by the Twitch integration.
	defaultHelixTimeout = 15 * time.Second
	defaultTokenTimeout = 10 * time.Second

	maxHelixResponseBytes = 64 << 20
	maxTokenResponseBytes = 1 << 20
)

var (
	refreshRetryBackoffs = []time.Duration{400 * time.Millisecond, 900 * time.Millisecond}
	defaultHelixRetries  = []time.Duration{time.Second, 3 * time.Second, 5 * time.Second}
)

// AuthError is a credential/header resolution failure that happened before an
// HTTP request could be made. HTTP responses, including non-2xx responses, are
// returned through HelixResponse instead.
type AuthError struct {
	Kind    string
	Status  int
	Message string
}

func (e *AuthError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// Client owns Twitch credentials, account cache and Helix requests for one
// worker environment. New performs no I/O.
type Client struct {
	env *platform.Env

	store userStore

	helixTimeout time.Duration
	tokenTimeout time.Duration
	uuid         func() string
}

var _ platform.Twitch = (*Client)(nil)

// New returns a lazy Twitch client bound to env.
func New(env *platform.Env) *Client {
	return &Client{
		env:          env,
		helixTimeout: defaultHelixTimeout,
		tokenTimeout: defaultTokenTimeout,
	}
}

func ensureContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (c *Client) vars() platform.Vars {
	if c != nil && c.env != nil && c.env.Vars != nil {
		return c.env.Vars
	}
	return platform.OSVars{}
}

func (c *Client) clientID() string {
	return c.vars().Get("CLIENT_ID")
}

func (c *Client) now() time.Time {
	if c != nil && c.env != nil && c.env.Clock != nil {
		return c.env.Clock.Now()
	}
	return time.Now()
}

func (c *Client) nowUnix() int64 {
	return c.now().Unix()
}

func (c *Client) sleep(ctx context.Context, delay time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	if c != nil && c.env != nil && c.env.Clock != nil {
		return c.env.Clock.Sleep(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) httpDoer() (platform.Doer, error) {
	if c == nil || c.env == nil || c.env.HTTP == nil {
		return nil, errors.New("twitch: http client is not configured")
	}
	return c.env.HTTP, nil
}

func (c *Client) cacheClient(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if c == nil || c.env == nil || c.env.Cache == nil {
		return nil, errors.New("twitch: cache client is not configured")
	}
	client, err := c.env.Cache.Client(ensureContext(ctx), caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("twitch: cache client is nil")
	}
	return client, nil
}

func (c *Client) log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) {
	if c == nil || c.env == nil || c.env.Log == nil {
		return
	}
	_ = c.env.Log.Log(ensureContext(ctx), level, worker, message, fields, opt)
}

func (c *Client) consoleError(ctx context.Context, message string, err error) {
	fields := map[string]any{}
	if err != nil {
		fields["error"] = err.Error()
	}
	c.log(ctx, platform.LogLevelError, "", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func (c *Client) newUUIDValue() string {
	if c != nil && c.uuid != nil {
		return c.uuid()
	}
	return newUUID()
}

func newUUID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableInt(value int) any {
	if value == 0 {
		return nil
	}
	return value
}

func int64Ptr(value int64) *int64 {
	copy := value
	return &copy
}

func marshalJSONNoEscape(value any) ([]byte, error) {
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

func isoTimestamp(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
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
		return typed != 0 && !(typed != typed)
	case float32:
		return typed != 0 && !(typed != typed)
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
	default:
		return true
	}
}

func parseJavaScriptInt(raw string) (int64, bool) {
	trimmed := strings.TrimLeftFunc(raw, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', '\v', '\f':
			return true
		default:
			return false
		}
	})
	if trimmed == "" {
		return 0, false
	}
	index := 0
	negative := false
	if trimmed[0] == '+' || trimmed[0] == '-' {
		negative = trimmed[0] == '-'
		index++
	}
	start := index
	for index < len(trimmed) && trimmed[index] >= '0' && trimmed[index] <= '9' {
		index++
	}
	if index == start {
		return 0, false
	}
	parsed, err := strconv.ParseInt(trimmed[start:index], 10, 64)
	if err != nil {
		return 0, false
	}
	if negative {
		parsed = -parsed
	}
	return parsed, true
}

func isAccessTokenUsable(token, expiresAt string, skewSeconds, nowSeconds int64) bool {
	if token == "" {
		return false
	}
	expiration, ok := parseJavaScriptInt(expiresAt)
	if !ok {
		return false
	}
	return nowSeconds < expiration-skewSeconds
}

func numberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func asInt64(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int16:
		return int64(typed), true
	case int8:
		return int64(typed), true
	case uint64:
		if typed > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(typed), true
	case float64:
		if typed != typed || typed > float64(1<<62) || typed < -float64(1<<62) {
			return 0, false
		}
		return int64(typed), true
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

// authHeader is the exact header set used by header.ts.
type authHeader struct {
	ClientID      string
	Authorization string
	ContentType   string
}

func (h authHeader) apply(req *http.Request) {
	req.Header.Set("Client-Id", h.ClientID)
	req.Header.Set("Authorization", h.Authorization)
	req.Header.Set("Content-Type", h.ContentType)
}

func (h authHeader) mapValue() map[string]string {
	return map[string]string{
		"Client-Id":     h.ClientID,
		"Authorization": h.Authorization,
		"Content-Type":  h.ContentType,
	}
}
