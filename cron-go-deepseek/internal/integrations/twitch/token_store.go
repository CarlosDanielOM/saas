package twitch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// storedTokenPair is the decrypted token state persisted in Mongo for one
// Twitch account. Mongo is the durable source of truth when a cache write
// fails after a successful rotation.
type storedTokenPair struct {
	RefreshToken string
	AccessToken  string
	ExpiresAt    int64
	HasExpiresAt bool
}

func twitchAccountDocument(user bson.M, userID string) bson.M {
	if user == nil {
		return nil
	}
	for _, item := range doc.Array(user, "accounts") {
		account := doc.Map(item)
		if account == nil {
			continue
		}
		if doc.String(account, "type") == twitchAccountType && doc.String(account, "id") == userID {
			return account
		}
	}
	return nil
}

// persistedTwitchTokens reads and decrypts the stored Twitch token pair
// directly from Mongo, bypassing a possibly stale cache entry left behind by a
// partial Mongo success/cache failure during refresh.
func (c *Client) persistedTwitchTokens(ctx context.Context, userID string) (storedTokenPair, bool, error) {
	ctx = ensureContext(ctx)
	user, err := c.userStore().FindUserByAccountID(ctx, userID, planAccountProjection)
	if err != nil {
		return storedTokenPair{}, false, err
	}
	if user == nil {
		return storedTokenPair{}, false, nil
	}
	accountDocument := twitchAccountDocument(user, userID)
	if accountDocument == nil {
		return storedTokenPair{}, false, nil
	}
	refreshToken, err := c.decryptAccountToken(accountDocument, "refresh_token")
	if err != nil {
		return storedTokenPair{}, false, err
	}
	accessToken, err := c.decryptAccountToken(accountDocument, "access_token")
	if err != nil {
		return storedTokenPair{}, false, err
	}
	expiresAt, hasExpiresAt := asInt64(doc.Get(accountDocument, "access_token_expires_at"))
	return storedTokenPair{
		RefreshToken: refreshToken,
		AccessToken:  accessToken,
		ExpiresAt:    expiresAt,
		HasExpiresAt: hasExpiresAt,
	}, true, nil
}

// repairCachedTwitchTokens writes a newer durable token pair back over a stale
// cache hash. Repair errors are best effort: the Mongo copy remains authoritative.
func (c *Client) repairCachedTwitchTokens(ctx context.Context, cache redis.UniversalClient, dataKey string, pair storedTokenPair) {
	if cache == nil || pair.RefreshToken == "" || pair.AccessToken == "" {
		return
	}
	fields := []any{
		"access_token", pair.AccessToken,
		"refresh_token", pair.RefreshToken,
		"has_permissions", "true",
		"up_to_date_permissions", "true",
	}
	if pair.HasExpiresAt {
		fields = append(fields, "expires_at", fmt.Sprintf("%d", pair.ExpiresAt))
	}
	repairCtx, cancel := context.WithTimeout(context.WithoutCancel(ensureContext(ctx)), 2*time.Second)
	defer cancel()
	_ = cache.HSet(repairCtx, dataKey, fields...).Err()
}

// rotationDetectedFromCache mirrors tokens.ts's compare-before-invalidate
// handling when the cached stored refresh token already differs from the
// failed one. A usable cached access token is returned as success; otherwise
// the failure stays transient and the stored credentials are left untouched.
func (c *Client) rotationDetectedFromCache(
	ctx context.Context,
	cache redis.UniversalClient,
	userID string,
	storedRefreshToken string,
	rc RefreshContext,
	responseStatus int,
	message string,
) (RefreshResult, bool, error) {
	dataKey := accountDataKey(twitchAccountType, userID)
	storedAccessToken, err := cache.HGet(ctx, dataKey, "access_token").Result()
	if errors.Is(err, redis.Nil) {
		storedAccessToken, err = "", nil
	}
	if err != nil {
		return RefreshResult{}, false, err
	}
	storedExpiresAtRaw, err := cache.HGet(ctx, dataKey, "expires_at").Result()
	if errors.Is(err, redis.Nil) {
		storedExpiresAtRaw, err = "", nil
	}
	if err != nil {
		return RefreshResult{}, false, err
	}
	storedExpiresAt, parsed := int64(0), false
	if storedExpiresAtRaw != "" {
		storedExpiresAt, parsed = parseJavaScriptInt(storedExpiresAtRaw)
	}
	nowSeconds := c.nowUnix()
	if storedAccessToken != "" && parsed && nowSeconds < storedExpiresAt-60 {
		secondsUntilExpiry := storedExpiresAt - nowSeconds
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
			Token:        storedAccessToken,
			RefreshToken: storedRefreshToken,
			ExpiresIn:    int64Ptr(secondsUntilExpiry),
			Kind:         RefreshKindSuccess,
		}, true, nil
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
	}, true, nil
}
