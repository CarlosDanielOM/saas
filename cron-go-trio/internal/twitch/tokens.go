package twitch

import (
	"context"
	"time"

	"dimacron/internal/core"
)

const (
	refreshLockTTL       = 5000 * time.Millisecond
	refreshWaitTimeout   = 4500 * time.Millisecond
	refreshWaitPoll      = 150 * time.Millisecond
	tokenExpirySkew      = 300
	concurrentExpirySkew = 60
	appTokenKey          = "app:twitch:token"
	botTokenKey          = "app:twitch:bot"
	tokenRefreshURL      = "https://id.twitch.tv/oauth2/token"
)

func refreshLockKey(id string) string { return "locks:refresh:twitch:" + id }

// isAccessTokenUsable: a token whose expiry is more than skew seconds away.
func (c *Client) isAccessTokenUsable(token, expiresAtRaw string, skew int64) bool {
	if token == "" {
		return false
	}
	expiration, ok := parseIntJS(expiresAtRaw)
	if !ok {
		return false
	}
	return float64(c.nowSeconds()) < expiration-float64(skew)
}

// AccessToken is getAccountTokenById for a Twitch account: the cached token
// while it is more than 300 s from expiry and is not rejected; otherwise one
// process refreshes under locks:refresh:twitch:<id> and the others wait up to
// 4.5 s for its result. Failures return ErrTokenUnavailable.
func (c *Client) AccessToken(ctx context.Context, userID string, rejected Secret) (Secret, error) {
	token, err := c.accessToken(ctx, userID, rejected)
	if err != nil {
		if _, isTokenError := err.(*TokenError); !isTokenError {
			c.record(ctx, levelError, toCache, userID, core.Fields{
				"function": "TwitchStreamers.getAccountTokenById", "id": userID, "account_type": "twitch",
				"caller": c.caller, "action": "exception", "error": c.scrubSecrets(errText(err), rejected),
			})
			err = &TokenError{UserID: userID, Reason: "exception", Err: err}
		}
		return "", err
	}
	return token, nil
}

func (c *Client) accessToken(ctx context.Context, userID string, rejected Secret) (Secret, error) {
	store, err := c.kvFor(ctx, "TwitchStreamers")
	if err != nil {
		return "", err
	}
	dataKey := accountDataKey(userID)
	token, expiresAt, err := c.cachedToken(ctx, store, dataKey)
	if err != nil {
		return "", err
	}
	base := core.Fields{"function": "TwitchStreamers.getAccountTokenById", "id": userID, "account_type": "twitch", "caller": c.caller}
	with := func(extra core.Fields) core.Fields {
		out := make(core.Fields, len(base)+len(extra))
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	parsedExpiry, finite := parseIntJS(expiresAt)
	var secondsUntilExpiry any
	if finite {
		secondsUntilExpiry = parsedExpiry - float64(c.nowSeconds())
	}
	expiresText := expiresAt
	if expiresText == "" {
		expiresText = "not set"
	}
	c.record(ctx, levelDebug, toCache, userID, with(core.Fields{
		"hasToken": token != "", "hasExpiresAt": expiresAt != "", "expiresAt": expiresText, "secondsUntilExpiry": secondsUntilExpiry,
	}))

	if token != "" && Secret(token) != rejected && c.isAccessTokenUsable(token, expiresAt, tokenExpirySkew) {
		c.record(ctx, levelDebug, toCache, userID, with(core.Fields{"action": "returning_cached_token", "secondsUntilExpiry": secondsUntilExpiry}))
		return Secret(token), nil
	}
	reason := "missing_or_invalid_expires_at"
	switch {
	case token == "":
		reason = "no_cached_token"
	case Secret(token) == rejected:
		reason = "rejected_by_twitch"
	case finite:
		reason = "near_or_expired"
	}
	c.record(ctx, levelInfo, toCache, userID, with(core.Fields{
		"action": "token_needs_refresh", "reason": reason, "secondsUntilExpiry": secondsUntilExpiry, "skewSeconds": tokenExpirySkew,
	}))

	lockKey := refreshLockKey(userID)
	lockValue, acquired, err := c.acquireRefreshLock(ctx, store, lockKey)
	if err != nil {
		return "", err
	}
	if !acquired {
		winner, err := c.waitForRefreshedToken(ctx, store, dataKey, lockKey, rejected)
		if err != nil {
			return "", err
		}
		if winner != "" {
			c.record(ctx, levelDebug, toCache, userID, with(core.Fields{"action": "returned_token_from_concurrent_refresh"}))
			return winner, nil
		}
		// The winner failed or timed out: take over the refresh once.
		if lockValue, acquired, err = c.acquireRefreshLock(ctx, store, lockKey); err != nil {
			return "", err
		}
		if !acquired {
			c.record(ctx, levelWarn, toCache, userID, with(core.Fields{"action": "refresh_lock_unavailable"}))
			return "", &TokenError{UserID: userID, Reason: "refresh_lock_unavailable"}
		}
		c.record(ctx, levelInfo, toCache, userID, with(core.Fields{"action": "refresh_lock_takeover"}))
	}
	defer c.releaseRefreshLock(ctx, store, lockKey, lockValue)

	// Double-check under the lock: the previous holder may have just refreshed.
	token, expiresAt, err = c.cachedToken(ctx, store, dataKey)
	if err != nil {
		return "", err
	}
	if Secret(token) != rejected && c.isAccessTokenUsable(token, expiresAt, tokenExpirySkew) {
		c.record(ctx, levelDebug, toCache, userID, with(core.Fields{"action": "returned_token_refreshed_before_lock"}))
		return Secret(token), nil
	}
	refreshed, err := c.performTokenRefresh(ctx, userID, with)
	if err != nil {
		return "", err
	}
	if refreshed == rejected {
		return "", &TokenError{UserID: userID, Reason: "refresh_returned_rejected_token"}
	}
	return refreshed, nil
}

func (c *Client) cachedToken(ctx context.Context, store kv, dataKey string) (string, string, error) {
	token, _, err := store.HGet(ctx, dataKey, "access_token")
	if err != nil {
		return "", "", err
	}
	expiresAt, _, err := store.HGet(ctx, dataKey, "expires_at")
	if err != nil {
		return "", "", err
	}
	return token, expiresAt, nil
}

func (c *Client) acquireRefreshLock(ctx context.Context, store kv, lockKey string) (string, bool, error) {
	value := c.uuid()
	ok, err := store.SetNX(ctx, lockKey, value, refreshLockTTL)
	if err != nil || !ok {
		return "", false, err
	}
	return value, true, nil
}

// releaseRefreshLock runs even when ctx is cancelled; the PX TTL is the fallback.
func (c *Client) releaseRefreshLock(ctx context.Context, store kv, lockKey, lockValue string) {
	dctx, cancel := c.diagnosticsContext(ctx)
	defer cancel()
	_ = store.CompareAndDelete(dctx, lockKey, lockValue)
}

func (c *Client) waitForRefreshedToken(ctx context.Context, store kv, dataKey, lockKey string, rejected Secret) (Secret, error) {
	deadline := c.now().Add(refreshWaitTimeout)
	for c.now().Before(deadline) {
		if err := c.sleep(ctx, refreshWaitPoll); err != nil {
			return "", err
		}
		token, expiresAt, err := c.cachedToken(ctx, store, dataKey)
		if err != nil {
			return "", err
		}
		if Secret(token) != rejected && c.isAccessTokenUsable(token, expiresAt, concurrentExpirySkew) {
			return Secret(token), nil
		}
		held, err := store.Exists(ctx, lockKey)
		if err != nil {
			return "", err
		}
		if !held {
			break // the winner finished without a usable token
		}
	}
	return "", nil
}

func (c *Client) performTokenRefresh(ctx context.Context, userID string, with func(core.Fields) core.Fields) (Secret, error) {
	refreshToken, _ := c.refreshTokenByID(ctx, userID)
	if refreshToken == "" {
		c.record(ctx, levelError, toCache, userID, with(core.Fields{"action": "refresh_failed", "reason": "refresh_token_not_found"}))
		return "", &TokenError{UserID: userID, Reason: "refresh_token_not_found"}
	}
	result := c.refreshTwitchToken(ctx, refreshToken, userID, refreshContext{endpoint: "token_refresh", url: tokenRefreshURL, caller: c.caller})
	if result.token == "" {
		var status any
		if result.status != 0 {
			status = result.status
		}
		c.record(ctx, levelError, toCache, userID, with(core.Fields{
			"action": "refresh_failed", "reason": result.kind, "status": status, "message": nullable(result.message),
		}))
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", &TokenError{UserID: userID, Reason: "refresh_failed", Kind: result.kind, Status: result.status, Message: result.message}
	}
	c.record(ctx, levelInfo, toCache, userID, with(core.Fields{"action": "token_refreshed_successfully", "expiresIn": result.expiresIn}))
	return result.token, nil
}

// refreshTokenByID is getAccountRefreshTokenById, hydrating on a cache miss.
func (c *Client) refreshTokenByID(ctx context.Context, userID string) (Secret, error) {
	token, err := c.refreshTokenLookup(ctx, userID)
	if err != nil {
		c.record(ctx, levelError, toBoth, userID, core.Fields{
			"function": "TwitchStreamers.getAccountRefreshTokenById", "id": userID, "account_type": "twitch", "error": errText(err),
		})
		return "", err
	}
	return token, nil
}

func (c *Client) refreshTokenLookup(ctx context.Context, userID string) (Secret, error) {
	store, err := c.kvFor(ctx, "TwitchStreamers")
	if err != nil {
		return "", err
	}
	token, _, err := store.HGet(ctx, accountDataKey(userID), "refresh_token")
	if err != nil {
		return "", err
	}
	if token == "" {
		hydrated, err := c.hydrate(ctx, userID)
		if err != nil {
			return "", err
		}
		token = hydrated["refresh_token"]
	}
	return Secret(token), nil
}

// AppToken is getAppToken('twitch'): app:twitch:token, or a new
// client_credentials token stored with its expires_in TTL.
func (c *Client) AppToken(ctx context.Context) (Secret, error) {
	token, err := c.appToken(ctx)
	if err != nil {
		c.record(ctx, levelError, toConsole, "", core.Fields{
			"function": "getAppToken", "message": "Error getting twitch app token", "reason": c.scrubSecrets(errText(err)),
		})
		if _, isTokenError := err.(*TokenError); !isTokenError {
			err = &TokenError{UserID: "app", Reason: "app_token_unavailable", Err: err}
		}
		return "", err
	}
	return token, nil
}

func (c *Client) appToken(ctx context.Context) (Secret, error) {
	store, err := c.kvFor(ctx, "Tokens")
	if err != nil {
		return "", err
	}
	cached, _, err := store.Get(ctx, appTokenKey)
	if err != nil {
		return "", err
	}
	if cached != "" {
		return Secret(cached), nil
	}
	return c.newAppToken(ctx, store)
}

// BotToken is getBotToken: the bot account's user token, mirrored to
// app:twitch:bot.
func (c *Client) BotToken(ctx context.Context) (Secret, error) {
	token, err := c.AccessToken(ctx, BotAccountID, "")
	if err != nil {
		c.record(ctx, levelError, toBoth, BotAccountID, core.Fields{
			"function": "getBotToken", "userId": BotAccountID, "action": "bot_token_unavailable",
			"reason": "getAccountTokenById returned null for the bot account; bot-executed features (moderation, clips, shoutouts) will fail until the bot reauthorizes",
		})
		return "", err
	}
	store, err := c.kvFor(ctx, "Tokens")
	if err == nil {
		err = store.HSet(ctx, botTokenKey, "access_token", token.Reveal())
	}
	if err != nil {
		c.record(ctx, levelError, toBoth, BotAccountID, core.Fields{
			"function": "getBotToken", "userId": BotAccountID, "action": "bot_token_exception", "reason": errText(err),
		})
		return "", &TokenError{UserID: BotAccountID, Reason: "bot_token_exception", Err: err}
	}
	return token, nil
}
