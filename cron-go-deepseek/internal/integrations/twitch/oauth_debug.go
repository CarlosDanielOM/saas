package twitch

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

const (
	oauthAPIFailurePrefix           = "oauth:failures:api:"
	oauthTokenRefreshFailurePrefix  = "oauth:failures:token_refresh:"
	oauthDebugCacheTTL              = 86400 * time.Second
	oauthRefreshTokenPrefixMaxRunes = 8
)

// oauthAPIFailureRecord matches OAuthAPIFailureData from oauth_debug_cache.ts.
type oauthAPIFailureRecord struct {
	Timestamp      string            `json:"timestamp"`
	Endpoint       string            `json:"endpoint"`
	URL            string            `json:"url"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers"`
	ClientID       string            `json:"clientId"`
	ResponseStatus int               `json:"responseStatus"`
	ResponseBody   string            `json:"responseBody"`
	Worker         string            `json:"worker,omitempty"`
	Operation      string            `json:"operation,omitempty"`
	ChannelID      string            `json:"channelID,omitempty"`
	Context        map[string]any    `json:"context,omitempty"`
}

// oauthTokenRefreshFailureRecord matches OAuthTokenRefreshFailureData.
type oauthTokenRefreshFailureRecord struct {
	Timestamp          string `json:"timestamp"`
	UserID             string `json:"userID"`
	RefreshTokenPrefix string `json:"refreshTokenPrefix"`
	FailureKind        string `json:"failureKind"`
	FailureReason      string `json:"failureReason"`
	Status             int    `json:"status"`
	ResponseBody       string `json:"responseBody"`
	Endpoint           string `json:"endpoint"`
	Caller             string `json:"caller,omitempty"`
	URL                string `json:"url"`
}

func sanitizeAuthorizationHeader(headerValue string) string {
	if strings.HasPrefix(headerValue, "Bearer ") {
		token := headerValue[7:]
		if strings.HasPrefix(token, "<token_length:") && strings.HasSuffix(token, ">") {
			return headerValue
		}
		return "Bearer <token_length:" + strconv.Itoa(utf8.RuneCountInString(token)) + ">"
	}
	return headerValue
}

func sanitizeHeaders(headers map[string]string) map[string]string {
	if headers == nil {
		return map[string]string{}
	}
	sanitized := make(map[string]string, len(headers))
	for key, value := range headers {
		if strings.EqualFold(key, "authorization") {
			sanitized[key] = sanitizeAuthorizationHeader(value)
		} else {
			sanitized[key] = value
		}
	}
	return sanitized
}

// sanitizeDiagnosticURL drops credentials and request-specific query/fragment
// data before an OAuth diagnostic record is persisted. Only the scheme, host
// and path remain useful for debugging.
func sanitizeDiagnosticURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String()
}

func (c *Client) cacheOAuthAPIFailure(ctx context.Context, record oauthAPIFailureRecord) {
	cache, err := c.cacheClient(ctx, "OAuthDebug")
	if err != nil {
		c.consoleError(ctx, "Failed to cache OAuth API failure:", err)
		return
	}
	// OAuth diagnostics never keep raw provider responses or request query
	// credentials; bodies may echo tokens and queries may carry secrets.
	record.URL = sanitizeDiagnosticURL(record.URL)
	record.Headers = sanitizeHeaders(record.Headers)
	record.ResponseBody = ""
	payload, err := wire.MarshalJSON(record)
	if err != nil {
		c.consoleError(ctx, "Failed to cache OAuth API failure:", err)
		return
	}
	key := oauthAPIFailurePrefix + strconv.FormatInt(c.now().UnixMilli(), 10)
	if err := cache.Set(ctx, key, string(payload), oauthDebugCacheTTL).Err(); err != nil {
		c.consoleError(ctx, "Failed to cache OAuth API failure:", err)
	}
}

func (c *Client) cacheOAuthTokenRefreshFailure(ctx context.Context, record oauthTokenRefreshFailureRecord) {
	cache, err := c.cacheClient(ctx, "OAuthDebug")
	if err != nil {
		c.consoleError(ctx, "Failed to cache OAuth token refresh failure:", err)
		return
	}
	// Never persist raw OAuth token responses or credentials in URLs. Preserve
	// the provider's failure reason, which is safe metadata for debugging.
	record.URL = sanitizeDiagnosticURL(record.URL)
	record.ResponseBody = ""
	record.RefreshTokenPrefix = doc.LimitRunes(record.RefreshTokenPrefix, oauthRefreshTokenPrefixMaxRunes)
	payload, err := wire.MarshalJSON(record)
	if err != nil {
		c.consoleError(ctx, "Failed to cache OAuth token refresh failure:", err)
		return
	}
	key := oauthTokenRefreshFailurePrefix + strconv.FormatInt(c.now().UnixMilli(), 10)
	if err := cache.Set(ctx, key, string(payload), oauthDebugCacheTTL).Err(); err != nil {
		c.consoleError(ctx, "Failed to cache OAuth token refresh failure:", err)
	}
}
