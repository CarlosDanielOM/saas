package tts

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"

	"dimacron/internal/wire"
)

// List prices in USD per million UTF-8 bytes. Used for Fish's own API, which
// reports no charge, and for an OpenRouter line whose charge could not be
// looked up in time. Update these when a provider changes its list price.
var ttsListPriceUSDPerMillionBytes = map[string]float64{
	"fish-audio/drama-3":     10,   // OpenRouter, Fish Audio provider
	"s2.1-pro":               15,   // Fish Audio API
	"hexgrad/kokoro-82m":     0.62, // OpenRouter, DeepInfra only (the Standard voice's fallback)
	"kokoro-82m/self-hosted": 0,    // Our own Kokoro server: no provider charge
}

var providerListPrice = map[string]float64{
	"fish":   15,
	"kokoro": 0.62,
}

const (
	// FirstLookupDelay is used when a row is parked; OpenRouter records a
	// speech generation some 20-60 s after the call.
	FirstLookupDelay = 30 * time.Second
	// LookupRetry is the delay between generation lookups while waiting.
	LookupRetry = 20 * time.Second
	// LookupGiveUp is when the list price is used, so a lost generation never
	// holds the usage back for long.
	LookupGiveUp = 15 * time.Minute
	// DeliveryRetry is the delay after an ingest or flush failure.
	DeliveryRetry = 60 * time.Second
	// ClaimLease skips a claimed row in other passes; a worker that dies
	// mid-row retries it after the lease expires.
	ClaimLease = 2 * time.Minute
	// OpenRouterLookupTimeout bounds one generation lookup request.
	OpenRouterLookupTimeout = 5 * time.Second
)

const maxLookupResponseBytes = 4 << 20

// RoundUSD rounds a USD amount to 1e-10 so tiny lines keep their digits
// without float noise.
func RoundUSD(value float64) float64 {
	return math.Round(value*1e10) / 1e10
}

// ListPriceCostUSD returns the list price for a number of UTF-8 bytes.
func ListPriceCostUSD(provider, backend string, bytes int64) float64 {
	perMillion, ok := ttsListPriceUSDPerMillionBytes[backend]
	if !ok {
		perMillion, ok = providerListPrice[provider]
		if !ok {
			return math.NaN()
		}
	}
	if bytes < 0 {
		bytes = 0
	}
	return RoundUSD(float64(bytes) * perMillion / 1000000)
}

// LookupStatus is the result status of an OpenRouter generation lookup.
type LookupStatus string

const (
	LookupFound   LookupStatus = "found"
	LookupPending LookupStatus = "pending"
	LookupFailed  LookupStatus = "failed"
)

// GenerationLookup mirrors the TS GenerationLookup union.
type GenerationLookup struct {
	Status  LookupStatus
	CostUSD float64
	Message string
}

// HTTPDoer is satisfied by platform.Doer without making this shared package
// depend on the platform package.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// LookupOpenRouterGeneration looks up an OpenRouter generation's charge. 404
// means OpenRouter has not recorded it yet.
func LookupOpenRouterGeneration(ctx context.Context, doer HTTPDoer, apiKey, generationID string, timeout time.Duration) GenerationLookup {
	key := wire.TrimSpace(apiKey)
	if key == "" {
		return GenerationLookup{Status: LookupFailed, Message: "OpenRouter API key is not configured"}
	}
	if timeout <= 0 {
		timeout = OpenRouterLookupTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := "https://openrouter.ai/api/v1/generation?id=" + encodeURIComponent(generationID)
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return GenerationLookup{Status: LookupFailed, Message: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+key)

	if doer == nil {
		return GenerationLookup{Status: LookupFailed, Message: "OpenRouter HTTP client is not configured"}
	}
	resp, err := doer.Do(req)
	if err != nil {
		return GenerationLookup{Status: LookupFailed, Message: err.Error()}
	}
	if resp == nil {
		return GenerationLookup{Status: LookupFailed, Message: "OpenRouter generation lookup returned no response"}
	}
	defer func() {
		if resp.Body != nil {
			resp.Body.Close()
		}
	}()

	if resp.StatusCode == http.StatusNotFound {
		if resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		}
		return GenerationLookup{Status: LookupPending}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		}
		return GenerationLookup{
			Status:  LookupFailed,
			Message: "OpenRouter generation lookup failed (HTTP " + strconv.Itoa(resp.StatusCode) + ")",
		}
	}

	if resp.Body == nil {
		return GenerationLookup{Status: LookupFailed, Message: "OpenRouter generation has no total_cost"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLookupResponseBytes))
	if err != nil {
		return GenerationLookup{Status: LookupFailed, Message: err.Error()}
	}
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return GenerationLookup{Status: LookupFailed, Message: err.Error()}
	}
	root, ok := payload.(map[string]any)
	if !ok {
		return GenerationLookup{Status: LookupFailed, Message: "OpenRouter generation has no total_cost"}
	}
	data, ok := root["data"].(map[string]any)
	if !ok {
		return GenerationLookup{Status: LookupFailed, Message: "OpenRouter generation has no total_cost"}
	}
	cost, ok := data["total_cost"].(float64)
	if !ok || math.IsNaN(cost) || math.IsInf(cost, 0) || cost < 0 {
		return GenerationLookup{Status: LookupFailed, Message: "OpenRouter generation has no total_cost"}
	}
	return GenerationLookup{Status: LookupFound, CostUSD: RoundUSD(cost)}
}

// encodeURIComponent matches JavaScript's encodeURIComponent over UTF-8 bytes:
// the query value must escape `/` and other reserved bytes exactly as the TS
// worker does.
func encodeURIComponent(value string) string {
	return wire.EncodeURIComponent(value)
}
