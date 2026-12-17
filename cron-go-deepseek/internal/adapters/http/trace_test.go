package httpx

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
)

func repeatReader(fill byte, n int) io.Reader {
	return bytes.NewReader(bytes.Repeat([]byte{fill}, n))
}

func expectedSignature(secret, traceparent string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(traceparent))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestInternalAPIPropagatesAndSignsTrace(t *testing.T) {
	secret := "clé-secrète-😀"
	metrics := &fakeMetrics{}
	var seen *http.Request
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Clone(req.Context())
		return jsonResponse(req, 200, "ok"), nil
	}), fakeVars{"SECRET_KEY": secret}, metrics)
	client.rand = repeatReader(0x11, 64)

	ctx := WithTrace(context.Background(), Trace{
		TraceID: strings.Repeat("a", 32),
		SpanID:  strings.Repeat("b", 16),
		Sampled: true,
		Channel: "Streamer_1",
	})
	req := mustRequest(t, http.MethodGet, "http://dima-server:3000/v1").WithContext(ctx)
	req.Header.Set("traceparent", "old")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()

	wantTraceparent := "00-" + strings.Repeat("a", 32) + "-" + strings.Repeat("11", 8) + "-01"
	if got := seen.Header.Get("traceparent"); got != wantTraceparent {
		t.Fatalf("traceparent = %q, want %q", got, wantTraceparent)
	}
	wantSignature := expectedSignature(secret, wantTraceparent)
	if got := seen.Header.Get("x-observability-signature"); got != wantSignature {
		t.Fatalf("signature = %q, want %q", got, wantSignature)
	}
	if req.Header.Get("traceparent") != "old" {
		t.Fatalf("caller request mutated: %q", req.Header.Get("traceparent"))
	}
	got := metrics.snapshot()
	if len(got) != 1 || got[0].kind != "http_client" || got[0].name != "internal-api GET" ||
		got[0].outcome != "200" || got[0].channel != "Streamer_1" {
		t.Fatalf("observation = %#v", got)
	}
}

func TestExternalDoesNotReceiveTraceHeaders(t *testing.T) {
	var seen *http.Request
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Clone(req.Context())
		return jsonResponse(req, 200, "ok"), nil
	}), fakeVars{"SECRET_KEY": "test-secret"}, &fakeMetrics{})
	ctx := WithTrace(context.Background(), Trace{
		TraceID: strings.Repeat("a", 32),
		SpanID:  strings.Repeat("b", 16),
		Sampled: true,
	})
	resp, err := client.Do(mustRequest(t, http.MethodPost, "https://api.twitch.tv/helix/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if seen.Header.Get("traceparent") != "" || seen.Header.Get("x-observability-signature") != "" {
		t.Fatalf("external request got trace headers: %#v", seen.Header)
	}
}

func TestTraceFlagsAndMissingSecret(t *testing.T) {
	var seen *http.Request
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Clone(req.Context())
		return jsonResponse(req, 200, "ok"), nil
	}), fakeVars{"SECRET_KEY": "test-secret"}, &fakeMetrics{})
	client.rand = repeatReader(0x22, 64)
	ctx := WithTrace(context.Background(), Trace{
		TraceID: strings.Repeat("c", 32),
		SpanID:  strings.Repeat("d", 16),
		Sampled: false,
	})
	resp, err := client.Do(mustRequest(t, http.MethodGet, "http://dima-server/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	want := "00-" + strings.Repeat("c", 32) + "-" + strings.Repeat("22", 8) + "-00"
	if got := seen.Header.Get("traceparent"); got != want {
		t.Fatalf("traceparent = %q, want %q", got, want)
	}
	if got := seen.Header.Get("x-observability-signature"); got != expectedSignature("test-secret", want) {
		t.Fatalf("signature = %q", got)
	}

	seen = nil
	noSecret := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Clone(req.Context())
		return jsonResponse(req, 200, "ok"), nil
	}), fakeVars{}, &fakeMetrics{})
	resp, err = noSecret.Do(mustRequest(t, http.MethodGet, "http://dima-server/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if seen.Header.Get("traceparent") != "" || seen.Header.Get("x-observability-signature") != "" {
		t.Fatalf("unsigned internal request got trace headers: %#v", seen.Header)
	}
}

func TestNewTraceSamplingAndIDs(t *testing.T) {
	var seen *http.Request
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Clone(req.Context())
		return jsonResponse(req, 200, "ok"), nil
	}), fakeVars{"SECRET_KEY": "test-secret"}, &fakeMetrics{})
	// 16 bytes trace ID, 4 sample bytes, 8 bytes span ID. Zero sample bytes are
	// below the 1% threshold; four 0xff bytes are above it.
	client.rand = bytes.NewReader(append(append(bytes.Repeat([]byte{0x0a}, 16), 0, 0, 0, 0), bytes.Repeat([]byte{0x0b}, 8)...))
	resp, err := client.Do(mustRequest(t, http.MethodGet, "http://dima-server/x"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	want := "00-" + strings.Repeat("0a", 16) + "-" + strings.Repeat("0b", 8) + "-01"
	if got := seen.Header.Get("traceparent"); got != want {
		t.Fatalf("traceparent = %q, want %q", got, want)
	}

	client.rand = bytes.NewReader(append(append(bytes.Repeat([]byte{0x0a}, 16), 0xff, 0xff, 0xff, 0xff), bytes.Repeat([]byte{0x0b}, 8)...))
	resp, err = client.Do(mustRequest(t, http.MethodGet, "http://dima-server/x"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	want = "00-" + strings.Repeat("0a", 16) + "-" + strings.Repeat("0b", 8) + "-00"
	if got := seen.Header.Get("traceparent"); got != want {
		t.Fatalf("unsampled traceparent = %q, want %q", got, want)
	}
}

func TestChannelSanitization(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"Streamer_1-a", "Streamer_1-a"},
		{"", ""},
		{"canal_ñ", ""},
		{"with space", ""},
		{strings.Repeat("a", 80), strings.Repeat("a", 80)},
		{strings.Repeat("a", 81), ""},
	}
	for _, tc := range tests {
		if got := sanitizeChannel(tc.input); got != tc.want {
			t.Fatalf("sanitizeChannel(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
	metrics := &fakeMetrics{}
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, "ok"), nil
	}), nil, metrics)
	ctx := WithChannel(context.Background(), "canal_ñ")
	resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	got := metrics.snapshot()
	if len(got) != 1 || got[0].channel != "" {
		t.Fatalf("observations = %#v", got)
	}
}
