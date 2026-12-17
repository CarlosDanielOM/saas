package twitch

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/core"
)

const (
	refreshMaxAttempts = 3
	oauthTimeout       = 15 * time.Second
	defaultExpiresIn   = 7200
)

var refreshRetryBackoff = []time.Duration{400 * time.Millisecond, 900 * time.Millisecond}

// Refresh outcomes (RefreshFailureKind plus success).
const (
	refreshSuccess       = "success"
	refreshTransient     = "transient_failure"
	refreshPermanent     = "permanent_failure"
	invalidRefreshReason = "Invalid refresh token"
)

// Twitch messages that mean the refresh token can never work again.
var permanentRefreshFragments = []string{
	"invalid refresh token",
	"invalid refresh",
	"invalid grant",
	"authorization grant is invalid",
	"revoked",
	"authorization has been revoked",
}

type refreshContext struct {
	endpoint string
	url      string
	caller   string
}

type refreshResult struct {
	token        Secret
	refreshToken Secret
	expiresIn    float64
	kind         string
	status       int
	message      string
}

func (c *Client) oauthTokenURL() string { return c.oauthBase + "/token" }

func (c *Client) postForm(ctx context.Context, form url.Values) (*Response, error) {
	header := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	return c.do(ctx, http.MethodPost, c.oauthTokenURL(), header, []byte(form.Encode()), oauthTimeout)
}

// refreshFailureMessage joins message, error_description and error.
func refreshFailureMessage(payload map[string]any) string {
	var values []string
	for _, key := range []string{"message", "error_description", "error"} {
		if s, ok := payload[key].(string); ok && jsTrim(s) != "" {
			values = append(values, s)
		}
	}
	return strings.Join(values, " | ")
}

func isPermanentRefreshFailure(status int, payload map[string]any) bool {
	if status != 400 && status != 401 {
		return false
	}
	message := strings.ToLower(refreshFailureMessage(payload))
	for _, fragment := range permanentRefreshFragments {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// refreshTwitchToken is tokens.ts refreshTwitchToken: three attempts on
// network errors and 5xx, permanent/transient classification,
// compare-before-invalidate, then Mongo and cache writes.
func (c *Client) refreshTwitchToken(ctx context.Context, refreshToken Secret, userID string, rc refreshContext) refreshResult {
	res, err := c.refreshTwitchTokenOnce(ctx, refreshToken, userID, rc)
	if err != nil {
		c.record(ctx, levelError, toBoth, userID, core.Fields{
			"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_exception",
			"reason": c.scrubSecrets(errText(err), refreshToken), "endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
		})
		return refreshResult{kind: refreshTransient, message: c.scrubSecrets(errText(err), refreshToken)}
	}
	return res
}

func (c *Client) scrubSecrets(text string, extra ...Secret) string {
	secrets := []string{c.getVar("CLIENT_SECRET")}
	for _, s := range extra {
		secrets = append(secrets, s.Reveal())
	}
	return scrub(text, secrets...)
}

func (c *Client) refreshTwitchTokenOnce(ctx context.Context, refreshToken Secret, userID string, rc refreshContext) (refreshResult, error) {
	store, err := c.kvFor(ctx, "Tokens")
	if err != nil {
		return refreshResult{}, err
	}
	form := url.Values{
		"client_id":     {c.clientID()},
		"client_secret": {c.getVar("CLIENT_SECRET")},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken.Reveal()},
	}
	var response *Response
	for attempt := 0; attempt < refreshMaxAttempts; attempt++ {
		response, err = c.postForm(ctx, form)
		if err != nil {
			response = nil
			if ctx.Err() != nil {
				return refreshResult{}, ctx.Err()
			}
			c.record(ctx, levelWarn, toBoth, userID, core.Fields{
				"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_attempt_failed",
				"attempt": attempt + 1, "maxAttempts": refreshMaxAttempts, "reason": c.scrubSecrets(errText(err), refreshToken),
				"willRetry": attempt < refreshMaxAttempts-1, "endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
			})
		}
		retryable := response == nil || response.Status >= 500
		if !retryable || attempt == refreshMaxAttempts-1 {
			break
		}
		if err := c.sleep(ctx, refreshRetryBackoff[min(attempt, len(refreshRetryBackoff)-1)]); err != nil {
			return refreshResult{}, err
		}
	}
	if response == nil {
		c.record(ctx, levelError, toBoth, userID, core.Fields{
			"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_failed",
			"reason": "network_error_after_retries", "attempts": refreshMaxAttempts,
			"endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
		})
		return refreshResult{kind: refreshTransient, message: "Network error while refreshing Twitch token"}, nil
	}

	payload := map[string]any{}
	if len(response.Body) != 0 {
		var decoded any
		if err := json.Unmarshal(response.Body, &decoded); err != nil {
			c.record(ctx, levelError, toBoth, userID, core.Fields{
				"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_failed",
				"reason": "unparseable_refresh_response", "status": response.Status,
				"endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
			})
			return refreshResult{kind: refreshTransient, status: response.Status, message: "Failed to parse Twitch token refresh response"}, nil
		}
		if obj, ok := decoded.(map[string]any); ok {
			payload = obj
		}
	}

	if !response.OK() || jsTruthy(payload["error"]) {
		// OAuth errors can echo credentials in any field. Only classification
		// and status cross into diagnostics, invalidation and caller errors.
		permanent := isPermanentRefreshFailure(response.Status, payload)
		return c.handleRefreshRejection(ctx, store, response.Status, permanent, refreshToken, userID, rc)
	}

	token, _ := stringValue(payload["access_token"])
	rotated, _ := stringValue(payload["refresh_token"])
	expiresIn, isNumber := payload["expires_in"].(float64)
	if !isNumber {
		expiresIn = defaultExpiresIn
	}
	if token == "" || rotated == "" {
		c.record(ctx, levelError, toBoth, userID, core.Fields{
			"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_failed",
			"reason": "incomplete_payload", "status": response.Status,
			"hasAccessToken": token != "", "hasRefreshToken": rotated != "",
			"endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
		})
		return refreshResult{kind: refreshTransient, status: response.Status, message: "Twitch token refresh returned incomplete payload"}, nil
	}
	return c.storeRefreshedToken(ctx, store, Secret(token), Secret(rotated), expiresIn, userID, rc)
}

func (c *Client) handleRefreshRejection(ctx context.Context, store kv, status int, permanent bool,
	refreshToken Secret, userID string, rc refreshContext) (refreshResult, error) {
	message := "HTTP " + jsNumberString(float64(status))
	kind := refreshTransient
	level := levelWarn
	if permanent {
		message = invalidRefreshReason
		kind, level = refreshPermanent, levelError
	}
	c.record(ctx, level, toBoth, userID, core.Fields{
		"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_rejected",
		"status": status, "failureKind": kind, "reason": message,
		"endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
	})
	failureURL := rc.url
	if failureURL == "" {
		failureURL = c.oauthTokenURL()
	}
	c.cacheOAuthTokenRefreshFailure(ctx, refreshFailure{
		userID: userID, refreshToken: refreshToken, kind: kind, reason: message,
		status: status, endpoint: rc.endpoint, caller: rc.caller, url: failureURL,
	})
	if kind == refreshPermanent {
		// Compare-before-invalidate: a concurrent refresh may already have rotated the token.
		stored, _ := c.refreshTokenByID(ctx, userID)
		if stored != "" && stored != refreshToken {
			dataKey := accountDataKey(userID)
			access, _, err := store.HGet(ctx, dataKey, "access_token")
			if err != nil {
				return refreshResult{}, err
			}
			expiresRaw, _, err := store.HGet(ctx, dataKey, "expires_at")
			if err != nil {
				return refreshResult{}, err
			}
			expiresAt, finite := parseIntJS(expiresRaw)
			now := float64(c.nowSeconds())
			if access != "" && finite && now < expiresAt-60 {
				c.record(ctx, levelInfo, toBoth, userID, core.Fields{
					"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_rotation_detected",
					"reason":                   "refresh token already rotated by a concurrent refresh; returning stored access token",
					"storedSecondsUntilExpiry": expiresAt - now,
					"endpoint":                 nullable(rc.endpoint), "caller": nullable(rc.caller),
				})
				return refreshResult{token: Secret(access), refreshToken: stored, expiresIn: expiresAt - now, kind: refreshSuccess}, nil
			}
			c.record(ctx, levelWarn, toBoth, userID, core.Fields{
				"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_rotation_detected",
				"reason":   "refresh token already rotated but stored access token is not usable; skipping invalidation",
				"endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
			})
			return refreshResult{kind: refreshTransient, status: status,
				message: message + " (stored token already rotated by a concurrent refresh)"}, nil
		}
		if err := c.invalidateStoredTokens(ctx, store, userID, status, rc); err != nil {
			return refreshResult{}, err
		}
	}
	return refreshResult{kind: kind, status: status, message: message}, nil
}

// invalidateStoredTokens wipes both tokens and drops the permission flags.
func (c *Client) invalidateStoredTokens(ctx context.Context, store kv, userID string, status int, rc refreshContext) error {
	users, err := c.usersFor(ctx, "Tokens")
	if err != nil {
		return err
	}
	set := bson.D{
		{Key: "accounts.$.refresh_token", Value: tokenDoc(nil)},
		{Key: "accounts.$.access_token", Value: tokenDoc(nil)},
		{Key: "accounts.$.access_token_expires_at", Value: nil},
		{Key: "accounts.$.has_permissions", Value: false},
		{Key: "accounts.$.up_to_date_permissions", Value: false},
	}
	if err := users.UpdateAccount(ctx, userID, set, c.now()); err != nil {
		return err
	}
	if err := store.HSet(ctx, accountDataKey(userID),
		"access_token", "", "refresh_token", "", "expires_at", "",
		"has_permissions", "false", "up_to_date_permissions", "false"); err != nil {
		return err
	}
	c.record(ctx, levelError, toBoth, userID, core.Fields{
		"function": "invalidateStoredTwitchTokens", "userId": userID, "action": "tokens_invalidated",
		"status": status, "reason": invalidRefreshReason, "endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
		"consequence": "tokens wiped and has_permissions=false; user must reauthorize at domdimabot.com",
	})
	return nil
}

func (c *Client) storeRefreshedToken(ctx context.Context, store kv, token, rotated Secret, expiresIn float64,
	userID string, rc refreshContext) (refreshResult, error) {
	tc, err := c.tokenCipher()
	if err != nil {
		return refreshResult{}, err
	}
	encAccess, err := tc.encrypt(token.Reveal())
	if err != nil {
		return refreshResult{}, err
	}
	encRefresh, err := tc.encrypt(rotated.Reveal())
	if err != nil {
		return refreshResult{}, err
	}
	expiresAt := float64(c.nowSeconds()) + expiresIn
	users, err := c.usersFor(ctx, "Tokens")
	if err != nil {
		return refreshResult{}, err
	}
	exists, err := users.UserExists(ctx, userID)
	if err != nil {
		return refreshResult{}, err
	}
	if !exists {
		c.record(ctx, levelError, toBoth, userID, core.Fields{
			"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_store_failed", "reason": "user_not_found",
			"consequence": "Twitch rotated the refresh token but it could not be stored; the rotated token is LOST and the next refresh will fail with invalid grant",
			"endpoint":    nullable(rc.endpoint), "caller": nullable(rc.caller),
		})
		return refreshResult{kind: refreshTransient, message: "User not found while storing refreshed token"}, nil
	}
	set := bson.D{
		{Key: "accounts.$.refresh_token", Value: tokenDoc(&encRefresh)},
		{Key: "accounts.$.access_token", Value: tokenDoc(&encAccess)},
		{Key: "accounts.$.access_token_expires_at", Value: bsonNumber(expiresAt)},
		{Key: "accounts.$.has_permissions", Value: true},
		{Key: "accounts.$.up_to_date_permissions", Value: true},
	}
	if err := users.UpdateAccount(ctx, userID, set, c.now()); err != nil {
		return refreshResult{}, err
	}
	if err := store.HSet(ctx, accountDataKey(userID),
		"access_token", token.Reveal(), "refresh_token", rotated.Reveal(), "expires_at", jsNumberString(expiresAt),
		"has_permissions", "true", "up_to_date_permissions", "true"); err != nil {
		return refreshResult{}, err
	}
	c.record(ctx, levelInfo, toCache, userID, core.Fields{
		"function": "refreshTwitchToken", "userId": userID, "action": "token_refresh_succeeded",
		"expiresIn": expiresIn, "expiresAt": expiresAt, "endpoint": nullable(rc.endpoint), "caller": nullable(rc.caller),
	})
	return refreshResult{token: token, refreshToken: rotated, expiresIn: expiresIn, kind: refreshSuccess}, nil
}

// newAppToken is getNewTwitchAppToken (client_credentials).
func (c *Client) newAppToken(ctx context.Context, store kv) (Secret, error) {
	form := url.Values{
		"client_id":     {c.clientID()},
		"client_secret": {c.getVar("CLIENT_SECRET")},
		"grant_type":    {"client_credentials"},
	}
	response, err := c.postForm(ctx, form)
	if err != nil {
		return "", err
	}
	var payload map[string]any
	if err := response.Decode(&payload); err != nil {
		return "", err
	}
	token, _ := stringValue(payload["access_token"])
	if token == "" {
		c.record(ctx, levelError, toConsole, "", core.Fields{
			"function": "getNewTwitchAppToken", "message": "Error getting new Twitch app token",
			"reason": "app_token_missing", "status": response.Status,
		})
		return "", &TokenError{UserID: "app", Reason: "app_token_missing", Status: response.Status}
	}
	ttl, ok := expiresInSeconds(payload["expires_in"])
	if !ok {
		return "", &TokenError{UserID: "app", Reason: "app_token_expiry_invalid", Status: response.Status}
	}
	if err := store.Set(ctx, appTokenKey, token, ttl); err != nil {
		return "", err
	}
	return Secret(token), nil
}

// expiresInSeconds is a positive integer Number(expires_in), as EX accepts.
func expiresInSeconds(v any) (time.Duration, bool) {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case string:
		parsed, err := json.Number(strings.TrimSpace(x)).Float64()
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if f <= 0 || f != math.Trunc(f) || f > math.MaxInt32 {
		return 0, false
	}
	return time.Duration(f) * time.Second, true
}
