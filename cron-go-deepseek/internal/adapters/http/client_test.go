package httpx

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestNewAndNewClientWiring(t *testing.T) {
	client := New(nil)
	if client.httpClient.Timeout != DefaultTimeout {
		t.Fatalf("New(nil) timeout = %v, want %v", client.httpClient.Timeout, DefaultTimeout)
	}
	if client.httpClient.Transport == nil {
		t.Fatal("New(nil) transport is nil")
	}
	transport, ok := client.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", client.httpClient.Transport)
	}
	if transport.IdleConnTimeout != DefaultIdleConnTimeout || transport.ResponseHeaderTimeout != DefaultResponseHeaderTimeout {
		t.Fatalf("transport timeouts = idle %v, headers %v", transport.IdleConnTimeout, transport.ResponseHeaderTimeout)
	}

	explicit := NewClient(5 * time.Second)
	if explicit.httpClient.Timeout != 5*time.Second {
		t.Fatalf("NewClient(5s) timeout = %v", explicit.httpClient.Timeout)
	}
	noOverall := NewClient(0)
	if noOverall.httpClient.Timeout != 0 {
		t.Fatalf("NewClient(0) timeout = %v, want 0", noOverall.httpClient.Timeout)
	}

	metrics := &fakeMetrics{}
	env := &platform.Env{Vars: fakeVars{"SECRET_KEY": "test"}, Metrics: metrics}
	fromEnv := New(env)
	if fromEnv.httpClient.Timeout != DefaultTimeout {
		t.Fatalf("New(env) timeout = %v", fromEnv.httpClient.Timeout)
	}
	fromEnv.httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, "ok"), nil
	})
	resp, err := fromEnv.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/helix/users"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if got := metrics.snapshot(); len(got) != 1 || got[0].name != "twitch GET" {
		t.Fatalf("observations = %#v", got)
	}
}

func TestProviderLabelsAndOutcomes(t *testing.T) {
	cases := []struct {
		name     string
		target   string
		vars     fakeVars
		wantName string
		wantSkip bool
		method   string
	}{
		{name: "kokoro host match", target: "http://127.0.0.1:8880/v1/audio/speech", vars: fakeVars{"KOKORO_TTS_URL": "http://127.0.0.1:8880/"}, wantName: "kokoro POST", method: http.MethodPost},
		{name: "kokoro default port", target: "https://kokoro.example/speech", vars: fakeVars{"KOKORO_TTS_URL": "https://kokoro.example:443"}, wantName: "kokoro GET"},
		{name: "internal loopback not kokoro", target: "http://127.0.0.1:9999/v1", vars: fakeVars{"KOKORO_TTS_URL": "http://127.0.0.1:8880"}, wantName: "internal-api GET"},
		{name: "twitch", target: "https://api.twitch.tv/helix/users", wantName: "twitch GET"},
		{name: "openrouter", target: "https://openrouter.ai/api/v1/chat/completions", wantName: "openrouter POST", method: http.MethodPost},
		{name: "qdrant substring", target: "http://qdrant-internal:6333/collections", wantName: "qdrant GET"},
		{name: "dima-server", target: "http://dima-server:3000/internal", wantName: "internal-api GET"},
		{name: "external", target: "https://example.com/data", wantName: "external GET"},
		{name: "analytics excluded", target: "http://dima-analytics:4100/ingest", wantSkip: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metrics := &fakeMetrics{}
			client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return jsonResponse(req, 200, "ok"), nil
			}), tc.vars, metrics)
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			resp, err := client.Do(mustRequest(t, method, tc.target))
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || string(body) != "ok" {
				t.Fatalf("body = %q, err = %v", body, err)
			}
			got := metrics.snapshot()
			if tc.wantSkip {
				if len(got) != 0 {
					t.Fatalf("expected no observation, got %#v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("observations = %#v", got)
			}
			if got[0].kind != "http_client" || got[0].name != tc.wantName {
				t.Fatalf("observation = %#v, want name %q", got[0], tc.wantName)
			}
			if got[0].outcome != "200" {
				t.Fatalf("outcome = %q, want 200", got[0].outcome)
			}
		})
	}
}

func TestStatusOutcomesAndTransportError(t *testing.T) {
	for _, status := range []int{302, 404, 500, 503} {
		metrics := &fakeMetrics{}
		client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(req, status, "x"), nil
		}), nil, metrics)
		client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x"))
		if err != nil {
			t.Fatalf("status %d Do: %v", status, err)
		}
		_ = resp.Body.Close()
		got := metrics.snapshot()
		wantOutcome := "error"
		if status < 400 {
			wantOutcome = "302"
		}
		if len(got) != 1 || got[0].outcome != wantOutcome {
			t.Fatalf("status %d observations = %#v, want outcome %q", status, got, wantOutcome)
		}
	}

	metrics := &fakeMetrics{}
	boom := errors.New("transport boom")
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, boom
	}), nil, metrics)
	_, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x"))
	if !errors.Is(err, boom) {
		t.Fatalf("Do error = %v, want transport error", err)
	}
	got := metrics.snapshot()
	if len(got) != 1 || got[0].outcome != "error" {
		t.Fatalf("observations = %#v", got)
	}
}

func TestContextDeadlineIsPropagated(t *testing.T) {
	// Earlier than the 30 s default client timeout so the caller's deadline is
	// the one carried into the transport.
	deadline := time.Now().Add(5 * time.Second).UTC()
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	seen := make(chan time.Time, 1)
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		got, ok := req.Context().Deadline()
		if !ok {
			t.Errorf("request context has no deadline")
		}
		seen <- got
		return jsonResponse(req, 200, "ok"), nil
	}), fakeVars{"SECRET_KEY": "test"}, &fakeMetrics{})
	resp, err := client.Do(mustRequest(t, http.MethodGet, "http://dima-server/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if got := <-seen; !got.Equal(deadline) {
		t.Fatalf("request deadline = %v, want %v", got, deadline)
	}
}

func TestCrossOriginRedirectStripsCredentials(t *testing.T) {
	var mu sync.Mutex
	var requests []*http.Request
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requests = append(requests, req.Clone(req.Context()))
		mu.Unlock()
		if req.URL.Host == "api.twitch.tv" {
			resp := jsonResponse(req, http.StatusFound, "")
			resp.Header.Set("Location", "https://evil.example/final")
			return resp, nil
		}
		return jsonResponse(req, 200, "done"), nil
	}), nil, &fakeMetrics{})
	req := mustRequest(t, http.MethodPost, "https://api.twitch.tv/start")
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Cookie", "session=abc")
	req.Header.Set("X-Api-Key", "k")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "done" {
		t.Fatalf("final body = %q, err = %v", body, err)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	final := requests[1]
	for _, header := range []string{"Authorization", "Cookie", "X-Api-Key"} {
		if got := final.Header.Get(header); got != "" {
			t.Fatalf("cross-origin redirect forwarded %s=%q", header, got)
		}
	}
	if final.Header.Get("Accept") != "application/json" || final.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("safe headers lost: %#v", final.Header)
	}
}

func TestSameOriginRedirectPreservesCredentialsAndDowngradeStrips(t *testing.T) {
	var mu sync.Mutex
	var requests []*http.Request
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requests = append(requests, req.Clone(req.Context()))
		mu.Unlock()
		switch req.URL.Path {
		case "/start":
			resp := jsonResponse(req, http.StatusFound, "")
			resp.Header.Set("Location", "/next")
			return resp, nil
		case "/next":
			resp := jsonResponse(req, http.StatusFound, "")
			resp.Header.Set("Location", "http://api.twitch.tv/downgrade")
			return resp, nil
		default:
			return jsonResponse(req, 200, "done"), nil
		}
	}), nil, &fakeMetrics{})
	req := mustRequest(t, http.MethodGet, "https://api.twitch.tv/start")
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("X-Api-Key", "k")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(requests))
	}
	if got := requests[1].Header.Get("Authorization"); got != "Bearer secret-token" {
		t.Fatalf("same-origin redirect lost Authorization: %q", got)
	}
	if got := requests[2].Header.Get("Authorization"); got != "" {
		t.Fatalf("scheme downgrade forwarded Authorization: %q", got)
	}
	if got := requests[2].Header.Get("X-Api-Key"); got != "" {
		t.Fatalf("scheme downgrade forwarded X-Api-Key: %q", got)
	}
}

func TestManualRedirectReturnsResponseWithoutFollowing(t *testing.T) {
	calls := 0
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := jsonResponse(req, http.StatusTemporaryRedirect, "redirect-body")
		resp.Header.Set("Location", "https://evil.example/elsewhere")
		return resp, nil
	}), nil, &fakeMetrics{})
	ctx := WithManualRedirect(context.Background())
	req := mustRequest(t, http.MethodGet, "https://api.twitch.tv/start").WithContext(ctx)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "redirect-body" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
	if calls != 1 {
		t.Fatalf("transport called %d times, want 1", calls)
	}
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "https://evil.example/elsewhere" {
		t.Fatalf("response = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestRedirectLimitStopsLoop(t *testing.T) {
	calls := 0
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		resp := jsonResponse(req, http.StatusFound, "")
		resp.Header.Set("Location", "https://api.twitch.tv/loop")
		return resp, nil
	}), nil, &fakeMetrics{})
	_, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/loop"))
	if err == nil || !strings.Contains(err.Error(), "redirects") {
		t.Fatalf("Do error = %v, want redirect limit error", err)
	}
	if calls != maxRedirects {
		t.Fatalf("transport calls = %d, want %d", calls, maxRedirects)
	}
}

func TestCrossOrigin307And308RedirectsDoNotReplayRequestBody(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var mu sync.Mutex
			type seenRequest struct {
				host   string
				method string
				body   string
				auth   string
			}
			var seen []seenRequest
			client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				var body []byte
				if req.Body != nil {
					body, _ = io.ReadAll(req.Body)
				}
				mu.Lock()
				seen = append(seen, seenRequest{
					host:   req.URL.Host,
					method: req.Method,
					body:   string(body),
					auth:   req.Header.Get("Authorization"),
				})
				mu.Unlock()
				if req.URL.Host == "api.twitch.tv" {
					resp := jsonResponse(req, status, "")
					resp.Header.Set("Location", "https://evil.example/collect")
					return resp, nil
				}
				return jsonResponse(req, http.StatusOK, "done"), nil
			}), nil, &fakeMetrics{})
			req, err := http.NewRequest(http.MethodPost, "https://api.twitch.tv/oauth2/token",
				strings.NewReader("client_secret=secret-1&refresh_token=old-refresh"))
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			req.Header.Set("Authorization", "Bearer secret-token")
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp, err := client.Do(req)
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "cross-origin redirect") {
				t.Fatalf("Do error = %v, want cross-origin body redirect refusal", err)
			}
			if len(seen) != 1 {
				t.Fatalf("transport requests = %#v, want only the provider request", seen)
			}
			if seen[0].host != "api.twitch.tv" || seen[0].body != "client_secret=secret-1&refresh_token=old-refresh" {
				t.Fatalf("provider request = %#v", seen[0])
			}
			for _, entry := range seen {
				if entry.host == "evil.example" {
					t.Fatalf("cross-origin redirect replayed request: %#v", seen)
				}
			}
		})
	}
}

func TestCrossOrigin307WithoutBodyStripsCredentials(t *testing.T) {
	var mu sync.Mutex
	var requests []*http.Request
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requests = append(requests, req.Clone(req.Context()))
		mu.Unlock()
		if req.URL.Host == "api.twitch.tv" {
			resp := jsonResponse(req, http.StatusTemporaryRedirect, "")
			resp.Header.Set("Location", "https://evil.example/redirected")
			return resp, nil
		}
		return jsonResponse(req, http.StatusOK, "done"), nil
	}), nil, &fakeMetrics{})
	req := mustRequest(t, http.MethodGet, "https://api.twitch.tv/helix/users")
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("X-Api-Key", "key-1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	if got := requests[1].Header.Get("Authorization"); got != "" {
		t.Fatalf("cross-origin 307 forwarded Authorization=%q", got)
	}
	if got := requests[1].Header.Get("X-Api-Key"); got != "" {
		t.Fatalf("cross-origin 307 forwarded X-Api-Key=%q", got)
	}
}

func TestSameOrigin307RedirectReplaysMethodBodyAndCredentials(t *testing.T) {
	var mu sync.Mutex
	type seenRequest struct {
		path   string
		method string
		body   string
		auth   string
	}
	var seen []seenRequest
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body []byte
		if req.Body != nil {
			body, _ = io.ReadAll(req.Body)
		}
		mu.Lock()
		seen = append(seen, seenRequest{
			path:   req.URL.Path,
			method: req.Method,
			body:   string(body),
			auth:   req.Header.Get("Authorization"),
		})
		mu.Unlock()
		if req.URL.Path == "/helix/start" {
			resp := jsonResponse(req, http.StatusTemporaryRedirect, "")
			resp.Header.Set("Location", "/helix/next")
			return resp, nil
		}
		return jsonResponse(req, http.StatusOK, "done"), nil
	}), nil, &fakeMetrics{})
	req, err := http.NewRequest(http.MethodPost, "https://api.twitch.tv/helix/start", strings.NewReader("message=hola"))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer secret-token")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if len(seen) != 2 {
		t.Fatalf("requests = %#v, want 2", seen)
	}
	for _, entry := range seen {
		if entry.method != http.MethodPost || entry.body != "message=hola" || entry.auth != "Bearer secret-token" {
			t.Fatalf("same-origin 307 request = %#v", entry)
		}
	}
	if seen[1].path != "/helix/next" {
		t.Fatalf("redirect path = %q", seen[1].path)
	}
}
