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

	"dimacron/internal/core"
)

func TestHelixStreamerRefreshesAfter401(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("9", "stale-token", "refresh-9", time.Hour)
	h.http.handler = func(_ int, req recordedRequest) (*http.Response, error) {
		if strings.HasPrefix(req.URL, tokenURL) {
			return refreshOK("fresh-token", "refresh-10", 3600)(0, req)
		}
		if req.Header.Get("Authorization") == "Bearer stale-token" {
			return jsonResponse(401, `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`), nil
		}
		return jsonResponse(200, `{"data":[{"to_name":"Señor 🐻"}],"total":1}`), nil
	}
	resp, err := h.c.HelixStreamer(context.Background(), "9", Request{
		Path: "channels/followers", Query: url.Values{"broadcaster_id": {"9"}, "first": {"100"}},
		RawQuery: "after=c%C3%B1", Worker: "follow_ledger", Operation: "fetch_followers_page",
		Context: core.Fields{"cursor": "cñ"},
	})
	if err != nil || !resp.OK() {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	var body struct {
		Data []struct {
			ToName string `json:"to_name"`
		} `json:"data"`
	}
	if err := resp.Decode(&body); err != nil || body.Data[0].ToName != "Señor 🐻" {
		t.Fatalf("decode %+v %v", body, err)
	}
	first := h.http.requests[0]
	if first.URL != HelixBaseURL+"/channels/followers?broadcaster_id=9&first=100&after=c%C3%B1" ||
		first.Header.Get("Client-Id") != testClientID || first.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("request %+v", first)
	}
	if got := h.clock.slept(); !reflect.DeepEqual(got, []time.Duration{time.Second}) {
		t.Fatalf("retry delay %v", got)
	}
	h.assertNoSecrets("stale-token", "fresh-token", "refresh-9", "refresh-10")
}

func TestHelixStreamerRefreshUnavailable(t *testing.T) {
	h := newHarness(t)
	h.addStreamer("9", "stale-token", "dead-refresh", time.Hour)
	h.http.handler = func(_ int, req recordedRequest) (*http.Response, error) {
		if strings.HasPrefix(req.URL, tokenURL) {
			return jsonResponse(400, `{"status":400,"message":"Invalid refresh token"}`), nil
		}
		return jsonResponse(401, `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`), nil
	}
	resp, err := h.c.HelixStreamer(context.Background(), "9", Request{Path: "goals", Query: url.Values{"broadcaster_id": {"9"}}})
	var helixErr *HelixError
	if !errors.As(err, &helixErr) || !errors.Is(err, ErrRefreshUnavailable) || helixErr.Status != 503 ||
		helixErr.Response == nil || helixErr.Response.Status != 401 || resp == nil {
		t.Fatalf("err %v", err)
	}
	if len(h.clock.slept()) != 0 {
		t.Fatal("must stop retrying when no new token exists")
	}
	failures := h.kv.diagnostics("oauth:failures:api:")
	if len(failures) != 1 || !strings.Contains(failures[0], "Bearer <token_length:11>") || !strings.Contains(failures[0], `"endpoint":"goals"`) ||
		!strings.Contains(failures[0], `"channelID":"9"`) {
		t.Fatalf("api failure %v", failures)
	}
	h.assertNoSecrets("stale-token", "dead-refresh")
}

func TestHelixStreamerWithoutPermission(t *testing.T) {
	h := newHarness(t)
	h.cacheAccount("9", "a", "r", time.Hour)
	_ = h.kv.HSet(context.Background(), accountDataKey("9"), "has_permissions", "false")
	_, err := h.c.HelixStreamer(context.Background(), "9", Request{Path: "goals"})
	var helixErr *HelixError
	if !errors.As(err, &helixErr) || helixErr.Status != 403 || helixErr.Message != msgStreamerNoPerms || h.http.count() != 0 {
		t.Fatalf("err %v", err)
	}
	_, err = h.c.HelixStreamer(context.Background(), "9", Request{Path: "goals", UnauthorizedStatus: 401})
	if !errors.As(err, &helixErr) || helixErr.Status != 401 || !errors.Is(err, ErrTokenUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestHelixAppPersistent401IsReturnedAndRecorded(t *testing.T) {
	h := newHarness(t)
	h.kv.setStr(appTokenKey, "app-token-value")
	h.http.handler = func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(401, `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`), nil
	}
	resp, err := h.c.HelixApp(context.Background(), Request{Path: "streams", Query: url.Values{"user_id": {"1"}}, Operation: "reconcile_current_stream"})
	if err != nil || resp.Status != 401 || h.http.count() != 4 {
		t.Fatalf("resp %+v err %v calls %d", resp, err, h.http.count())
	}
	if got := h.clock.slept(); !reflect.DeepEqual(got, defaultRetryDelays) {
		t.Fatalf("delays %v", got)
	}
	problem, err := resp.Problem()
	if err != nil || problem.Status != 401 || problem.Error != "Unauthorized" || problem.Message != "Invalid OAuth token" {
		t.Fatalf("problem %+v %v", problem, err)
	}
	failures := h.kv.diagnostics("oauth:failures:api:")
	if len(failures) != 1 || !strings.Contains(failures[0], `"responseStatus":401`) || !strings.Contains(failures[0], `"clientId":"test-client-id"`) {
		t.Fatalf("failures %v", failures)
	}
	if !h.hasLog("Twitch 401 persisted after retries") {
		t.Fatal("missing persisted-401 diagnostic")
	}
	h.assertNoSecrets("app-token-value")
}

func TestHelixAppTokenFailureIs500(t *testing.T) {
	h := newHarness(t)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) { return nil, errors.New("offline") }
	_, err := h.c.HelixApp(context.Background(), Request{Path: "streams"})
	var helixErr *HelixError
	if !errors.As(err, &helixErr) || helixErr.Status != 500 || helixErr.Message != msgAppTokenFailed {
		t.Fatalf("err %v", err)
	}
}

func TestHelixBotUsesBotTokenAndCustomDelays(t *testing.T) {
	h := newHarness(t)
	h.addStreamer(BotAccountID, "bot-token", "bot-refresh", time.Hour)
	h.http.handler = func(n int, req recordedRequest) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer bot-token" || req.Method != http.MethodPost ||
			req.Body != `{"broadcaster_id":"1","moderator_id":"698614112","data":{"message":"¡hola <b>!"}}` {
			t.Errorf("request %+v", req)
		}
		if n == 1 {
			return jsonResponse(401, `{}`), nil
		}
		return jsonResponse(204, ``), nil
	}
	type body struct {
		BroadcasterID string            `json:"broadcaster_id"`
		ModeratorID   string            `json:"moderator_id"`
		Data          map[string]string `json:"data"`
	}
	resp, err := h.c.HelixBot(context.Background(), Request{Method: http.MethodPost, Path: "moderation/warnings",
		JSON: body{"1", BotAccountID, map[string]string{"message": "¡hola <b>!"}}, RetryDelays: []time.Duration{2 * time.Second}})
	if err != nil || resp.Status != 204 {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if got := h.clock.slept(); !reflect.DeepEqual(got, []time.Duration{2 * time.Second}) {
		t.Fatalf("delays %v", got)
	}
}

func TestHelixCancelledDuringRetry(t *testing.T) {
	h := newHarness(t)
	h.kv.setStr(appTokenKey, "app-token-value")
	ctx, cancel := context.WithCancel(context.Background())
	h.http.handler = func(int, recordedRequest) (*http.Response, error) {
		cancel()
		return jsonResponse(401, `{}`), nil
	}
	_, err := h.c.HelixApp(ctx, Request{Path: "streams"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

func TestResponseLimitsAndProblems(t *testing.T) {
	h := newHarness(t)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: ioNopCloser(strings.Repeat("x", maxBodyBytes+1))}, nil
	}
	if _, err := h.c.Helix(context.Background(), Credential{Token: "t"}, Request{Path: "x"}); err == nil {
		t.Fatal("oversized body must fail")
	}
	notJSON := &Response{Status: 502, Body: []byte("<html>bad gateway</html>")}
	if _, err := notJSON.Problem(); err == nil {
		t.Fatal("non-JSON problem must fail like response.json()")
	}
	if (&Response{Status: 299}).OK() != true || (&Response{Status: 300}).OK() || (*Response)(nil).OK() {
		t.Fatal("OK range")
	}
	if got := (Request{Path: "/users"}).URL(HelixBaseURL + "/"); got != HelixBaseURL+"/users" {
		t.Fatalf("url %s", got)
	}
}
