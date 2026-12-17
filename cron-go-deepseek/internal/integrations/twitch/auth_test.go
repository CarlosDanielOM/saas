package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

func TestGetAppTokenFetchesFormAndCachesTTL(t *testing.T) {
	env, clock, logger, doer, cache, _, _ := newTestFixture()
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != oauthTokenURL {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.String())
		}
		if got := req.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
			t.Fatalf("Content-Type = %q", got)
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if form.Get("client_id") != "client-1" || form.Get("client_secret") != "secret-1" || form.Get("grant_type") != "client_credentials" {
			t.Fatalf("form = %v", form)
		}
		if req.URL.RawQuery != "" {
			t.Fatalf("oauth token request put credentials in query: %q", req.URL.RawQuery)
		}
		return testResponse(200, `{"access_token":"app-token","expires_in":3600,"token_type":"bearer"}`), nil
	}
	client := New(env)
	token, err := client.GetAppToken(context.Background())
	if err != nil {
		t.Fatalf("GetAppToken: %v", err)
	}
	if token != "app-token" {
		t.Fatalf("token = %q", token)
	}
	if cache.values["app:twitch:token"] != "app-token" {
		t.Fatalf("cached app token = %q", cache.values["app:twitch:token"])
	}
	if ttl := cache.ttls["app:twitch:token"]; ttl != time.Hour {
		t.Fatalf("app token TTL = %v, want 1h", ttl)
	}
	if calls := len(doer.snapshot()); calls != 1 {
		t.Fatalf("oauth calls = %d, want 1", calls)
	}
	// Both getNewTwitchAppToken and getAppToken perform the cache SET.
	if setCount := countString(cache.setCalls, "app:twitch:token"); setCount != 2 {
		t.Fatalf("app token SET count = %d, want 2", setCount)
	}
	cachedToken, err := client.GetAppToken(context.Background())
	if err != nil || cachedToken != "app-token" {
		t.Fatalf("cached GetAppToken = %q, %v", cachedToken, err)
	}
	if calls := len(doer.snapshot()); calls != 1 {
		t.Fatalf("cached call performed HTTP: %d calls", calls)
	}
	_ = clock
	assertNoCredentialsLogged(t, logger, "app-token", "secret-1")
}

func TestRefreshTwitchTokenRetriesAndPersists(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	store.users = []bson.M{{
		"_id": "u1",
		"accounts": bson.A{bson.M{
			"id":   "42",
			"type": "twitch",
		}},
	}}
	attempts := 0
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		attempts++
		if req.Method != http.MethodPost || req.URL.String() != oauthTokenURL {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.String())
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if form.Get("client_id") != "client-1" || form.Get("client_secret") != "secret-1" ||
			form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "old-refresh" {
			t.Fatalf("form = %v", form)
		}
		switch attempts {
		case 1:
			return nil, errors.New("network down")
		case 2:
			return testResponse(502, "upstream failure"), nil
		default:
			return testResponse(200, `{"access_token":"access-😀","refresh_token":"refresh-中文","expires_in":3600}`), nil
		}
	}
	client := New(env)
	client.store = store
	result, err := client.RefreshTwitchToken(context.Background(), "old-refresh", "42", RefreshContext{
		Endpoint: "token_refresh",
		URL:      oauthTokenURL,
		Caller:   "test-caller",
	})
	if err != nil {
		t.Fatalf("RefreshTwitchToken: %v", err)
	}
	if result.Kind != RefreshKindSuccess || result.Token != "access-😀" || result.RefreshToken != "refresh-中文" {
		t.Fatalf("result = %+v", result)
	}
	if result.ExpiresIn == nil || *result.ExpiresIn != 3600 {
		t.Fatalf("expiresIn = %v", result.ExpiresIn)
	}
	if attempts != 3 {
		t.Fatalf("oauth attempts = %d, want 3", attempts)
	}
	sleeps := clock.sleepValues()
	if len(sleeps) != 2 || sleeps[0] != 400*time.Millisecond || sleeps[1] != 900*time.Millisecond {
		t.Fatalf("retry sleeps = %v", sleeps)
	}
	if len(store.updates) != 1 {
		t.Fatalf("store updates = %d, want 1", len(store.updates))
	}
	update := store.updates[0]
	expectedExpiresAt := clock.Now().Unix() + 3600
	if update.id != "42" || update.expiresAt != expectedExpiresAt {
		t.Fatalf("update = %+v, expected expiresAt %d", update, expectedExpiresAt)
	}
	accessCipher, ok := update.accessToken.(map[string]string)
	if !ok {
		t.Fatalf("access token cipher type = %T", update.accessToken)
	}
	freshClient := New(env)
	accessPlain, err := freshClient.decryptToken(accessCipher["iv"], accessCipher["content"])
	if err != nil || accessPlain != "access-😀" {
		t.Fatalf("decrypted access token = %q, %v", accessPlain, err)
	}
	refreshCipher, ok := update.refreshToken.(map[string]string)
	if !ok {
		t.Fatalf("refresh token cipher type = %T", update.refreshToken)
	}
	refreshPlain, err := freshClient.decryptToken(refreshCipher["iv"], refreshCipher["content"])
	if err != nil || refreshPlain != "refresh-中文" {
		t.Fatalf("decrypted refresh token = %q, %v", refreshPlain, err)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["access_token"] != "access-😀" || hash["refresh_token"] != "refresh-中文" {
		t.Fatalf("cache hash tokens = %#v", hash)
	}
	if hash["expires_at"] != strconv.FormatInt(expectedExpiresAt, 10) ||
		hash["has_permissions"] != "true" || hash["up_to_date_permissions"] != "true" {
		t.Fatalf("cache hash fields = %#v", hash)
	}
	assertNoCredentialsLogged(t, logger, "access-😀", "refresh-中文", "old-refresh", "secret-1")
}

func TestRefreshTwitchTokenPermanentFailureInvalidatesAndCachesFailure(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	refreshToken := strings.Repeat("😀", 9) + "-extra"
	responseBody := `{"error":"invalid_grant","error_description":"Invalid refresh token"}`
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(400, responseBody), nil
	}
	client := New(env)
	client.store = store
	result, err := client.RefreshTwitchToken(context.Background(), refreshToken, "42", RefreshContext{
		Endpoint: "token_refresh",
		URL:      oauthTokenURL,
		Caller:   "caller-x",
	})
	if err != nil {
		t.Fatalf("RefreshTwitchToken: %v", err)
	}
	if result.Kind != RefreshKindPermanentFailure || result.Status != 400 ||
		result.Message != "Invalid refresh token | invalid_grant" {
		t.Fatalf("result = %+v", result)
	}
	if len(doer.snapshot()) != 1 {
		t.Fatalf("oauth calls = %d, want 1", len(doer.snapshot()))
	}
	if sleeps := clock.sleepValues(); len(sleeps) != 0 {
		t.Fatalf("unexpected sleeps: %v", sleeps)
	}
	key := oauthTokenRefreshFailurePrefix + strconv.FormatInt(clock.Now().UnixMilli(), 10)
	raw, ok := cache.values[key]
	if !ok {
		t.Fatalf("missing oauth failure cache key %q; values=%v", key, cache.values)
	}
	if ttl := cache.ttls[key]; ttl != 86400*time.Second {
		t.Fatalf("oauth failure TTL = %v, want 86400s", ttl)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatalf("decode failure record: %v", err)
	}
	if record["timestamp"] != wire.FormatISO(clock.Now()) || record["userID"] != "42" ||
		record["failureKind"] != RefreshKindPermanentFailure ||
		record["failureReason"] != "Invalid refresh token | invalid_grant" ||
		record["status"] != float64(400) || record["responseBody"] != "" ||
		record["endpoint"] != "token_refresh" || record["caller"] != "caller-x" ||
		record["url"] != oauthTokenURL {
		t.Fatalf("failure record = %#v", record)
	}
	if strings.Contains(raw, responseBody) {
		t.Fatalf("failure cache leaked raw OAuth response: %s", raw)
	}
	if strings.Contains(logger.serialized(), responseBody) {
		t.Fatalf("logs leaked raw OAuth response: %s", logger.serialized())
	}
	prefix, _ := record["refreshTokenPrefix"].(string)
	if prefix != strings.Repeat("😀", 8) || len([]rune(prefix)) != 8 {
		t.Fatalf("refreshTokenPrefix = %q (runes %d)", prefix, len([]rune(prefix)))
	}
	if len(store.invalidated) != 1 || store.invalidated[0] != "42" {
		t.Fatalf("invalidated = %v", store.invalidated)
	}
	if len(store.updates) != 0 {
		t.Fatalf("unexpected token updates: %v", store.updates)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["access_token"] != "" || hash["refresh_token"] != "" || hash["expires_at"] != "" ||
		hash["has_permissions"] != "false" || hash["up_to_date_permissions"] != "false" {
		t.Fatalf("invalidated cache hash = %#v", hash)
	}
	assertNoCredentialsLogged(t, logger, refreshToken, "secret-1")
}

func TestRefreshTwitchTokenTransient4xxDoesNotInvalidate(t *testing.T) {
	env, clock, _, doer, cache, _, store := newTestFixture()
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(400, `{"error":"invalid_request","message":"Bad Request"}`), nil
	}
	client := New(env)
	client.store = store
	result, err := client.RefreshTwitchToken(context.Background(), "refresh", "42", RefreshContext{})
	if err != nil {
		t.Fatalf("RefreshTwitchToken: %v", err)
	}
	if result.Kind != RefreshKindTransientFailure || result.Status != 400 ||
		result.Message != "Bad Request | invalid_request" {
		t.Fatalf("result = %+v", result)
	}
	if len(doer.snapshot()) != 1 || len(clock.sleepValues()) != 0 {
		t.Fatalf("calls=%d sleeps=%v", len(doer.snapshot()), clock.sleepValues())
	}
	if len(store.invalidated) != 0 || len(store.updates) != 0 {
		t.Fatalf("transient failure mutated store: %+v %+v", store.invalidated, store.updates)
	}
	key := oauthTokenRefreshFailurePrefix + strconv.FormatInt(clock.Now().UnixMilli(), 10)
	if _, ok := cache.values[key]; !ok {
		t.Fatal("expected oauth failure record")
	}
}

func TestRefreshTwitchTokenPermanentRotationDetected(t *testing.T) {
	env, clock, _, doer, cache, _, store := newTestFixture()
	expiresAt := strconv.FormatInt(clock.Now().Unix()+1000, 10)
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"refresh_token": "newer-refresh",
		"access_token":  "stored-access",
		"expires_at":    expiresAt,
	})
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(400, `{"error":"invalid_grant","error_description":"Invalid refresh token"}`), nil
	}
	client := New(env)
	client.store = store
	result, err := client.RefreshTwitchToken(context.Background(), "old-refresh", "42", RefreshContext{})
	if err != nil {
		t.Fatalf("RefreshTwitchToken: %v", err)
	}
	if result.Kind != RefreshKindSuccess || result.Token != "stored-access" ||
		result.RefreshToken != "newer-refresh" || result.ExpiresIn == nil || *result.ExpiresIn <= 0 {
		t.Fatalf("result = %+v", result)
	}
	if len(store.invalidated) != 0 || len(store.updates) != 0 {
		t.Fatalf("rotation check mutated store: %+v %+v", store.invalidated, store.updates)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["access_token"] != "stored-access" || hash["refresh_token"] != "newer-refresh" || hash["expires_at"] != expiresAt {
		t.Fatalf("cache hash changed: %#v", hash)
	}
}

func TestBotHeaderMissingTokenReturns403AndReleasesLock(t *testing.T) {
	env, _, logger, doer, cache, _, store := newTestFixture()
	store.users = nil
	client := New(env)
	client.store = store
	_, err := client.BotHeader(context.Background())
	if err == nil {
		t.Fatal("expected bot header error")
	}
	authErr, ok := err.(*AuthError)
	if !ok || authErr.Status != 403 || authErr.Message != "Bot's account does not have the permissions required" {
		t.Fatalf("error = %#v", err)
	}
	if len(doer.snapshot()) != 0 {
		t.Fatalf("unexpected HTTP calls: %d", len(doer.snapshot()))
	}
	lockKey := "locks:refresh:twitch:" + BotAccountID
	if _, exists := cache.values[lockKey]; exists {
		t.Fatal("refresh lock was not released")
	}
	if _, exists := cache.values["app:twitch:bot"]; exists {
		t.Fatal("bot token cache should be absent")
	}
	if _, exists := cache.hashes["accounts:twitch:"+BotAccountID+":data"]; exists {
		t.Fatal("bot account hash should not be created on failure")
	}
	if len(cache.setNXKeys) == 0 || cache.setNXKeys[0] != lockKey {
		t.Fatalf("SetNX calls = %v", cache.setNXKeys)
	}
	if ttl := cache.ttls[lockKey]; ttl != 0 {
		// The lock key was deleted, so its TTL should have been removed too.
		t.Fatalf("released lock TTL = %v", ttl)
	}
	assertNoCredentialsLogged(t, logger, "secret-1")
}

func TestRefreshTwitchTokenDiagnosticsStripURLSecrets(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	responseBody := `{"error":"invalid_grant","error_description":"Invalid refresh token 中文😀"}`
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(400, responseBody), nil
	}
	client := New(env)
	client.store = store
	rawURL := "https://diag-user:diag-pass@id.twitch.tv/oauth2/token?client_secret=secret-1&refresh_token=old-refresh#frag"
	result, err := client.RefreshTwitchToken(context.Background(), "old-refresh", "42", RefreshContext{
		Endpoint: "token_refresh",
		URL:      rawURL,
		Caller:   "diag-caller",
	})
	if err != nil {
		t.Fatalf("RefreshTwitchToken: %v", err)
	}
	if result.Kind != RefreshKindPermanentFailure || result.Status != 400 ||
		result.Message != "Invalid refresh token 中文😀 | invalid_grant" {
		t.Fatalf("result = %+v", result)
	}
	key := oauthTokenRefreshFailurePrefix + strconv.FormatInt(clock.Now().UnixMilli(), 10)
	raw, ok := cache.values[key]
	if !ok {
		t.Fatalf("missing failure cache key; values=%v", cache.values)
	}
	if ttl := cache.ttls[key]; ttl != 86400*time.Second {
		t.Fatalf("failure TTL = %v", ttl)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatalf("decode failure record: %v", err)
	}
	if record["url"] != "https://id.twitch.tv/oauth2/token" {
		t.Fatalf("url = %#v, want stripped diagnostic URL", record["url"])
	}
	if record["failureReason"] != "Invalid refresh token 中文😀 | invalid_grant" {
		t.Fatalf("failureReason = %#v", record["failureReason"])
	}
	if record["responseBody"] != "" {
		t.Fatalf("responseBody = %#v, want redacted", record["responseBody"])
	}
	if record["refreshTokenPrefix"] != "old-refr" {
		t.Fatalf("refreshTokenPrefix = %#v", record["refreshTokenPrefix"])
	}
	if strings.Contains(raw, responseBody) {
		t.Fatalf("failure cache leaked raw response body: %s", raw)
	}
	for _, secret := range []string{"diag-user", "diag-pass", "secret-1", "old-refresh", "frag"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("failure cache leaked %q: %s", secret, raw)
		}
	}
	assertNoCredentialsLogged(t, logger, "diag-pass", "old-refresh", "secret-1")
}

func TestRefreshTwitchTokenPartialMongoSuccessClearsStaleCache(t *testing.T) {
	env, clock, _, doer, cache, _, store := newTestFixture()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":    "old-access",
		"refresh_token":   "old-refresh",
		"expires_at":      "1",
		"has_permissions": "true",
	})
	store.users = []bson.M{{
		"_id": "u1",
		"accounts": bson.A{bson.M{
			"id":   "42",
			"type": "twitch",
		}},
	}}
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Host != "id.twitch.tv" {
			t.Fatalf("unexpected request %s", req.URL.String())
		}
		return testResponse(200, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`), nil
	}
	cache.hsetErr = errors.New("redis write failed 😀")
	client := New(env)
	client.store = store
	result, err := client.RefreshTwitchToken(context.Background(), "old-refresh", "42", RefreshContext{
		Endpoint: "token_refresh",
		URL:      oauthTokenURL,
		Caller:   "partial-test",
	})
	if err != nil {
		t.Fatalf("RefreshTwitchToken: %v", err)
	}
	if result.Kind != RefreshKindTransientFailure || result.Message != "redis write failed 😀" {
		t.Fatalf("result = %+v", result)
	}
	if len(store.updates) != 1 || store.updates[0].id != "42" {
		t.Fatalf("store updates = %+v, want Mongo durable update", store.updates)
	}
	if store.updates[0].expiresAt != clock.Now().Unix()+3600 {
		t.Fatalf("stored expiresAt = %d", store.updates[0].expiresAt)
	}
	if len(store.invalidated) != 0 {
		t.Fatalf("unexpected invalidation: %v", store.invalidated)
	}
	dataKey := "accounts:twitch:42:data"
	if _, exists := cache.hashes[dataKey]; exists {
		t.Fatalf("stale cache hash survived partial failure: %#v", cache.hashes[dataKey])
	}
	if countString(cache.delCalls, dataKey) == 0 {
		t.Fatalf("stale cache hash was not deleted: %v", cache.delCalls)
	}
}

func TestRefreshTwitchTokenPartialFailureStaleCacheDoesNotInvalidateMongoTokens(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":    "old-access",
		"refresh_token":   "old-refresh",
		"expires_at":      "1",
		"has_permissions": "true",
	})
	store.users = []bson.M{{
		"_id": "u1",
		"accounts": bson.A{bson.M{
			"id":   "42",
			"type": "twitch",
		}},
	}}
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Host != "id.twitch.tv" {
			t.Fatalf("unexpected request %s", req.URL.String())
		}
		return testResponse(200, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`), nil
	}
	cache.hsetErr = errors.New("redis write failed 😀")
	cache.delErr = errors.New("redis delete failed 😀")
	client := New(env)
	client.store = store
	first, err := client.RefreshTwitchToken(context.Background(), "old-refresh", "42", RefreshContext{
		Endpoint: "token_refresh",
		URL:      oauthTokenURL,
		Caller:   "partial-test",
	})
	if err != nil {
		t.Fatalf("first RefreshTwitchToken: %v", err)
	}
	if first.Kind != RefreshKindTransientFailure || len(store.updates) != 1 {
		t.Fatalf("first result = %+v updates=%+v", first, store.updates)
	}
	if cache.hashes["accounts:twitch:42:data"]["refresh_token"] != "old-refresh" {
		t.Fatalf("fixture should keep stale cache on Redis outage: %#v", cache.hashes["accounts:twitch:42:data"])
	}
	update := store.updates[0]
	account := store.users[0]["accounts"].(bson.A)[0].(bson.M)
	refreshCipher := update.refreshToken.(map[string]string)
	accessCipher := update.accessToken.(map[string]string)
	account["refresh_token"] = bson.M{"iv": refreshCipher["iv"], "content": refreshCipher["content"]}
	account["access_token"] = bson.M{"iv": accessCipher["iv"], "content": accessCipher["content"]}
	account["access_token_expires_at"] = update.expiresAt
	cache.hsetErr = nil
	cache.delErr = nil
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(400, `{"error":"invalid_grant","error_description":"Invalid refresh token"}`), nil
	}
	second, err := client.RefreshTwitchToken(context.Background(), "old-refresh", "42", RefreshContext{
		Endpoint: "token_refresh",
		URL:      oauthTokenURL,
		Caller:   "partial-test",
	})
	if err != nil {
		t.Fatalf("second RefreshTwitchToken: %v", err)
	}
	if second.Kind != RefreshKindSuccess || second.Token != "new-access" ||
		second.RefreshToken != "new-refresh" || second.ExpiresIn == nil ||
		*second.ExpiresIn != update.expiresAt-clock.Now().Unix() {
		t.Fatalf("second result = %+v", second)
	}
	if len(store.invalidated) != 0 {
		t.Fatalf("stale cache invalidated durable Mongo tokens: %v", store.invalidated)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["access_token"] != "new-access" || hash["refresh_token"] != "new-refresh" ||
		hash["expires_at"] != strconv.FormatInt(update.expiresAt, 10) ||
		hash["has_permissions"] != "true" || hash["up_to_date_permissions"] != "true" {
		t.Fatalf("repaired cache hash = %#v", hash)
	}
	foundRotationLog := false
	for _, entry := range logger.snapshot() {
		if entry.fields["action"] == "token_refresh_rotation_detected" {
			foundRotationLog = true
		}
	}
	if !foundRotationLog {
		t.Fatal("missing rotation-detected log after Mongo fallback")
	}
}

func TestAccountTokenRefreshLockContentionUsesWinnerToken(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	client := New(env)
	client.store = store
	nowUnix := clock.Now().Unix()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":  "rejected-token",
		"refresh_token": "old-refresh",
		"expires_at":    strconv.FormatInt(nowUnix+3600, 10),
	})
	lockKey := "locks:refresh:twitch:42"
	cache.values[lockKey] = "other-owner"
	clock.setSleepHook(func(ctx context.Context, d time.Duration) error {
		cache.mu.Lock()
		cache.hashes["accounts:twitch:42:data"]["access_token"] = "winner-token"
		cache.mu.Unlock()
		return nil
	})
	token, err := client.GetAccountTokenByID(context.Background(), "42", "twitch", "rejected-token")
	if err != nil || token != "winner-token" {
		t.Fatalf("GetAccountTokenByID = %q, %v", token, err)
	}
	if len(doer.snapshot()) != 0 {
		t.Fatalf("waiter performed HTTP calls: %d", len(doer.snapshot()))
	}
	if cache.values[lockKey] != "other-owner" {
		t.Fatalf("waiter changed or deleted owner lock: %#v", cache.values[lockKey])
	}
	sleeps := clock.sleepValues()
	if len(sleeps) != 1 || sleeps[0] != 150*time.Millisecond {
		t.Fatalf("wait sleeps = %v", sleeps)
	}
	found := false
	for _, entry := range logger.snapshot() {
		if entry.fields["action"] == "returned_token_from_concurrent_refresh" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing returned_token_from_concurrent_refresh log")
	}
}

func TestAccountTokenRefreshLockContentionTimesOut(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	client := New(env)
	client.store = store
	nowUnix := clock.Now().Unix()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":  "rejected-token",
		"refresh_token": "old-refresh",
		"expires_at":    strconv.FormatInt(nowUnix+3600, 10),
	})
	lockKey := "locks:refresh:twitch:42"
	cache.values[lockKey] = "other-owner"
	token, err := client.GetAccountTokenByID(context.Background(), "42", "twitch", "rejected-token")
	if err != nil || token != "" {
		t.Fatalf("GetAccountTokenByID = %q, %v", token, err)
	}
	if len(doer.snapshot()) != 0 {
		t.Fatalf("lock-unavailable path performed HTTP calls: %d", len(doer.snapshot()))
	}
	sleeps := clock.sleepValues()
	if len(sleeps) != 30 {
		t.Fatalf("wait poll count = %d, want 30", len(sleeps))
	}
	if cache.values[lockKey] != "other-owner" {
		t.Fatalf("lock changed unexpectedly: %#v", cache.values[lockKey])
	}
	found := false
	for _, entry := range logger.snapshot() {
		if entry.fields["action"] == "refresh_lock_unavailable" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing refresh_lock_unavailable log")
	}
}

func TestAccountTokenRefreshLockTakeoverAfterHolderReleases(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	client := New(env)
	client.store = store
	nowUnix := clock.Now().Unix()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":    "rejected-token",
		"refresh_token":   "old-refresh",
		"expires_at":      strconv.FormatInt(nowUnix+3600, 10),
		"has_permissions": "true",
	})
	store.users = []bson.M{{
		"_id": "u1",
		"accounts": bson.A{bson.M{
			"id":   "42",
			"type": "twitch",
		}},
	}}
	lockKey := "locks:refresh:twitch:42"
	cache.values[lockKey] = "other-owner"
	clock.setSleepHook(func(ctx context.Context, d time.Duration) error {
		cache.mu.Lock()
		delete(cache.values, lockKey)
		cache.mu.Unlock()
		return nil
	})
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Host != "id.twitch.tv" {
			t.Fatalf("unexpected request %s", req.URL.String())
		}
		return testResponse(200, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`), nil
	}
	token, err := client.GetAccountTokenByID(context.Background(), "42", "twitch", "rejected-token")
	if err != nil || token != "new-access" {
		t.Fatalf("GetAccountTokenByID = %q, %v", token, err)
	}
	if len(doer.snapshot()) != 1 {
		t.Fatalf("HTTP calls = %d, want 1 OAuth refresh", len(doer.snapshot()))
	}
	if len(store.updates) != 1 {
		t.Fatalf("store updates = %d, want 1", len(store.updates))
	}
	if _, exists := cache.values[lockKey]; exists {
		t.Fatal("takeover refresh lock was not released")
	}
	foundTakeover := false
	for _, entry := range logger.snapshot() {
		if entry.fields["action"] == "refresh_lock_takeover" {
			foundTakeover = true
		}
	}
	if !foundTakeover {
		t.Fatal("missing refresh_lock_takeover log")
	}
}

func TestAccountTokenConcurrentWaitersReuseSingleRefresh(t *testing.T) {
	env, clock, _, doer, cache, _, store := newTestFixture()
	client := New(env)
	client.store = store
	nowUnix := clock.Now().Unix()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":    "old-access",
		"refresh_token":   "old-refresh",
		"expires_at":      strconv.FormatInt(nowUnix+3600, 10),
		"has_permissions": "true",
	})
	store.users = []bson.M{{
		"_id": "u1",
		"accounts": bson.A{bson.M{
			"id":   "42",
			"type": "twitch",
		}},
	}}
	started := make(chan struct{}, 1)
	releaseOAuth := make(chan struct{})
	var oauthCalls int32
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Host != "id.twitch.tv" {
			return nil, errors.New("unexpected request host " + req.URL.Host)
		}
		if atomic.AddInt32(&oauthCalls, 1) == 1 {
			started <- struct{}{}
		}
		<-releaseOAuth
		return testResponse(200, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`), nil
	}
	waitStarted := make(chan struct{})
	releaseWait := make(chan struct{})
	var waitOnce sync.Once
	clock.setSleepHook(func(ctx context.Context, d time.Duration) error {
		waitOnce.Do(func() {
			close(waitStarted)
			<-releaseWait
		})
		return nil
	})
	type lookupResult struct {
		token string
		err   error
	}
	firstDone := make(chan lookupResult, 1)
	go func() {
		token, err := client.GetAccountTokenByID(context.Background(), "42", "twitch", "old-access")
		firstDone <- lookupResult{token: token, err: err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first refresh did not reach OAuth")
	}
	secondDone := make(chan lookupResult, 1)
	go func() {
		token, err := client.GetAccountTokenByID(context.Background(), "42", "twitch", "old-access")
		secondDone <- lookupResult{token: token, err: err}
	}()
	select {
	case <-waitStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("second caller did not wait on the refresh lock")
	}
	close(releaseOAuth)
	var first lookupResult
	select {
	case first = <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("first refresh did not finish")
	}
	if first.err != nil || first.token != "new-access" {
		t.Fatalf("first result = %+v", first)
	}
	close(releaseWait)
	var second lookupResult
	select {
	case second = <-secondDone:
	case <-time.After(5 * time.Second):
		t.Fatal("second caller did not finish")
	}
	if second.err != nil || second.token != "new-access" {
		t.Fatalf("second result = %+v", second)
	}
	if calls := atomic.LoadInt32(&oauthCalls); calls != 1 {
		t.Fatalf("oauth calls = %d, want 1", calls)
	}
	if _, exists := cache.values["locks:refresh:twitch:42"]; exists {
		t.Fatal("refresh lock was not released")
	}
}
