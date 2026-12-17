package memory

import (
	"context"
	"math"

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
	model, kind = defaultEmbeddingModelKind(model, kind)
	requestBody := map[string]any{
		"input": text,
		"model": model,
		"kind":  kind,
	}
	resp, raw, err := c.sendEmbeddingRequest(ctx, requestBody)
	if err != nil {
		return EmbeddingResult{Error: true, Message: "Failed to generate embedding"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return EmbeddingResult{Error: true, Message: embeddingHTTPErrorMessage(resp)}
	}
	payload, ok := decodeEmbeddingPayload(raw)
	if !ok {
		return EmbeddingResult{Error: true, Message: "Failed to generate embedding"}
	}
	if message, hasError := embeddingPayloadError(payload); hasError {
		if message == "" {
			message = "Failed to generate embedding"
		}
		return EmbeddingResult{Error: true, Message: message}
	}
	data := doc.Array(payload, "data")
	if len(data) == 0 {
		return EmbeddingResult{Error: true, Message: "Empty embedding returned from LFM2 service", Model: model}
	}
	rawVector := doc.Array(data[0], "embedding")
	if rawVector == nil {
		return EmbeddingResult{Error: true, Message: "Empty embedding returned from LFM2 service", Model: model}
	}
	vector, valid := decodeEmbeddingVector(rawVector)
	if !valid || len(vector) == 0 {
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
