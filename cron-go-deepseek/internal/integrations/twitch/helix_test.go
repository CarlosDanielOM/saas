package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

func TestHelixAppCachedTokenRequestShape(t *testing.T) {
	env, _, _, doer, cache, _, _ := newTestFixture()
	cache.values["app:twitch:token"] = "app-token"
	responseBody := `{"data":[{"id":"1","name":"日本語😀"}]}`
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		response := testResponse(200, responseBody)
		response.Header.Set("X-Test", "value")
		return response, nil
	}
	client := New(env)
	response, err := client.Helix(context.Background(), platformTwitchAuthApp(), http.MethodGet, "users",
		url.Values{"login": {"alice😀"}}, nil)
	if err != nil {
		t.Fatalf("Helix: %v", err)
	}
	calls := doer.snapshot()
	if len(calls) != 1 {
		t.Fatalf("HTTP calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.method != http.MethodGet {
		t.Fatalf("method = %q", call.method)
	}
	parsed, err := url.Parse(call.url)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if parsed.Scheme != "https" || parsed.Host != "api.twitch.tv" || parsed.Path != "/helix/users" {
		t.Fatalf("URL = %q", call.url)
	}
	if got := parsed.Query().Get("login"); got != "alice😀" {
		t.Fatalf("login query = %q", got)
	}
	if got := call.header.Get("Client-Id"); got != "client-1" {
		t.Fatalf("Client-Id = %q", got)
	}
	if got := call.header.Get("Authorization"); got != "Bearer app-token" {
		t.Fatalf("Authorization = %q", got)
	}
	if got := call.header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if len(call.body) != 0 {
		t.Fatalf("GET body = %q", call.body)
	}
	if response.Status != 200 || string(response.Body) != responseBody {
		t.Fatalf("response = %+v", response)
	}
	if response.Header.Get("X-Test") != "value" {
		t.Fatalf("response header = %v", response.Header)
	}
}

func TestHelixApp401RetriesSameTokenAndCachesSanitizedFailure(t *testing.T) {
	env, clock, logger, doer, cache, _, _ := newTestFixture()
	initial := clock.Now()
	cache.values["app:twitch:token"] = "stale"
	bodyText := `{"error":"Unauthorized","message":"bad token"}`
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(401, bodyText), nil
	}
	client := New(env)
	diagnosticURL := "https://diag-user:diag-pass@api.twitch.tv/helix/channels/followers?after=abc&secret=diag-secret#frag"
	response, err := client.HelixWithOptions(context.Background(), platformTwitchAuthApp(), http.MethodGet,
		"channels/followers", url.Values{"after": {"abc"}}, nil, HelixOptions{
			Worker:     "follow_ledger",
			Operation:  "fetch_followers_page",
			RequestURL: diagnosticURL,
		})
	if err != nil {
		t.Fatalf("Helix: %v", err)
	}
	if response.Status != http.StatusUnauthorized || string(response.Body) != bodyText {
		t.Fatalf("response = %+v", response)
	}
	calls := doer.snapshot()
	if len(calls) != 4 {
		t.Fatalf("HTTP calls = %d, want 4 (initial + 3 retries)", len(calls))
	}
	for index, call := range calls {
		if call.url != "https://api.twitch.tv/helix/channels/followers?after=abc" {
			t.Fatalf("call %d URL = %q", index, call.url)
		}
		if call.header.Get("Authorization") != "Bearer stale" {
			t.Fatalf("call %d Authorization = %q", index, call.header.Get("Authorization"))
		}
	}
	sleeps := clock.sleepValues()
	if len(sleeps) != 3 || sleeps[0] != time.Second || sleeps[1] != 3*time.Second || sleeps[2] != 5*time.Second {
		t.Fatalf("retry sleeps = %v", sleeps)
	}
	key := oauthAPIFailurePrefix + strconv.FormatInt(clock.Now().UnixMilli(), 10)
	raw, ok := cache.values[key]
	if !ok {
		t.Fatalf("missing API failure cache key %q; values=%v", key, cache.values)
	}
	if ttl := cache.ttls[key]; ttl != 86400*time.Second {
		t.Fatalf("API failure TTL = %v", ttl)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatalf("decode API failure: %v", err)
	}
	headers, _ := record["headers"].(map[string]any)
	if record["timestamp"] != wire.FormatISO(clock.Now()) || record["endpoint"] != "followers" ||
		record["url"] != "https://api.twitch.tv/helix/channels/followers" ||
		record["method"] != http.MethodGet || record["clientId"] != "client-1" ||
		record["responseStatus"] != float64(401) || record["responseBody"] != "" ||
		record["worker"] != "follow_ledger" || record["operation"] != "fetch_followers_page" {
		t.Fatalf("failure record = %#v", record)
	}
	if strings.Contains(raw, bodyText) || strings.Contains(logger.serialized(), bodyText) {
		t.Fatalf("raw 401 response leaked into failure record or logs: %s / %s", raw, logger.serialized())
	}
	for _, secret := range []string{"diag-user", "diag-pass", "diag-secret", "frag", "after=abc"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("failure cache leaked URL detail %q: %s", secret, raw)
		}
	}
	if headers["Authorization"] != "Bearer <token_length:5>" ||
		headers["Client-Id"] != "client-1" || headers["Content-Type"] != "application/json" {
		t.Fatalf("sanitized headers = %#v", headers)
	}
	if _, exists := record["channelID"]; exists {
		t.Fatalf("app failure unexpectedly has channelID: %#v", record)
	}
	if _, exists := record["context"]; exists {
		t.Fatalf("app failure unexpectedly has context: %#v", record)
	}
	if strings.Contains(raw, "stale") {
		t.Fatalf("failure cache leaked access token: %s", raw)
	}
	retryWarns := 0
	persistedErrors := 0
	for _, entry := range logger.snapshot() {
		if strings.Contains(entry.message, "Received Twitch 401. Refreshing token and retrying request.") {
			retryWarns++
			if entry.fields["attempt"] == 0 || entry.fields["maxRetries"] != 3 {
				t.Fatalf("retry log fields = %#v", entry.fields)
			}
		}
		if strings.Contains(entry.message, "Twitch 401 persisted after retries. Continuing workflow.") {
			persistedErrors++
			if entry.fields["retriesAttempted"] != 3 {
				t.Fatalf("persisted log fields = %#v", entry.fields)
			}
		}
	}
	if retryWarns != 3 || persistedErrors != 1 {
		t.Fatalf("retryWarns=%d persistedErrors=%d", retryWarns, persistedErrors)
	}
	assertNoCredentialsLogged(t, logger, "stale", "secret-1")
	if clock.Now().Sub(initial) != 9*time.Second {
		t.Fatalf("clock advance = %v, want 9s", clock.Now().Sub(initial))
	}
}

func TestHelixNon401ReturnsResponseWithoutRetry(t *testing.T) {
	env, clock, _, doer, cache, _, _ := newTestFixture()
	cache.values["app:twitch:token"] = "app-token"
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		response := testResponse(429, `{"error":"Too Many Requests"}`)
		response.Header.Set("Retry-After", "30")
		return response, nil
	}
	client := New(env)
	response, err := client.Helix(context.Background(), platformTwitchAuthApp(), http.MethodGet, "streams", nil, nil)
	if err != nil {
		t.Fatalf("Helix: %v", err)
	}
	if response.Status != 429 || response.Header.Get("Retry-After") != "30" {
		t.Fatalf("response = %+v", response)
	}
	if len(doer.snapshot()) != 1 {
		t.Fatalf("HTTP calls = %d, want 1", len(doer.snapshot()))
	}
	if len(clock.sleepValues()) != 0 {
		t.Fatalf("sleeps = %v", clock.sleepValues())
	}
	for key := range cache.values {
		if strings.HasPrefix(key, oauthAPIFailurePrefix) {
			t.Fatalf("non-401 cached API failure: %s", key)
		}
	}
}

func TestHelixModeratorUsesBotTokenAndBotAccountID(t *testing.T) {
	env, _, _, doer, cache, _, _ := newTestFixture()
	seedAccountHash(cache, "twitch", BotAccountID, map[string]string{
		"access_token":    "bot-token",
		"has_permissions": "true",
	})
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(200, `{"data":[]}`), nil
	}
	query := url.Values{"broadcaster_id": {"channel-1"}, "moderator_id": {"999"}}
	client := New(env)
	response, err := client.Helix(context.Background(), platformTwitchAuthModerator(), http.MethodGet,
		"chat/chatters", query, nil)
	if err != nil {
		t.Fatalf("Helix: %v", err)
	}
	if response.Status != 200 {
		t.Fatalf("status = %d", response.Status)
	}
	calls := doer.snapshot()
	if len(calls) != 1 {
		t.Fatalf("HTTP calls = %d", len(calls))
	}
	if got := calls[0].header.Get("Authorization"); got != "Bearer bot-token" {
		t.Fatalf("Authorization = %q", got)
	}
	parsed, err := url.Parse(calls[0].url)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if parsed.Query().Get("moderator_id") != BotAccountID {
		t.Fatalf("moderator_id = %q, want %q", parsed.Query().Get("moderator_id"), BotAccountID)
	}
	if parsed.Query().Get("broadcaster_id") != "channel-1" {
		t.Fatalf("broadcaster_id = %q", parsed.Query().Get("broadcaster_id"))
	}
	if query.Get("moderator_id") != "999" {
		t.Fatalf("caller query mutated: %v", query)
	}
	if cache.hashes["app:twitch:bot"]["access_token"] != "bot-token" {
		t.Fatalf("app:twitch:bot = %#v", cache.hashes["app:twitch:bot"])
	}
}

func TestHelixBot401RetriesWithCachedToken(t *testing.T) {
	env, clock, _, doer, cache, _, _ := newTestFixture()
	seedAccountHash(cache, "twitch", BotAccountID, map[string]string{
		"access_token":    "bot-token",
		"has_permissions": "true",
	})
	attempt := 0
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		attempt++
		if attempt == 1 {
			return testResponse(401, `{"error":"Unauthorized"}`), nil
		}
		return testResponse(200, `{"data":[]}`), nil
	}
	client := New(env)
	response, err := client.HelixWithOptions(context.Background(), platformTwitchAuthBot(), http.MethodGet,
		"streams", nil, nil, HelixOptions{RetryDelays: []time.Duration{25 * time.Millisecond}})
	if err != nil {
		t.Fatalf("Helix: %v", err)
	}
	if response.Status != 200 {
		t.Fatalf("status = %d", response.Status)
	}
	calls := doer.snapshot()
	if len(calls) != 2 {
		t.Fatalf("HTTP calls = %d, want 2", len(calls))
	}
	for _, call := range calls {
		if call.header.Get("Authorization") != "Bearer bot-token" {
			t.Fatalf("Authorization = %q", call.header.Get("Authorization"))
		}
	}
	if sleeps := clock.sleepValues(); len(sleeps) != 1 || sleeps[0] != 25*time.Millisecond {
		t.Fatalf("sleeps = %v", sleeps)
	}
}

func TestHelixStreamer401RefreshesTokenAndRetries(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	initialUnix := clock.Now().Unix()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"name":            "日本語😀",
		"access_token":    "old-access",
		"refresh_token":   "old-refresh",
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
		if req.URL.Host == "id.twitch.tv" {
			return testResponse(200, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`), nil
		}
		if req.Header.Get("Authorization") == "Bearer new-access" {
			return testResponse(200, `{"data":[{"user_id":"7","user_name":"日本語😀"}]}`), nil
		}
		return testResponse(401, `{"error":"Unauthorized"}`), nil
	}
	client := New(env)
	client.store = store
	response, err := client.HelixWithOptions(context.Background(), platformTwitchAuthStreamer("42", ""), http.MethodGet,
		"channels/followers", url.Values{"broadcaster_id": {"42"}}, nil,
		HelixOptions{Worker: "follow_ledger", Operation: "fetch_followers_page", RequestMethod: http.MethodGet})
	if err != nil {
		t.Fatalf("HelixWithOptions: %v", err)
	}
	if response.Status != 200 || string(response.Body) != `{"data":[{"user_id":"7","user_name":"日本語😀"}]}` {
		t.Fatalf("response = %+v body=%s", response, response.Body)
	}
	calls := doer.snapshot()
	if len(calls) != 3 {
		t.Fatalf("HTTP calls = %d, want 3 (helix 401, oauth, helix retry): %+v", len(calls), calls)
	}
	if calls[0].header.Get("Authorization") != "Bearer old-access" {
		t.Fatalf("initial Authorization = %q", calls[0].header.Get("Authorization"))
	}
	if calls[1].url != oauthTokenURL {
		t.Fatalf("oauth URL = %q", calls[1].url)
	}
	if calls[2].header.Get("Authorization") != "Bearer new-access" {
		t.Fatalf("retry Authorization = %q", calls[2].header.Get("Authorization"))
	}
	if sleeps := clock.sleepValues(); len(sleeps) != 1 || sleeps[0] != time.Second {
		t.Fatalf("sleeps = %v", sleeps)
	}
	if len(store.updates) != 1 {
		t.Fatalf("store updates = %d", len(store.updates))
	}
	expectedExpiresAt := initialUnix + 3600
	if store.updates[0].id != "42" || store.updates[0].expiresAt != expectedExpiresAt {
		t.Fatalf("update = %+v, expected expiresAt %d", store.updates[0], expectedExpiresAt)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["access_token"] != "new-access" || hash["refresh_token"] != "new-refresh" ||
		hash["expires_at"] != strconv.FormatInt(expectedExpiresAt, 10) ||
		hash["has_permissions"] != "true" || hash["up_to_date_permissions"] != "true" {
		t.Fatalf("account cache after refresh = %#v", hash)
	}
	if len(store.invalidated) != 0 {
		t.Fatalf("unexpected invalidation: %v", store.invalidated)
	}
	if _, exists := cache.values["locks:refresh:twitch:42"]; exists {
		t.Fatal("refresh lock was not released")
	}
	assertNoCredentialsLogged(t, logger, "old-access", "new-access", "old-refresh", "new-refresh", "secret-1")
}

func TestHelixStreamer401RefreshUnavailableReturns503Response(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":    "old-access",
		"refresh_token":   "",
		"has_permissions": "true",
	})
	bodyText := `{"error":"Unauthorized","message":"bad token"}`
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Host == "id.twitch.tv" {
			t.Fatal("unexpected oauth call without refresh token")
		}
		return testResponse(401, bodyText), nil
	}
	client := New(env)
	client.store = store
	response, err := client.HelixWithOptions(context.Background(), platformTwitchAuthStreamer("42", ""),
		http.MethodGet, "channels/followers", url.Values{"broadcaster_id": {"42"}}, nil,
		HelixOptions{Worker: "follow_ledger", Operation: "fetch_followers_page"})
	if err != nil {
		t.Fatalf("Helix: %v", err)
	}
	if response.Status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 transient refresh-unavailable response", response.Status)
	}
	var synthetic map[string]any
	if err := json.Unmarshal(response.Body, &synthetic); err != nil {
		t.Fatalf("synthetic response body %q: %v", response.Body, err)
	}
	if synthetic["message"] != "Unable to refresh Twitch streamer token" ||
		synthetic["status"] != float64(http.StatusServiceUnavailable) || synthetic["error"] == "" {
		t.Fatalf("synthetic response body = %#v", synthetic)
	}
	if len(doer.snapshot()) != 1 {
		t.Fatalf("HTTP calls = %d, want 1", len(doer.snapshot()))
	}
	if suspicious := clock.sleepValues(); len(suspicious) != 0 {
		t.Fatalf("unexpected sleeps after refresh failure: %v", suspicious)
	}
	if len(store.updates) != 0 || len(store.invalidated) != 0 {
		t.Fatalf("store changed unexpectedly: %+v %+v", store.updates, store.invalidated)
	}
	key := oauthAPIFailurePrefix + strconv.FormatInt(clock.Now().UnixMilli(), 10)
	raw, ok := cache.values[key]
	if !ok {
		t.Fatalf("missing API failure record; values=%v", cache.values)
	}
	if ttl := cache.ttls[key]; ttl != 86400*time.Second {
		t.Fatalf("API failure TTL = %v", ttl)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatalf("decode API failure: %v", err)
	}
	if record["channelID"] != "42" {
		t.Fatalf("channelID = %#v", record["channelID"])
	}
	contextMap, _ := record["context"].(map[string]any)
	if contextMap["channelID"] != "42" {
		t.Fatalf("context = %#v", record["context"])
	}
	headers, _ := record["headers"].(map[string]any)
	if headers["Authorization"] != "Bearer <token_length:10>" {
		t.Fatalf("headers = %#v", headers)
	}
	if strings.Contains(raw, "old-access") {
		t.Fatalf("failure cache leaked token: %s", raw)
	}
	assertNoCredentialsLogged(t, logger, "old-access", "secret-1")
}

func TestHelixBodyUTF8AndQueryEncoding(t *testing.T) {
	env, _, _, doer, cache, _, _ := newTestFixture()
	cache.values["app:twitch:token"] = "app-token"
	responseBody := "ok-😀-中文"
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(200, responseBody), nil
	}
	message := "Hello 😀 中文 e\u0301 <tag> & \"quoted\""
	client := New(env)
	response, err := client.Helix(context.Background(), platformTwitchAuthApp(), http.MethodPost,
		"chat/messages", nil, map[string]any{"broadcaster_id": "42", "message": message})
	if err != nil {
		t.Fatalf("Helix POST: %v", err)
	}
	if string(response.Body) != responseBody {
		t.Fatalf("response body = %q", response.Body)
	}
	calls := doer.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	rawBody := calls[0].body
	for _, expected := range []string{"😀", "中文", "<tag>", " & "} {
		if !strings.Contains(string(rawBody), expected) {
			t.Fatalf("request body %q missing literal %q", rawBody, expected)
		}
	}
	if strings.Contains(string(rawBody), `\u003c`) {
		t.Fatalf("request body HTML-escaped: %q", rawBody)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawBody, &decoded); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if decoded["message"] != message {
		t.Fatalf("round-trip message = %q, want %q", decoded["message"], message)
	}
	if calls[0].header.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", calls[0].header.Get("Content-Type"))
	}

	if _, err := client.Helix(context.Background(), platformTwitchAuthApp(), http.MethodGet, "users",
		url.Values{"login": {"é😀"}}, nil); err != nil {
		t.Fatalf("Helix GET: %v", err)
	}
	calls = doer.snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	parsed, err := url.Parse(calls[1].url)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if got := parsed.Query().Get("login"); got != "é😀" {
		t.Fatalf("decoded unicode query = %q", got)
	}
	if !strings.Contains(calls[1].url, "%C3%A9") || !strings.Contains(calls[1].url, "%F0%9F%98%80") {
		t.Fatalf("query not UTF-8 percent encoded: %q", calls[1].url)
	}
}

func TestHelixHonorsCancellation(t *testing.T) {
	env, _, _, doer, cache, _, _ := newTestFixture()
	cache.values["app:twitch:token"] = "app-token"
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		t.Fatal("HTTP handler should not run for already cancelled request")
		return nil, nil
	}
	client := New(env)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Helix(ctx, platformTwitchAuthApp(), http.MethodGet, "users", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancel err = %v", err)
	}
	if len(doer.snapshot()) != 0 {
		t.Fatalf("HTTP calls = %d, want 0", len(doer.snapshot()))
	}

	liveCtx, liveCancel := context.WithCancel(context.Background())
	defer liveCancel()
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		liveCancel()
		return nil, req.Context().Err()
	}
	if _, err := client.Helix(liveCtx, platformTwitchAuthApp(), http.MethodGet, "users", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-request cancel err = %v", err)
	}
}

func TestHelixMissingAppTokenReturnsError(t *testing.T) {
	env, _, _, doer, _, _, _ := newTestFixture()
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(400, `{"status":400,"message":"invalid client"}`), nil
	}
	client := New(env)
	_, err := client.Helix(context.Background(), platformTwitchAuthApp(), http.MethodGet, "users", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "Failed to get Twitch app token") {
		t.Fatalf("err = %v", err)
	}
}

func TestHelixDisableRetriesReturns401WithoutRefreshOrDiagnostics(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":    "old-access",
		"refresh_token":   "old-refresh",
		"has_permissions": "true",
	})
	bodyText := `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Host == "id.twitch.tv" {
			t.Fatal("direct fetch must not attempt a token refresh")
		}
		return testResponse(401, bodyText), nil
	}
	client := New(env)
	client.store = store
	response, err := client.HelixWithOptions(context.Background(), platformTwitchAuthStreamer("42", ""),
		http.MethodDelete, "channels/vips", url.Values{"broadcaster_id": {"42"}, "user_id": {"7"}}, nil,
		HelixOptions{DisableRetries: true})
	if err != nil {
		t.Fatalf("HelixWithOptions: %v", err)
	}
	if response.Status != http.StatusUnauthorized || string(response.Body) != bodyText {
		t.Fatalf("response = %+v", response)
	}
	if calls := len(doer.snapshot()); calls != 1 {
		t.Fatalf("HTTP calls = %d, want 1", calls)
	}
	if sleeps := clock.sleepValues(); len(sleeps) != 0 {
		t.Fatalf("unexpected sleeps: %v", sleeps)
	}
	if len(store.updates) != 0 || len(store.invalidated) != 0 {
		t.Fatalf("direct fetch mutated stored tokens: updates=%+v invalidated=%v", store.updates, store.invalidated)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["access_token"] != "old-access" || hash["refresh_token"] != "old-refresh" ||
		hash["has_permissions"] != "true" {
		t.Fatalf("direct fetch changed account cache: %#v", hash)
	}
	for key := range cache.values {
		if strings.HasPrefix(key, oauthAPIFailurePrefix) {
			t.Fatalf("direct fetch unexpectedly cached OAuth API failure: %s", key)
		}
	}
	for _, entry := range logger.snapshot() {
		if strings.Contains(entry.message, "Twitch 401") {
			t.Fatalf("direct fetch unexpectedly logged 401 retry handling: %+v", entry)
		}
	}
}

func TestHelixDefaultDirectFetchReturns401WithoutRefreshOrInvalidation(t *testing.T) {
	env, clock, logger, doer, cache, _, store := newTestFixture()
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"access_token":    "old-access",
		"refresh_token":   "old-refresh",
		"has_permissions": "true",
	})
	bodyText := `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Host == "id.twitch.tv" {
			t.Fatal("direct fetch must not attempt a token refresh")
		}
		return testResponse(401, bodyText), nil
	}
	client := New(env)
	client.store = store
	response, err := client.Helix(context.Background(), platformTwitchAuthStreamer("42", ""),
		http.MethodGet, "users", url.Values{"login": {"ñandú"}}, nil)
	if err != nil {
		t.Fatalf("Helix: %v", err)
	}
	if response.Status != http.StatusUnauthorized || string(response.Body) != bodyText {
		t.Fatalf("response = %+v", response)
	}
	if calls := len(doer.snapshot()); calls != 1 {
		t.Fatalf("HTTP calls = %d, want 1", calls)
	}
	if sleeps := clock.sleepValues(); len(sleeps) != 0 {
		t.Fatalf("unexpected sleeps: %v", sleeps)
	}
	if len(store.updates) != 0 || len(store.invalidated) != 0 {
		t.Fatalf("direct fetch mutated stored tokens: updates=%+v invalidated=%v", store.updates, store.invalidated)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["access_token"] != "old-access" || hash["refresh_token"] != "old-refresh" ||
		hash["has_permissions"] != "true" {
		t.Fatalf("direct fetch changed account cache: %#v", hash)
	}
	for key := range cache.values {
		if strings.HasPrefix(key, oauthAPIFailurePrefix) {
			t.Fatalf("direct fetch unexpectedly cached OAuth API failure: %s", key)
		}
	}
	for _, entry := range logger.snapshot() {
		if strings.Contains(entry.message, "Twitch 401") {
			t.Fatalf("direct fetch unexpectedly logged 401 retry handling: %+v", entry)
		}
	}
}

func TestHelixDiagnosticsSanitizeURLAndKeepFailureReason(t *testing.T) {
	env, clock, _, doer, cache, _, _ := newTestFixture()
	cache.values["app:twitch:token"] = "app-token"
	doer.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		return testResponse(401, `{"error":"Unauthorized","message":"bad token 中文😀"}`), nil
	}
	client := New(env)
	requestURL := "https://api-user:api-pass@api.twitch.tv/helix/users?login=secret-login#section"
	_, err := client.HelixWithOptions(context.Background(), platformTwitchAuthApp(), http.MethodGet,
		"users", url.Values{"login": {"secret-login"}}, nil, HelixOptions{
			Worker:        "test_worker",
			Operation:     "diag",
			RequestURL:    requestURL,
			RetryDelays:   []time.Duration{time.Millisecond},
			RequestMethod: http.MethodGet,
		})
	if err != nil {
		t.Fatalf("HelixWithOptions: %v", err)
	}
	key := oauthAPIFailurePrefix + strconv.FormatInt(clock.Now().UnixMilli(), 10)
	raw := cache.values[key]
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatalf("decode diagnostics: %v", err)
	}
	if record["url"] != "https://api.twitch.tv/helix/users" {
		t.Fatalf("diagnostic url = %q, want sanitized URL", record["url"])
	}
	if record["endpoint"] != "users" || record["responseBody"] != "" {
		t.Fatalf("diagnostic record = %#v", record)
	}
	for _, secret := range []string{"api-user", "api-pass", "secret-login", "section", "#"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("diagnostics leaked %q: %s", secret, raw)
		}
	}
}
