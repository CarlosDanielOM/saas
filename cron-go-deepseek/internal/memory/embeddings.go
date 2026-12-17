package memory

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const lfm2MaxResponseBytes = 16 << 20

// EmbeddingsClient owns the self-hosted LFM2.5 OpenAI-compatible embedding
// transport (lfm2_embeddings.client.ts).
type EmbeddingsClient struct {
	url     string
	timeout int64
	retries int
	doer    platform.Doer
	clock   platform.Clock
}

// NewEmbeddingsClient resolves LFM2_EMBEDDINGS_URL, TIMEOUT_MS and RETRIES.
func NewEmbeddingsClient(env *platform.Env) *EmbeddingsClient {
	var vars platform.Vars = platform.OSVars{}
	var doer platform.Doer
	var clock platform.Clock = platform.RealClock{}
	if env != nil {
		if env.Vars != nil {
			vars = env.Vars
		}
		doer = env.HTTP
		if env.Clock != nil {
			clock = env.Clock
		}
	}
	url := vars.Get("LFM2_EMBEDDINGS_URL")
	if url == "" {
		url = LFM2DefaultURL
	}
	timeoutMS := float64(LFM2DefaultTimeoutMS)
	if raw := vars.Get("LFM2_EMBEDDINGS_TIMEOUT_MS"); raw != "" {
		timeoutMS = parseJSNumber(raw)
	}
	if math.IsNaN(timeoutMS) || math.IsInf(timeoutMS, 0) || timeoutMS <= 0 {
		timeoutMS = LFM2DefaultTimeoutMS
	}
	retries := LFM2DefaultRetries
	if raw, exists := vars.Lookup("LFM2_EMBEDDINGS_RETRIES"); exists {
		value := parseJSNumber(raw)
		if !math.IsNaN(value) && !math.IsInf(value, 0) {
			retries = int(value)
			if retries < 0 {
				retries = 0
			}
		}
	}
	return &EmbeddingsClient{
		url:     url,
		timeout: int64(timeoutMS),
		retries: retries,
		doer:    doer,
		clock:   clock,
	}
}

// GenerateEmbedding calls the embedding service and normalizes the vector.
func (c *EmbeddingsClient) GenerateEmbedding(ctx context.Context, text, model, kind string) EmbeddingResult {
	if model == "" {
		model = "lfm2.5-embedding-350m"
	}
	if kind == "" {
		kind = "document"
	}
	requestBody := map[string]any{
		"input": text,
		"model": model,
		"kind":  kind,
	}
	encoded, err := marshalJSONNoEscape(requestBody)
	if err != nil {
		return EmbeddingResult{Error: true, Message: "Failed to generate embedding"}
	}
	options := fetchRetryOptions{
		retries: c.retries,
		delays:  []time.Duration{1 * time.Second, 3 * time.Second, 5 * time.Second},
		timeout: time.Duration(c.timeout) * time.Millisecond,
		retryOn: map[int]bool{429: true, 500: true, 502: true, 503: true, 504: true},
	}
	resp, err := requestWithRetry(ctx, c.clock, c.doer, http.MethodPost, c.url, map[string]string{
		"Content-Type": "application/json",
	}, encoded, options)
	if err != nil {
		return EmbeddingResult{Error: true, Message: "Failed to generate embedding"}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, lfm2MaxResponseBytes+1))
	if readErr != nil || len(raw) > lfm2MaxResponseBytes {
		return EmbeddingResult{Error: true, Message: "Failed to generate embedding"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		statusText := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
		message := "LFM2 API error: " + strconv.Itoa(resp.StatusCode) + " " + statusText
		return EmbeddingResult{Error: true, Message: message}
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return EmbeddingResult{Error: true, Message: "Failed to generate embedding"}
	}
	if payloadMap := doc.Map(payload); payloadMap != nil {
		if errorObject := doc.Map(payloadMap, "error"); errorObject != nil {
			message := doc.String(errorObject, "message")
			if message == "" {
				message = "Failed to generate embedding"
			}
			return EmbeddingResult{Error: true, Message: message}
		}
	}
	data := doc.Array(payload, "data")
	if len(data) == 0 {
		return EmbeddingResult{Error: true, Message: "Empty embedding returned from LFM2 service", Model: model}
	}
	rawVector := doc.Array(data[0], "embedding")
	if rawVector == nil {
		return EmbeddingResult{Error: true, Message: "Empty embedding returned from LFM2 service", Model: model}
	}
	vector := make([]float64, 0, len(rawVector))
	for _, value := range rawVector {
		number, ok := jsonNumber(value)
		if !ok {
			return EmbeddingResult{Error: true, Message: "Invalid embedding shape", Model: model}
		}
		vector = append(vector, number)
	}
	if len(vector) == 0 {
		return EmbeddingResult{Error: true, Message: "Invalid embedding shape", Model: model}
	}
	tokens := doc.Int(payload, "usage", "total_tokens")
	return EmbeddingResult{
		Error:     false,
		Embedding: vector,
		Model:     model,
		Tokens:    tokens,
	}
}
