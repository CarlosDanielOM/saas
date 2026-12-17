package twitch

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const tokenURL = OAuthBaseURL + "/token"

func refreshOK(access, refresh string, expiresIn int) func(int, recordedRequest) (*http.Response, error) {
	return func(_ int, req recordedRequest) (*http.Response, error) {
		if req.URL != tokenURL {
			return nil, errors.New("unexpected " + req.URL)
		}
		return jsonResponse(200, `{"access_token":"`+access+`","refresh_token":"`+refresh+`","expires_in":`+
			jsNumberString(float64(expiresIn))+`,"scope":[],"token_type":"bearer"}`), nil
	}
}

// addStreamer stores a streamer in Mongo and the cache.
func (h *harness) addStreamer(id, access, refresh string, ttl time.Duration) {
	h.addUser(h.twitchAccount(id, "streamer"+id, access, refresh), nil)
	h.cacheAccount(id, access, refresh, ttl)
}

func TestAccessTokenReturnsCachedToken(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "live-access", "live-refresh", time.Hour)
	token, err := h.c.AccessToken(context.Background(), "1", "")
	if err != nil || token.Reveal() != "live-access" || h.http.count() != 0 {
		t.Fatalf("token %v err %v requests %d", token, err, h.http.count())
	}
	if !h.hasLog("returning_cached_token") {
		t.Fatal("missing debug diagnostic")
	}
	h.assertNoSecrets("live-access", "live-refresh")
}

func TestAccessTokenRefreshesNearExpiryAndRotates(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "old-access", "old-refresh", 100*time.Second) // inside the 300 s skew
	h.http.handler = refreshOK("new-access", "new-refresh", 14400)

	token, err := h.c.AccessToken(context.Background(), "1", "")
	if err != nil || token.Reveal() != "new-access" {
		t.Fatalf("token %v err %v", token, err)
	}
	req := h.http.requests[0]
	form, _ := url.ParseQuery(req.Body)
	if req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
		form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "old-refresh" ||
		form.Get("client_id") != testClientID || form.Get("client_secret") != testClientSecret || strings.Contains(req.URL, "secret") {
		t.Fatalf("refresh request %+v", req)
	}
	cache := h.kv.hash(accountDataKey("1"))
	wantExpiry := jsNumberString(float64(h.nowSec() + 14400))
	if cache["access_token"] != "new-access" || cache["refresh_token"] != "new-refresh" || cache["expires_at"] != wantExpiry ||
		cache["has_permissions"] != "true" || cache["up_to_date_permissions"] != "true" {
		t.Fatalf("cache %v", cache)
	}
	if len(h.users.updates) != 1 {
		t.Fatalf("updates %d", len(h.users.updates))
	}
	update := h.users.updates[0]
	if update.id != "1" || setValue(t, update.set, "accounts.$.access_token_expires_at") != int32(h.nowSec()+14400) ||
		setValue(t, update.set, "accounts.$.has_permissions") != true || !update.now.Equal(h.clock.Now()) {
		t.Fatalf("update %+v", update)
	}
	for key, want := range map[string]string{"accounts.$.access_token": "new-access", "accounts.$.refresh_token": "new-refresh"} {
		doc := setValue(t, update.set, key).(bson.D)
		enc := EncryptedToken{IV: doc[0].Value.(string), Content: doc[1].Value.(string)}
		if plain, err := h.c.DecryptToken(enc); err != nil || plain.Reveal() != want {
			t.Fatalf("%s decrypts to %q (%v)", key, plain.Reveal(), err)
		}
	}
	if _, held := h.kv.str(refreshLockKey("1")); held {
		t.Fatal("refresh lock was not released")
	}
	h.assertNoSecrets("old-access", "old-refresh", "new-access", "new-refresh")
}

func TestRefreshRetriesServerErrorsWithBackoff(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "", "old-refresh", 0)
	h.http.handler = func(n int, req recordedRequest) (*http.Response, error) {
		if n < 3 {
			return jsonResponse(503, `{"message":"busy"}`), nil
		}
		return refreshOK("a3", "r3", 3600)(n, req)
	}
	token, err := h.c.AccessToken(context.Background(), "1", "")
	if err != nil || token.Reveal() != "a3" || h.http.count() != 3 {
		t.Fatalf("token %v err %v calls %d", token, err, h.http.count())
	}
	if got := h.clock.slept(); !reflect.DeepEqual(got, []time.Duration{400 * time.Millisecond, 900 * time.Millisecond}) {
		t.Fatalf("backoff %v", got)
	}
}

func TestRefreshNetworkFailureIsTransient(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "", "old-refresh", 0)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	}
	_, err := h.c.AccessToken(context.Background(), "1", "")
	var tokenErr *TokenError
	if !errors.As(err, &tokenErr) || !errors.Is(err, ErrTokenUnavailable) || tokenErr.Kind != refreshTransient || h.http.count() != 3 {
		t.Fatalf("err %v calls %d", err, h.http.count())
	}
	if h.kv.hash(accountDataKey("1"))["refresh_token"] != "old-refresh" || len(h.users.updates) != 0 {
		t.Fatal("a transient failure must not touch stored tokens")
	}
	if !h.hasLog("network_error_after_retries") {
		t.Fatal("missing network diagnostic")
	}
}

func TestPermanentRefreshFailureInvalidatesTokens(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "old-access", "old-refresh-token", 0)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(400, `{"status":400,"message":"Invalid refresh token"}`), nil
	}
	_, err := h.c.AccessToken(context.Background(), "1", "")
	var tokenErr *TokenError
	if !errors.As(err, &tokenErr) || tokenErr.Kind != refreshPermanent || tokenErr.Status != 400 || h.http.count() != 1 {
		t.Fatalf("err %v calls %d", err, h.http.count())
	}
	cache := h.kv.hash(accountDataKey("1"))
	if cache["access_token"] != "" || cache["refresh_token"] != "" || cache["expires_at"] != "" || cache["has_permissions"] != "false" {
		t.Fatalf("cache not invalidated: %v", cache)
	}
	if len(h.users.updates) != 1 {
		t.Fatalf("updates %d", len(h.users.updates))
	}
	set := h.users.updates[0].set
	if setValue(t, set, "accounts.$.has_permissions") != false || setValue(t, set, "accounts.$.access_token_expires_at") != nil ||
		!reflect.DeepEqual(setValue(t, set, "accounts.$.refresh_token"), bson.D{{Key: "iv", Value: nil}, {Key: "content", Value: nil}}) {
		t.Fatalf("invalidation %v", set)
	}
	failures := h.kv.diagnostics("oauth:failures:token_refresh:")
	if len(failures) != 1 || !strings.Contains(failures[0], Secret("old-refresh-token").Fingerprint()) ||
		!strings.Contains(failures[0], `"failureKind":"permanent_failure"`) || !strings.Contains(failures[0], "Invalid refresh token") {
		t.Fatalf("failure record %v", failures)
	}
	h.assertNoSecrets("old-access", "old-refresh-token", "old-refr")
}

func TestRefreshRejectionNeverExportsProviderText(t *testing.T) {
	const refresh = "echoed-refresh-token"
	const marker = "provider-only-detail"
	const echoed = marker + " " + refresh + " " + testClientSecret
	for _, tc := range []struct {
		name, body, kind string
	}{
		{"invalid grant", `{"message":"Invalid grant: ` + echoed + `","error":"` + echoed + `","error_description":"` + echoed + `","extra":"unrelated-body-field"}`, refreshPermanent},
		{"transient", `{"message":"` + echoed + `","error":"` + echoed + `"}`, refreshTransient},
		{"malformed", echoed, refreshTransient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.addStreamer("1", "expired-access", refresh, 0)
			h.http.handler = func(int, recordedRequest) (*http.Response, error) {
				return jsonResponse(400, tc.body), nil
			}
			_, err := h.c.AccessToken(context.Background(), "1", "")
			var tokenErr *TokenError
			if !errors.As(err, &tokenErr) || tokenErr.Kind != tc.kind || tokenErr.Status != 400 {
				t.Fatalf("unexpected OAuth failure: %v", err)
			}
			for _, text := range []string{marker, refresh, testClientSecret, "unrelated-body-field"} {
				if strings.Contains(tokenErr.Message+err.Error(), text) {
					t.Fatal("provider text escaped through the caller error")
				}
			}
			h.assertNoSecrets(marker, refresh, "unrelated-body-field")
			if tc.kind == refreshPermanent {
				consoleInvalidated := false
				for _, entry := range h.log.entries {
					if entry.fields["action"] == "tokens_invalidated" {
						consoleInvalidated = true
					}
				}
				logs := strings.Join(h.kv.diagnostics("logger:"), "\n")
				failures := h.kv.diagnostics("oauth:failures:token_refresh:")
				if !consoleInvalidated || !strings.Contains(logs, "tokens_invalidated") ||
					!strings.Contains(logs, "refresh_failed") || len(failures) != 1 ||
					!strings.Contains(failures[0], `"responseBody":"[redacted]"`) {
					t.Fatal("missing console, cache log or OAuth failure diagnostic")
				}
			}
		})
	}
}

func TestPermanentFailureAfterConcurrentRotationKeepsTokens(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "", "consumed-refresh", 0)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) {
		// Another process rotated the token while this request was in flight.
		h.kv.setHash(accountDataKey("1"), map[string]string{"id": "1", "access_token": "rotated-access",
			"refresh_token": "rotated-refresh", "expires_at": jsNumberString(float64(h.nowSec() + 3600)), "has_permissions": "true"})
		return jsonResponse(400, `{"status":400,"message":"Invalid refresh token"}`), nil
	}
	token, err := h.c.AccessToken(context.Background(), "1", "")
	if err != nil || token.Reveal() != "rotated-access" || len(h.users.updates) != 0 {
		t.Fatalf("token %v err %v updates %d", token, err, len(h.users.updates))
	}
	if h.kv.hash(accountDataKey("1"))["refresh_token"] != "rotated-refresh" {
		t.Fatal("rotated tokens must survive")
	}
	h.assertNoSecrets("consumed-refresh", "rotated-access", "rotated-refresh")
}

func TestRejectedTokenForcesRefresh(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "rejected-access", "refresh-1", time.Hour)
	h.http.handler = refreshOK("fresh-access", "refresh-2", 3600)
	token, err := h.c.AccessToken(context.Background(), "1", "rejected-access")
	if err != nil || token.Reveal() != "fresh-access" || h.http.count() != 1 {
		t.Fatalf("token %v err %v", token, err)
	}
	// Twitch handing back the rejected token is still a failure.
	h2 := newHarness(t)
	h2.addStreamer("1", "same", "refresh-1", time.Hour)
	h2.http.handler = refreshOK("same", "refresh-2", 3600)
	if _, err := h2.c.AccessToken(context.Background(), "1", "same"); !errors.Is(err, ErrTokenUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestAccessTokenWaitsForConcurrentRefresh(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "", "refresh-1", 0)
	h.kv.setStr(refreshLockKey("1"), "other-process")
	reads := 0
	h.kv.onHGet = func(key, field string) {
		if field == "access_token" {
			reads++
			if reads == 3 { // read 1 is the initial check, read 2 the first poll
				h.kv.HSet(context.Background(), key, "access_token", "winner-access", "expires_at",
					jsNumberString(float64(h.clock.Now().Unix()+3600)))
			}
		}
	}
	token, err := h.c.AccessToken(context.Background(), "1", "")
	if err != nil || token.Reveal() != "winner-access" || h.http.count() != 0 {
		t.Fatalf("token %v err %v calls %d", token, err, h.http.count())
	}
	if v, _ := h.kv.str(refreshLockKey("1")); v != "other-process" {
		t.Fatal("must not release another process's lock")
	}
}

func TestAccessTokenTakesOverWhenWinnerFails(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "", "refresh-1", 0)
	h.kv.setStr(refreshLockKey("1"), "other-process")
	h.kv.onExist = func(key string) { h.kv.Del(context.Background(), key) } // winner gave up
	h.http.handler = refreshOK("takeover-access", "refresh-2", 3600)
	token, err := h.c.AccessToken(context.Background(), "1", "")
	if err != nil || token.Reveal() != "takeover-access" || h.http.count() != 1 {
		t.Fatalf("token %v err %v", token, err)
	}
	if !h.hasLog("refresh_lock_takeover") {
		t.Fatal("missing takeover diagnostic")
	}
}

func TestAccessTokenGivesUpWhenLockStaysHeld(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("1", "", "refresh-1", 0)
	h.kv.setStr(refreshLockKey("1"), "other-process")
	_, err := h.c.AccessToken(context.Background(), "1", "")
	var tokenErr *TokenError
	if !errors.As(err, &tokenErr) || tokenErr.Reason != "refresh_lock_unavailable" || h.http.count() != 0 {
		t.Fatalf("err %v", err)
	}
	slept := h.clock.slept()
	if len(slept) != 30 || slept[0] != refreshWaitPoll {
		t.Fatalf("polls %d", len(slept))
	}
}

func TestAccessTokenWithoutRefreshToken(t *testing.T) {
	h := newHarness(t)
	_, err := h.c.AccessToken(context.Background(), "404", "")
	var tokenErr *TokenError
	if !errors.As(err, &tokenErr) || tokenErr.Reason != "refresh_token_not_found" {
		t.Fatalf("err %v", err)
	}
	if _, held := h.kv.str(refreshLockKey("404")); held {
		t.Fatal("lock leaked")
	}
}

func TestAccessTokenCacheFailure(t *testing.T) {
	h := newHarness(t)
	h.kv.fail["HGet"] = errors.New("cache down")
	_, err := h.c.AccessToken(context.Background(), "1", "")
	var tokenErr *TokenError
	if !errors.As(err, &tokenErr) || tokenErr.Reason != "exception" {
		t.Fatalf("err %v", err)
	}
}

func TestRefreshUserMissingKeepsTokenLossVisible(t *testing.T) {
	h := newHarness(t)
	h.cacheAccount("1", "", "refresh-1", 0) // cached but no Mongo user
	h.http.handler = refreshOK("lost-access", "lost-refresh", 3600)
	_, err := h.c.AccessToken(context.Background(), "1", "")
	if !errors.Is(err, ErrTokenUnavailable) || !h.hasLog("token_refresh_store_failed") {
		t.Fatalf("err %v", err)
	}
	h.assertNoSecrets("lost-access", "lost-refresh")
}

func TestAppTokenCachedOrFetched(t *testing.T) {
	h := newHarness(t)
	h.http.handler = func(_ int, req recordedRequest) (*http.Response, error) {
		form, _ := url.ParseQuery(req.Body)
		if form.Get("grant_type") != "client_credentials" {
			t.Errorf("grant %q", form.Get("grant_type"))
		}
		return jsonResponse(200, `{"access_token":"app-access","expires_in":5011234,"token_type":"bearer"}`), nil
	}
	for range 2 {
		token, err := h.c.AppToken(context.Background())
		if err != nil || token.Reveal() != "app-access" {
			t.Fatalf("token %v err %v", token, err)
		}
	}
	if h.http.count() != 1 || h.kv.ttl[appTokenKey] != 5011234*time.Second {
		t.Fatalf("calls %d ttl %v", h.http.count(), h.kv.ttl[appTokenKey])
	}

	bad := newHarness(t)
	bad.http.handler = func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(400, `{"status":400,"message":"invalid client"}`), nil
	}
	if _, err := bad.c.AppToken(context.Background()); !errors.Is(err, ErrTokenUnavailable) {
		t.Fatalf("err %v", err)
	}
	noTTL := newHarness(t)
	noTTL.http.handler = func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(200, `{"access_token":"x-token","expires_in":"soon"}`), nil
	}
	if _, err := noTTL.c.AppToken(context.Background()); err == nil {
		t.Fatal("invalid expires_in must fail like EX NaN")
	}
	noTTL.assertNoSecrets("x-token")
}

func TestBotTokenMirrorsToCache(t *testing.T) {
	h := newHarness(t)
	h.addStreamer(BotAccountID, "bot-access", "bot-refresh", time.Hour)
	token, err := h.c.BotToken(context.Background())
	if err != nil || token.Reveal() != "bot-access" || h.kv.hash(botTokenKey)["access_token"] != "bot-access" {
		t.Fatalf("token %v err %v", token, err)
	}
	empty := newHarness(t)
	if _, err := empty.c.BotCredential(context.Background()); err == nil || err.Error() != msgBotNoPermissions {
		t.Fatalf("err %v", err)
	}
}

func TestStreamerCredentialMessages(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, err := h.c.StreamerCredential(ctx, "77", "")
	if err == nil || err.Error() != "[⚠️] Streamer not found for ID: 77 [/⚠️]" {
		t.Fatalf("err %v", err)
	}
	h.cacheAccount("77", "a", "r", time.Hour)
	h.kv.HSet(ctx, accountDataKey("77"), "has_permissions", "false")
	if _, err := h.c.StreamerCredential(ctx, "77", ""); err == nil || err.Error() != msgStreamerNoPerms {
		t.Fatalf("err %v", err)
	}
	h.kv.HSet(ctx, accountDataKey("77"), "has_permissions", "true")
	cred, err := h.c.StreamerCredential(ctx, "77", "")
	if err != nil || cred.Header().Get("Authorization") != "Bearer a" || cred.Header().Get("Client-Id") != testClientID {
		t.Fatalf("cred %+v err %v", cred, err)
	}
}
