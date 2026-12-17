package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	// RefreshResult kinds.
	RefreshKindSuccess          = "success"
	RefreshKindTransientFailure = "transient_failure"
	RefreshKindPermanentFailure = "permanent_failure"
)

// RefreshContext mirrors RefreshContext in tokens.ts. Endpoint is
// "token_refresh" for account token refreshes; Caller is the origin name.
type RefreshContext struct {
	Endpoint string
	URL      string
	Caller   string
}

// RefreshResult mirrors RefreshTwitchTokenResult in tokens.ts.
type RefreshResult struct {
	Token        string
	RefreshToken string
	ExpiresIn    *int64
	Kind         string
	Status       int
	Message      string
}

func (c *Client) postOAuthToken(ctx context.Context, form url.Values) (int, string, error) {
	doer, err := c.httpDoer()
	if err != nil {
		return 0, "", err
	}
	timeout := defaultTokenTimeout
	if c != nil && c.tokenTimeout > 0 {
		timeout = c.tokenTimeout
	}
	requestContext, cancel := context.WithTimeout(ensureContext(ctx), timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, oauthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := doer.Do(request)
	if err != nil {
		return 0, "", err
	}
	if response == nil {
		return 0, "", errors.New("twitch: oauth response is nil")
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	var raw []byte
	if response.Body != nil {
		raw, err = io.ReadAll(io.LimitReader(response.Body, maxTokenResponseBytes+1))
		if err != nil {
			return 0, "", err
		}
		if len(raw) > maxTokenResponseBytes {
			return 0, "", errors.New("twitch: oauth response exceeds limit")
		}
	}
	return response.StatusCode, string(raw), nil
}

func (c *Client) getNewTwitchAppToken(ctx context.Context) (map[string]any, error) {
	ctx = ensureContext(ctx)
	cache, err := c.cacheClient(ctx, "Tokens")
	if err != nil {
		c.consoleError(ctx, "Error getting new Twitch app token internal error:", err)
		return nil, err
	}
	form := url.Values{}
	form.Set("client_id", c.vars().Get("CLIENT_ID"))
	form.Set("client_secret", c.vars().Get("CLIENT_SECRET"))
	form.Set("grant_type", "client_credentials")
	_, responseText, err := c.postOAuthToken(ctx, form)
	if err != nil {
		c.consoleError(ctx, "Error getting new Twitch app token internal error:", err)
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(responseText), &payload); err != nil {
		c.consoleError(ctx, "Error getting new Twitch app token internal error:", err)
		return nil, err
	}
	token, tokenOK := doc.Get(payload, "access_token").(string)
	if !tokenOK || token == "" {
		message := doc.LimitRunes(doc.String(payload, "message"), 200)
		c.log(ctx, platform.LogLevelError, "", "Error getting new Twitch app token", map[string]any{
			"twitchMessage": message,
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		return nil, errors.New("Error getting new Twitch app token")
	}
	expiresIn, expiresOK := platform.NumberValue(doc.Get(payload, "expires_in"))
	if !expiresOK || math.IsNaN(expiresIn) || math.IsInf(expiresIn, 0) || expiresIn <= 0 {
		err := errors.New("invalid Twitch app token expires_in")
		c.consoleError(ctx, "Error getting new Twitch app token internal error:", err)
		return nil, err
	}
	ttl := time.Duration(expiresIn * float64(time.Second))
	if err := cache.Set(ctx, "app:twitch:token", token, ttl).Err(); err != nil {
		c.consoleError(ctx, "Error getting new Twitch app token internal error:", err)
		return nil, err
	}
	return payload, nil
}

func (c *Client) getAppToken(ctx context.Context) (string, error) {
	ctx = ensureContext(ctx)
	fail := func(err error) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", nil
	}
	cache, err := c.cacheClient(ctx, "Tokens")
	if err != nil {
		c.consoleError(ctx, "Error getting twitch app token:", err)
		return fail(err)
	}
	token, err := cache.Get(ctx, "app:twitch:token").Result()
	if err == nil && token != "" {
		return token, nil
	}
	if err != nil && !errors.Is(err, redis.Nil) {
		c.consoleError(ctx, "Error getting twitch app token:", err)
		return fail(err)
	}
	payload, err := c.getNewTwitchAppToken(ctx)
	if err != nil {
		return fail(err)
	}
	token, _ = payload["access_token"].(string)
	if token == "" {
		return fail(errors.New("Failed to get Twitch app token"))
	}
	expiresIn, ok := platform.NumberValue(payload["expires_in"])
	if !ok || math.IsNaN(expiresIn) || math.IsInf(expiresIn, 0) || expiresIn <= 0 {
		err := errors.New("invalid Twitch app token expires_in")
		c.consoleError(ctx, "Error getting twitch app token:", err)
		return fail(err)
	}
	if err := cache.Set(ctx, "app:twitch:token", token, time.Duration(expiresIn*float64(time.Second))).Err(); err != nil {
		c.consoleError(ctx, "Error getting twitch app token:", err)
		return fail(err)
	}
	return token, nil
}

// GetAppToken returns the cached app token, fetching it when missing.
func (c *Client) GetAppToken(ctx context.Context) (string, error) {
	return c.getAppToken(ensureContext(ctx))
}

func (c *Client) getBotToken(ctx context.Context) (string, error) {
	ctx = ensureContext(ctx)
	token, err := c.getAccountToken(ctx, BotAccountID, twitchAccountType, "", "getBotToken")
	if err != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if token != "" {
		cache, cacheErr := c.cacheClient(ctx, "Tokens")
		if cacheErr != nil {
			c.log(ctx, platform.LogLevelError, "", "getBotToken", map[string]any{
				"function": "getBotToken",
				"userId":   BotAccountID,
				"action":   "bot_token_exception",
				"reason":   cacheErr.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: BotAccountID})
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", nil
		}
		if setErr := cache.HSet(ctx, "app:twitch:bot", "access_token", token).Err(); setErr != nil {
			c.log(ctx, platform.LogLevelError, "", "getBotToken", map[string]any{
				"function": "getBotToken",
				"userId":   BotAccountID,
				"action":   "bot_token_exception",
				"reason":   setErr.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: BotAccountID})
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", nil
		}
		return token, nil
	}
	c.log(ctx, platform.LogLevelError, "", "getBotToken", map[string]any{
		"function": "getBotToken",
		"userId":   BotAccountID,
		"action":   "bot_token_unavailable",
		"reason":   "getAccountTokenById returned null for the bot account; bot-executed features (moderation, clips, shoutouts) will fail until the bot reauthorizes",
	}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: BotAccountID})
	return "", nil
}

// GetBotToken returns the bot account token and mirrors its app:twitch:bot
// cache write.
func (c *Client) GetBotToken(ctx context.Context) (string, error) {
	return c.getBotToken(ensureContext(ctx))
}

func (c *Client) resolveAppHeader(ctx context.Context) (authHeader, error) {
	token, err := c.getAppToken(ctx)
	if ctx.Err() != nil {
		return authHeader{}, ctx.Err()
	}
	if err != nil || token == "" {
		return authHeader{}, &AuthError{
			Kind:    platform.TwitchAuthApp,
			Status:  500,
			Message: "Failed to get Twitch app token",
		}
	}
	return authHeader{
		ClientID:      c.clientID(),
		Authorization: "Bearer " + token,
		ContentType:   "application/json",
	}, nil
}

func (c *Client) resolveBotHeader(ctx context.Context) (authHeader, error) {
	token, err := c.getBotToken(ctx)
	if ctx.Err() != nil {
		return authHeader{}, ctx.Err()
	}
	if err != nil || token == "" {
		return authHeader{}, &AuthError{
			Kind:    platform.TwitchAuthBot,
			Status:  403,
			Message: "Bot's account does not have the permissions required",
		}
	}
	return authHeader{
		ClientID:      c.clientID(),
		Authorization: "Bearer " + token,
		ContentType:   "application/json",
	}, nil
}

func (c *Client) resolveStreamerHeader(ctx context.Context, streamerID, rejectedAccessToken string) (authHeader, error) {
	streamer, err := c.GetTwitchAccountByID(ctx, streamerID)
	if ctx.Err() != nil {
		return authHeader{}, ctx.Err()
	}
	if err != nil || streamer == nil {
		c.log(ctx, platform.LogLevelDebug, "", "Streamer not found", map[string]any{
			"function":   "getTwitchStreamerHeaderById",
			"streamerId": streamerID,
			"error":      "Streamer not found",
		}, platform.LogOptions{Destination: platform.LogDestinationCache})
		return authHeader{}, &AuthError{
			Kind:    platform.TwitchAuthStreamer,
			Status:  403,
			Message: fmt.Sprintf("[⚠️] Streamer not found for ID: %s [/⚠️]", streamerID),
		}
	}
	if !streamer.hasValidPermissions() {
		c.log(ctx, platform.LogLevelDebug, "", "No permissions", map[string]any{
			"function":        "getTwitchStreamerHeaderById",
			"streamerId":      streamerID,
			"error":           "No permissions",
			"has_permissions": streamer.HasPermissions,
		}, platform.LogOptions{Destination: platform.LogDestinationCache})
		return authHeader{}, &AuthError{
			Kind:    platform.TwitchAuthStreamer,
			Status:  403,
			Message: "[⚠️] Streamer does not have valid permissions to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]",
		}
	}
	accessToken, err := c.getAccountToken(ctx, streamerID, twitchAccountType, rejectedAccessToken, "getTwitchStreamerHeaderById")
	if ctx.Err() != nil {
		return authHeader{}, ctx.Err()
	}
	if err != nil || accessToken == "" {
		c.log(ctx, platform.LogLevelDebug, "", "Failed to get access token (refresh may have failed)", map[string]any{
			"function":   "getTwitchStreamerHeaderById",
			"streamerId": streamerID,
			"error":      "Failed to get access token (refresh may have failed)",
		}, platform.LogOptions{Destination: platform.LogDestinationCache})
		return authHeader{}, &AuthError{
			Kind:    platform.TwitchAuthStreamer,
			Status:  403,
			Message: "[⚠️] Streamer does not have valid permissions token to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]",
		}
	}
	c.log(ctx, platform.LogLevelDebug, "", "Success", map[string]any{
		"function":    "getTwitchStreamerHeaderById",
		"streamerId":  streamerID,
		"success":     true,
		"tokenLength": utf8.RuneCountInString(accessToken),
	}, platform.LogOptions{Destination: platform.LogDestinationCache})
	return authHeader{
		ClientID:      c.clientID(),
		Authorization: "Bearer " + accessToken,
		ContentType:   "application/json",
	}, nil
}

func headerMap(header authHeader) map[string]string {
	return header.mapValue()
}

// AppHeader resolves the app header used by Helix calls.
func (c *Client) AppHeader(ctx context.Context) (map[string]string, error) {
	header, err := c.resolveAppHeader(ensureContext(ctx))
	if err != nil {
		return nil, err
	}
	return headerMap(header), nil
}

// BotHeader resolves the bot account header.
func (c *Client) BotHeader(ctx context.Context) (map[string]string, error) {
	header, err := c.resolveBotHeader(ensureContext(ctx))
	if err != nil {
		return nil, err
	}
	return headerMap(header), nil
}

// StreamerHeader resolves a streamer header, refreshing with rejectedAccessToken
// when supplied.
func (c *Client) StreamerHeader(ctx context.Context, streamerID, rejectedAccessToken string) (map[string]string, error) {
	header, err := c.resolveStreamerHeader(ensureContext(ctx), streamerID, rejectedAccessToken)
	if err != nil {
		return nil, err
	}
	return headerMap(header), nil
}

// ModeratorHeader resolves the moderator header. Moderation actions always use
// the bot credential and bot account, never the requesting chatter/streamer.
func (c *Client) ModeratorHeader(ctx context.Context, channelID, moderatorID string) (map[string]string, error) {
	_ = channelID
	_ = moderatorID
	header, err := c.resolveBotHeader(ensureContext(ctx))
	if err != nil {
		return nil, err
	}
	return headerMap(header), nil
}

func refreshFailureMessage(payload map[string]any) string {
	values := make([]string, 0, 3)
	for _, key := range []string{"message", "error_description", "error"} {
		value := doc.String(payload, key)
		if strings.TrimSpace(value) != "" {
			values = append(values, value)
		}
	}
	return strings.Join(values, " | ")
}

func isPermanentRefreshFailure(status int, payload map[string]any) bool {
	if status != 400 && status != 401 {
		return false
	}
	message := strings.ToLower(refreshFailureMessage(payload))
	for _, fragment := range []string{
		"invalid refresh token",
		"invalid refresh",
		"invalid grant",
		"authorization grant is invalid",
		"revoked",
		"authorization has been revoked",
	} {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}

func (c *Client) logRefreshException(ctx context.Context, userID string, rc RefreshContext, err error) {
	c.log(ctx, platform.LogLevelError, "", "refreshTwitchToken", map[string]any{
		"function": "refreshTwitchToken",
		"userId":   userID,
		"action":   "token_refresh_exception",
		"reason":   err.Error(),
		"endpoint": nullableString(rc.Endpoint),
		"caller":   nullableString(rc.Caller),
	}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
}

func (c *Client) invalidateStoredTwitchTokens(ctx context.Context, userID string, rc RefreshContext, status int, message string) error {
	cache, err := c.cacheClient(ctx, "Tokens")
	if err != nil {
		return err
	}
	if err := c.userStore().InvalidateAccountTokens(ctx, userID); err != nil {
		return err
	}
	if err := cache.HSet(ctx,
		accountDataKey(twitchAccountType, userID),
		"access_token", "",
		"refresh_token", "",
		"expires_at", "",
		"has_permissions", "false",
		"up_to_date_permissions", "false",
	).Err(); err != nil {
		return err
	}
	c.log(ctx, platform.LogLevelError, "", "invalidateStoredTwitchTokens", map[string]any{
		"function":    "invalidateStoredTwitchTokens",
		"userId":      userID,
		"action":      "tokens_invalidated",
		"status":      nullableInt(status),
		"reason":      nullableString(message),
		"endpoint":    nullableString(rc.Endpoint),
		"caller":      nullableString(rc.Caller),
		"consequence": "tokens wiped and has_permissions=false; user must reauthorize at domdimabot.com",
	}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
	return nil
}

// RefreshTwitchToken mirrors refreshTwitchToken from tokens.ts.
func (c *Client) RefreshTwitchToken(ctx context.Context, refreshToken, userID string, rc RefreshContext) (RefreshResult, error) {
	ctx = ensureContext(ctx)
	result, err := c.refreshTwitchToken(ctx, refreshToken, userID, rc)
	if err != nil {
		c.logRefreshException(ctx, userID, rc, err)
		if ctx.Err() != nil {
			return RefreshResult{}, ctx.Err()
		}
		return RefreshResult{
			Kind:    RefreshKindTransientFailure,
			Message: err.Error(),
		}, nil
	}
	return result, nil
}

func (c *Client) refreshTwitchToken(ctx context.Context, refreshToken, userID string, rc RefreshContext) (RefreshResult, error) {
	ctx = ensureContext(ctx)
	cache, err := c.cacheClient(ctx, "Tokens")
	if err != nil {
		return RefreshResult{}, err
	}
	form := url.Values{}
	form.Set("client_id", c.vars().Get("CLIENT_ID"))
	form.Set("client_secret", c.vars().Get("CLIENT_SECRET"))
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)

	var responseStatus int
	var responseText string
	hasResponse := false
	for attempt := 0; attempt < refreshMaxAttempts; attempt++ {
		status, text, requestErr := c.postOAuthToken(ctx, form)
		if requestErr != nil {
			hasResponse = false
			responseText = ""
			willRetry := attempt < refreshMaxAttempts-1
			c.log(ctx, platform.LogLevelWarn, "", "refreshTwitchToken", map[string]any{
				"function":    "refreshTwitchToken",
				"userId":      userID,
				"action":      "token_refresh_attempt_failed",
				"attempt":     attempt + 1,
				"maxAttempts": refreshMaxAttempts,
				"reason":      requestErr.Error(),
				"willRetry":   willRetry,
				"endpoint":    nullableString(rc.Endpoint),
				"caller":      nullableString(rc.Caller),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
			if ctx.Err() != nil {
				return RefreshResult{}, ctx.Err()
			}
		} else {
			responseStatus = status
			responseText = text
			hasResponse = true
		}
		retryable := !hasResponse || responseStatus >= 500
		if !retryable || attempt == refreshMaxAttempts-1 {
			break
		}
		backoff := 900 * time.Millisecond
		if attempt < len(refreshRetryBackoffs) {
			backoff = refreshRetryBackoffs[attempt]
		}
		if err := c.sleep(ctx, backoff); err != nil {
			return RefreshResult{}, err
		}
	}
	if !hasResponse {
		c.log(ctx, platform.LogLevelError, "", "refreshTwitchToken", map[string]any{
			"function": "refreshTwitchToken",
			"userId":   userID,
			"action":   "token_refresh_failed",
			"reason":   "network_error_after_retries",
			"attempts": refreshMaxAttempts,
			"endpoint": nullableString(rc.Endpoint),
			"caller":   nullableString(rc.Caller),
		}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
		return RefreshResult{
			Kind:    RefreshKindTransientFailure,
			Message: "Network error while refreshing Twitch token",
		}, nil
	}

	payload := map[string]any{}
	if responseText != "" {
		if parseErr := json.Unmarshal([]byte(responseText), &payload); parseErr != nil {
			c.log(ctx, platform.LogLevelError, "", "refreshTwitchToken", map[string]any{
				"function":   "refreshTwitchToken",
				"userId":     userID,
				"action":     "token_refresh_failed",
				"reason":     "unparseable_refresh_response",
				"parseError": parseErr.Error(),
				"status":     responseStatus,
				"endpoint":   nullableString(rc.Endpoint),
				"caller":     nullableString(rc.Caller),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
			return RefreshResult{
				Kind:    RefreshKindTransientFailure,
				Status:  responseStatus,
				Message: "Failed to parse Twitch token refresh response",
			}, nil
		}
	}

	hasOAuthError := responseStatus < 200 || responseStatus >= 300 || platform.JSTruthy(doc.Get(payload, "error"))
	if hasOAuthError {
		message := refreshFailureMessage(payload)
		if message == "" {
			message = fmt.Sprintf("HTTP %d", responseStatus)
		}
		failureKind := RefreshKindTransientFailure
		if isPermanentRefreshFailure(responseStatus, payload) {
			failureKind = RefreshKindPermanentFailure
		}
		var twitchError any
		if value, ok := doc.Get(payload, "error").(string); ok {
			twitchError = value
		}
		fields := map[string]any{
			"function":    "refreshTwitchToken",
			"userId":      userID,
			"action":      "token_refresh_rejected",
			"status":      responseStatus,
			"failureKind": failureKind,
			"reason":      message,
			"twitchError": twitchError,
			"endpoint":    nullableString(rc.Endpoint),
			"caller":      nullableString(rc.Caller),
		}
		level := platform.LogLevelWarn
		if failureKind == RefreshKindPermanentFailure {
			level = platform.LogLevelError
		}
		c.log(ctx, level, "", "refreshTwitchToken", fields, platform.LogOptions{
			Destination: platform.LogDestinationBoth,
			ChannelID:   userID,
		})
		endpoint := rc.Endpoint
		if endpoint == "" {
			endpoint = "unknown"
		}
		requestURL := rc.URL
		if requestURL == "" {
			requestURL = oauthTokenURL
		}
		c.cacheOAuthTokenRefreshFailure(ctx, oauthTokenRefreshFailureRecord{
			Timestamp:          wire.FormatISO(c.now()),
			UserID:             userID,
			RefreshTokenPrefix: doc.LimitRunes(refreshToken, oauthRefreshTokenPrefixMaxRunes),
			FailureKind:        failureKind,
			FailureReason:      message,
			Status:             responseStatus,
			Endpoint:           endpoint,
			Caller:             rc.Caller,
			URL:                requestURL,
		})
		if failureKind == RefreshKindPermanentFailure {
			storedRefreshToken, storedErr := c.getAccountRefreshToken(ctx, userID, twitchAccountType)
			if storedErr != nil && ctx.Err() != nil {
				return RefreshResult{}, ctx.Err()
			}
			if storedErr == nil && storedRefreshToken != "" && storedRefreshToken != refreshToken {
				result, handled, err := c.rotationDetectedFromCache(ctx, cache, userID, storedRefreshToken, rc, responseStatus, message)
				if err != nil {
					return RefreshResult{}, err
				}
				if handled {
					return result, nil
				}
			}
			persisted, found, persistedErr := c.persistedTwitchTokens(ctx, userID)
			if persistedErr != nil && ctx.Err() != nil {
				return RefreshResult{}, ctx.Err()
			}
			if persistedErr == nil && found && persisted.RefreshToken != "" && persisted.RefreshToken != refreshToken {
				dataKey := accountDataKey(twitchAccountType, userID)
				c.repairCachedTwitchTokens(ctx, cache, dataKey, persisted)
				expiresAt, hasExpiresAt := persisted.ExpiresAt, persisted.HasExpiresAt
				if !hasExpiresAt {
					if raw, err := cache.HGet(ctx, dataKey, "expires_at").Result(); err == nil && raw != "" {
						expiresAt, hasExpiresAt = parseJavaScriptInt(raw)
					}
				}
				nowSeconds := c.nowUnix()
				if persisted.AccessToken != "" && hasExpiresAt && nowSeconds < expiresAt-60 {
					secondsUntilExpiry := expiresAt - nowSeconds
					c.log(ctx, platform.LogLevelInfo, "", "refreshTwitchToken", map[string]any{
						"function":                 "refreshTwitchToken",
						"userId":                   userID,
						"action":                   "token_refresh_rotation_detected",
						"reason":                   "refresh token already rotated by a concurrent refresh; returning stored access token",
						"storedSecondsUntilExpiry": secondsUntilExpiry,
						"endpoint":                 nullableString(rc.Endpoint),
						"caller":                   nullableString(rc.Caller),
					}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
					return RefreshResult{
						Token:        persisted.AccessToken,
						RefreshToken: persisted.RefreshToken,
						ExpiresIn:    int64Ptr(secondsUntilExpiry),
						Kind:         RefreshKindSuccess,
					}, nil
				}
				c.log(ctx, platform.LogLevelWarn, "", "refreshTwitchToken", map[string]any{
					"function": "refreshTwitchToken",
					"userId":   userID,
					"action":   "token_refresh_rotation_detected",
					"reason":   "refresh token already rotated but stored access token is not usable; skipping invalidation",
					"endpoint": nullableString(rc.Endpoint),
					"caller":   nullableString(rc.Caller),
				}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
				return RefreshResult{
					Kind:    RefreshKindTransientFailure,
					Status:  responseStatus,
					Message: message + " (stored token already rotated by a concurrent refresh)",
				}, nil
			}
			if err := c.invalidateStoredTwitchTokens(ctx, userID, rc, responseStatus, message); err != nil {
				if ctx.Err() != nil {
					return RefreshResult{}, ctx.Err()
				}
				return RefreshResult{}, err
			}
		}
		return RefreshResult{
			Kind:    failureKind,
			Status:  responseStatus,
			Message: message,
		}, nil
	}

	token, tokenOK := doc.Get(payload, "access_token").(string)
	refreshTokenValue, refreshOK := doc.Get(payload, "refresh_token").(string)
	expiresIn := 7200.0
	if _, isNumber := doc.Get(payload, "expires_in").(float64); isNumber {
		expiresIn = doc.Float(payload, "expires_in")
	}
	if !tokenOK || token == "" || !refreshOK || refreshTokenValue == "" {
		c.log(ctx, platform.LogLevelError, "", "refreshTwitchToken", map[string]any{
			"function":        "refreshTwitchToken",
			"userId":          userID,
			"action":          "token_refresh_failed",
			"reason":          "incomplete_payload",
			"status":          responseStatus,
			"hasAccessToken":  token != "",
			"hasRefreshToken": refreshTokenValue != "",
			"endpoint":        nullableString(rc.Endpoint),
			"caller":          nullableString(rc.Caller),
		}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
		return RefreshResult{
			Kind:    RefreshKindTransientFailure,
			Status:  responseStatus,
			Message: "Twitch token refresh returned incomplete payload",
		}, nil
	}
	encryptedAccess, err := c.encryptToken(token)
	if err != nil {
		return RefreshResult{}, err
	}
	encryptedRefresh, err := c.encryptToken(refreshTokenValue)
	if err != nil {
		return RefreshResult{}, err
	}
	expiresAt := c.nowUnix() + int64(expiresIn)
	store := c.userStore()
	user, err := store.FindUserByAccountID(ctx, userID, bson.M{"_id": 1})
	if err != nil {
		return RefreshResult{}, err
	}
	if user == nil {
		c.log(ctx, platform.LogLevelError, "", "refreshTwitchToken", map[string]any{
			"function":    "refreshTwitchToken",
			"userId":      userID,
			"action":      "token_refresh_store_failed",
			"reason":      "user_not_found",
			"consequence": "Twitch rotated the refresh token but it could not be stored; the rotated token is LOST and the next refresh will fail with invalid grant",
			"endpoint":    nullableString(rc.Endpoint),
			"caller":      nullableString(rc.Caller),
		}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: userID})
		return RefreshResult{
			Kind:    RefreshKindTransientFailure,
			Message: "User not found while storing refreshed token",
		}, nil
	}
	if err := store.UpdateAccountTokens(ctx, userID, encryptedRefresh, encryptedAccess, expiresAt); err != nil {
		return RefreshResult{}, err
	}
	if err := cache.HSet(ctx,
		accountDataKey(twitchAccountType, userID),
		"access_token", token,
		"refresh_token", refreshTokenValue,
		"expires_at", fmt.Sprintf("%d", expiresAt),
		"has_permissions", "true",
		"up_to_date_permissions", "true",
	).Err(); err != nil {
		// Mongo already stores the rotated pair. Remove any stale cache hash so
		// later reads hydrate the durable tokens instead of retrying the consumed
		// refresh token and possibly invalidating the new pair.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = cache.Del(cleanupCtx, accountDataKey(twitchAccountType, userID)).Err()
		cancel()
		return RefreshResult{}, err
	}
	expiresInSeconds := int64(expiresIn)
	c.log(ctx, platform.LogLevelInfo, "", "refreshTwitchToken", map[string]any{
		"function":  "refreshTwitchToken",
		"userId":    userID,
		"action":    "token_refresh_succeeded",
		"expiresIn": expiresInSeconds,
		"expiresAt": expiresAt,
		"endpoint":  nullableString(rc.Endpoint),
		"caller":    nullableString(rc.Caller),
	}, platform.LogOptions{Destination: platform.LogDestinationCache})
	return RefreshResult{
		Token:        token,
		RefreshToken: refreshTokenValue,
		ExpiresIn:    int64Ptr(expiresInSeconds),
		Kind:         RefreshKindSuccess,
	}, nil
}
