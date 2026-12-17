package tts

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func closeEnough(got, want float64) bool {
	return math.Abs(got-want) <= 1e-15
}

func TestListPricesArePerMillionUTF8Bytes(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		backend  string
		bytes    int64
		want     float64
	}{
		{name: "drama 3 short", provider: "fish", backend: "fish-audio/drama-3", bytes: 4, want: 0.00004},
		{name: "drama 3 probe", provider: "fish", backend: "fish-audio/drama-3", bytes: 41, want: 0.00041},
		{name: "fish API", provider: "fish", backend: "s2.1-pro", bytes: 1000000, want: 15},
		{name: "kokoro fallback", provider: "kokoro", backend: "hexgrad/kokoro-82m", bytes: 1000000, want: 0.62},
		{name: "unknown model falls back to provider", provider: "fish", backend: "fish", bytes: 100, want: 0.0015},
		{name: "negative bytes clamp to zero", provider: "fish", backend: "fish-audio/drama-3", bytes: -5, want: 0},
		{name: "self hosted is free", provider: "kokoro", backend: "kokoro-82m/self-hosted", bytes: 1000000, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ListPriceCostUSD(tc.provider, tc.backend, tc.bytes)
			if !closeEnough(got, tc.want) {
				t.Fatalf("ListPriceCostUSD(%q, %q, %d) = %v, want %v", tc.provider, tc.backend, tc.bytes, got, tc.want)
			}
		})
	}
}

func TestListPriceUsesUTF8ByteLengthNotRuneCount(t *testing.T) {
	text := "¡Olé ñandú! 😀 ¿Qué tal, mañana?"
	// Independent UTF-8 counts: 41 encoded bytes, 31 Unicode code points. The
	// emoji is 4 bytes and 1 rune here; 32 would be its UTF-16 code-unit count.
	if len(text) != 41 {
		t.Fatalf("test fixture byte length = %d, want 41", len(text))
	}
	runes := utf8.RuneCountInString(text)
	if runes != 31 {
		t.Fatalf("test fixture rune count = %d, want 31", runes)
	}
	if got := ListPriceCostUSD("fish", "fish-audio/drama-3", int64(len(text))); !closeEnough(got, 0.00041) {
		t.Fatalf("multibyte list price = %v, want 0.00041", got)
	}
	if got := ListPriceCostUSD("fish", "fish-audio/drama-3", int64(runes)); !closeEnough(got, 0.00031) {
		t.Fatalf("rune-priced list price = %v, want 0.00031", got)
	}
	// Billing rates come from the stored caller character count (native runes
	// stored by the caller), not from UTF-8 byte slicing or UTF-16 code units.
	if got := CalculateUsage("fish", int64(runes)).CreditsConsumed; got != 47 {
		t.Fatalf("multibyte stored character credits = %d, want 47", got)
	}
	if got := CalculateUsage("fish", int64(len(text))).CreditsConsumed; got != 62 {
		t.Fatalf("byte-counted character credits = %d, want 62", got)
	}
	if got := RoundUSD(0.0004123456789); !closeEnough(got, 0.0004123457) {
		t.Fatalf("RoundUSD precision = %v", got)
	}
}

func TestLookupOpenRouterGenerationReadsTotalCost(t *testing.T) {
	var gotURL, gotAuth, gotMethod string
	doer := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotURL = req.URL.String()
		gotAuth = req.Header.Get("Authorization")
		gotMethod = req.Method
		return testResponse(200, `{"data":{"total_cost":0.00041,"usage":0.00041,"api_type":"tts","unknown":true}}`), nil
	})
	got := LookupOpenRouterGeneration(context.Background(), doer, "key", "gen-tts-1/x", OpenRouterLookupTimeout)
	if got.Status != LookupFound || got.CostUSD != 0.00041 {
		t.Fatalf("lookup = %+v, want found 0.00041", got)
	}
	if gotURL != "https://openrouter.ai/api/v1/generation?id=gen-tts-1%2Fx" {
		t.Fatalf("lookup URL = %q", gotURL)
	}
	if gotAuth != "Bearer key" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotMethod != http.MethodGet {
		t.Fatalf("method = %q, want GET", gotMethod)
	}
}

func TestLookupOpenRouterGenerationProviderOutcomes(t *testing.T) {
	t.Run("404 is not recorded yet", func(t *testing.T) {
		doer := roundTripFunc(func(*http.Request) (*http.Response, error) {
			return testResponse(404, `{"error":{"code":404}}`), nil
		})
		got := LookupOpenRouterGeneration(context.Background(), doer, "key", "gen-pending", OpenRouterLookupTimeout)
		if got.Status != LookupPending {
			t.Fatalf("status = %q, want pending", got.Status)
		}
	})

	t.Run("HTTP error is a failed lookup", func(t *testing.T) {
		doer := roundTripFunc(func(*http.Request) (*http.Response, error) {
			return testResponse(502, `{"error":{"code":502}}`), nil
		})
		got := LookupOpenRouterGeneration(context.Background(), doer, "key", "gen-error", OpenRouterLookupTimeout)
		if got.Status != LookupFailed || got.Message != "OpenRouter generation lookup failed (HTTP 502)" {
			t.Fatalf("lookup = %+v", got)
		}
	})

	failedCases := []struct {
		name string
		body string
	}{
		{name: "missing data", body: `{"data":{}}`},
		{name: "missing total cost", body: `{"data":{"id":"g"}}`},
		{name: "string total cost", body: `{"data":{"total_cost":"0.1"}}`},
		{name: "negative total cost", body: `{"data":{"total_cost":-0.1}}`},
		{name: "null data", body: `{"data":null}`},
		{name: "invalid JSON", body: `{`},
	}
	for _, tc := range failedCases {
		t.Run(tc.name, func(t *testing.T) {
			doer := roundTripFunc(func(*http.Request) (*http.Response, error) {
				return testResponse(200, tc.body), nil
			})
			got := LookupOpenRouterGeneration(context.Background(), doer, "key", "g", OpenRouterLookupTimeout)
			if got.Status != LookupFailed || got.Message == "" {
				t.Fatalf("lookup = %+v, want failed message", got)
			}
		})
	}

	t.Run("transport error is stored", func(t *testing.T) {
		doer := roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline")
		})
		got := LookupOpenRouterGeneration(context.Background(), doer, "key", "g", OpenRouterLookupTimeout)
		if got.Status != LookupFailed || got.Message != "offline" {
			t.Fatalf("lookup = %+v", got)
		}
	})

	t.Run("missing API key does not call provider", func(t *testing.T) {
		calls := 0
		doer := roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return testResponse(200, `{"data":{"total_cost":0.1}}`), nil
		})
		got := LookupOpenRouterGeneration(context.Background(), doer, "   ", "g", OpenRouterLookupTimeout)
		if got.Status != LookupFailed || got.Message != "OpenRouter API key is not configured" {
			t.Fatalf("lookup = %+v", got)
		}
		if calls != 0 {
			t.Fatalf("provider called %d times without a key", calls)
		}
	})

	t.Run("zero cost is found", func(t *testing.T) {
		doer := roundTripFunc(func(*http.Request) (*http.Response, error) {
			return testResponse(200, `{"data":{"total_cost":0}}`), nil
		})
		got := LookupOpenRouterGeneration(context.Background(), doer, " key ", "g", OpenRouterLookupTimeout)
		if got.Status != LookupFound || got.CostUSD != 0 {
			t.Fatalf("lookup = %+v, want found 0", got)
		}
	})

	t.Run("deadline exceeded is stored", func(t *testing.T) {
		doer := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if _, ok := req.Context().Deadline(); !ok {
				t.Fatal("lookup request has no deadline")
			}
			return nil, context.DeadlineExceeded
		})
		got := LookupOpenRouterGeneration(context.Background(), doer, "key", "g", OpenRouterLookupTimeout)
		if got.Status != LookupFailed || got.Message != context.DeadlineExceeded.Error() {
			t.Fatalf("lookup = %+v", got)
		}
	})
}

func TestEncodeURIComponentUsesUTF8Bytes(t *testing.T) {
	if got := encodeURIComponent("gen-ñ😀 /+"); got != "gen-%C3%B1%F0%9F%98%80%20%2F%2B" {
		t.Fatalf("encodeURIComponent = %q", got)
	}
}
