package twitch

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/core"
)

type logLevel string

const (
	levelDebug logLevel = "debug"
	levelInfo  logLevel = "info"
	levelWarn  logLevel = "warn"
	levelError logLevel = "error"
)

// destination mirrors dimabot's logger option: cache, console or both.
type destination int

const (
	toCache destination = iota + 1
	toConsole
	toBoth
)

const (
	logTTL             = 7 * 24 * time.Hour
	oauthFailureTTL    = 24 * time.Hour
	diagnosticsTimeout = 2 * time.Second
	logPlatform        = "twitch"
)

func unixMilliUTC(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// record writes one diagnostic entry like dimabot's logger. Callers never put
// credentials in data; Secret values marshal as "[redacted]".
func (c *Client) record(ctx context.Context, level logLevel, dest destination, channelID string, data core.Fields) {
	if dest == toConsole || dest == toBoth {
		c.console(level, channelID, data)
	}
	if dest == toCache || dest == toBoth {
		c.cacheLog(ctx, level, channelID, data)
	}
}

func (c *Client) console(level logLevel, channelID string, data core.Fields) {
	if c.env == nil || c.env.Log == nil {
		return
	}
	fields := core.Fields{"platform": logPlatform, "caller": c.caller}
	for k, v := range data {
		fields[k] = v
	}
	if channelID != "" {
		fields["channelId"] = channelID
	}
	message := consoleMessage(data)
	switch level {
	case levelError:
		c.env.Log.Error(message, fields)
	case levelWarn:
		c.env.Log.Warn(message, fields)
	default:
		c.env.Log.Info(message, fields)
	}
}

func consoleMessage(data core.Fields) string {
	if s, ok := data["message"].(string); ok && s != "" {
		return s
	}
	parts := []string{"twitch"}
	for _, key := range []string{"function", "operation", "action"} {
		if s, ok := data[key].(string); ok && s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

func (c *Client) diagnosticsContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), diagnosticsTimeout)
}

func (c *Client) cacheLog(ctx context.Context, level logLevel, channelID string, data core.Fields) {
	dctx, cancel := c.diagnosticsContext(ctx)
	defer cancel()
	store, err := c.kvFor(dctx, "logger")
	if err != nil {
		return
	}
	now := c.now()
	entry := map[string]any{
		"data":      data,
		"timestamp": now.UTC().Format("1/2/2006, 3:04:05 PM"),
		"level":     string(level),
		"platform":  logPlatform,
	}
	scope := "global"
	if channelID != "" {
		entry["channelId"] = channelID
		scope = channelID
	}
	raw, err := marshalJSON(entry)
	if err != nil {
		return
	}
	key := fmt.Sprintf("logger:%s:%s:%s:%d-%s", logPlatform, scope, level, now.UnixMilli(), randomBase36(4))
	_ = store.Set(dctx, key, string(raw), logTTL)
}

func randomBase36(n int) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[rand.IntN(len(alphabet))]
	}
	return string(b)
}

// sanitizeHeaders keeps the Authorization scheme and token length only.
func sanitizeHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for key, values := range h {
		value := strings.Join(values, ", ")
		if strings.EqualFold(key, "Authorization") {
			if token, ok := strings.CutPrefix(value, "Bearer "); ok {
				value = fmt.Sprintf("Bearer <token_length:%d>", Secret(token).Len())
			} else {
				value = redactedText
			}
		}
		out[key] = value
	}
	return out
}

// lastPathSegment is new URL(url).pathname.split('/').filter(Boolean).slice(-1)[0].
func lastPathSegment(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "unknown"
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if last := parts[len(parts)-1]; last != "" {
		return last
	}
	return "unknown"
}

type apiFailure struct {
	url, method, worker, operation, channelID string
	headers                                   http.Header
	status                                    int
	body                                      string
	context                                   core.Fields
}

// cacheOAuthAPIFailure is oauth_debug_cache.ts cacheOAuthAPIFailure.
func (c *Client) cacheOAuthAPIFailure(ctx context.Context, f apiFailure) {
	clientID := f.headers.Get("Client-Id")
	if clientID == "" {
		clientID = c.clientID()
	}
	if clientID == "" {
		clientID = "unknown"
	}
	value := map[string]any{
		"timestamp":      isoTime(c.now().UnixMilli()),
		"endpoint":       lastPathSegment(f.url),
		"url":            f.url,
		"method":         f.method,
		"headers":        sanitizeHeaders(f.headers),
		"clientId":       clientID,
		"responseStatus": f.status,
		"responseBody":   f.body,
	}
	if f.worker != "" {
		value["worker"] = f.worker
	}
	if f.operation != "" {
		value["operation"] = f.operation
	}
	if f.channelID != "" {
		value["channelID"] = f.channelID
	}
	if f.context != nil {
		value["context"] = f.context
	}
	c.cacheFailure(ctx, "oauth:failures:api:", value)
}

type refreshFailure struct {
	userID       string
	refreshToken Secret
	kind         string
	reason       string
	status       int
	endpoint     string
	caller       string
	url          string
}

// cacheOAuthTokenRefreshFailure stores a refresh failure for one day. The
// refresh token is recorded as a fingerprint, never as text.
func (c *Client) cacheOAuthTokenRefreshFailure(ctx context.Context, f refreshFailure) {
	endpoint := f.endpoint
	if endpoint == "" {
		endpoint = "unknown"
	}
	value := map[string]any{
		"timestamp":          isoTime(c.now().UnixMilli()),
		"userID":             f.userID,
		"refreshTokenPrefix": f.refreshToken.Fingerprint(),
		"failureKind":        f.kind,
		"failureReason":      f.reason,
		"status":             f.status,
		"responseBody":       redactedText,
		"endpoint":           endpoint,
		"url":                f.url,
	}
	if f.caller != "" {
		value["caller"] = f.caller
	}
	c.cacheFailure(ctx, "oauth:failures:token_refresh:", value)
}

func (c *Client) cacheFailure(ctx context.Context, prefix string, value map[string]any) {
	dctx, cancel := c.diagnosticsContext(ctx)
	defer cancel()
	store, err := c.kvFor(dctx, "OAuthDebug")
	if err != nil {
		return
	}
	raw, err := marshalJSON(value)
	if err != nil {
		return
	}
	_ = store.Set(dctx, fmt.Sprintf("%s%d", prefix, c.now().UnixMilli()), string(raw), oauthFailureTTL)
}
