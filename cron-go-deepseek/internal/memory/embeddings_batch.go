package memory

import (
	"context"
	"fmt"
	"sort"

	"dimacron/internal/doc"
)

// BatchEmbeddingResult mirrors IBatchEmbeddingResult in lfm2_embeddings.
type BatchEmbeddingResult struct {
	Error      bool
	Message    string
	Embeddings [][]float64
	Model      string
	Tokens     int64
}

// GenerateEmbeddings mirrors generateEmbeddings in lfm2_embeddings.client.ts.
// Single-text input reuses GenerateEmbedding unchanged; multi-text input sends
// one bounded request with an input array and restores response index order.
func (c *EmbeddingsClient) GenerateEmbeddings(ctx context.Context, texts []string, model, kind string) BatchEmbeddingResult {
	if len(texts) == 0 {
		return BatchEmbeddingResult{Error: true, Message: "No texts provided"}
	}
	if len(texts) == 1 {
		single := c.GenerateEmbedding(ctx, texts[0], model, kind)
		if single.Error || len(single.Embedding) == 0 {
			return BatchEmbeddingResult{
				Error:   true,
				Message: single.Message,
				Model:   single.Model,
				Tokens:  single.Tokens,
			}
		}
		return BatchEmbeddingResult{
			Embeddings: [][]float64{single.Embedding},
			Model:      single.Model,
			Tokens:     single.Tokens,
		}
	}
	model, kind = defaultEmbeddingModelKind(model, kind)
	requestBody := map[string]any{
		"input": texts,
		"model": model,
		"kind":  kind,
	}
	resp, raw, err := c.sendEmbeddingRequest(ctx, requestBody)
	if err != nil {
		return BatchEmbeddingResult{Error: true, Message: "Failed to generate batch embeddings"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return BatchEmbeddingResult{Error: true, Message: embeddingHTTPErrorMessage(resp)}
	}
	payload, ok := decodeEmbeddingPayload(raw)
	if !ok {
		return BatchEmbeddingResult{Error: true, Message: "Failed to generate batch embeddings"}
	}
	if message, hasError := embeddingPayloadError(payload); hasError {
		if message == "" {
			message = "Failed to generate batch embeddings"
		}
		return BatchEmbeddingResult{Error: true, Message: message}
	}
	data := doc.Array(payload, "data")
	if data == nil {
		return BatchEmbeddingResult{Error: true, Message: "Failed to generate batch embeddings"}
	}
	type indexedEmbedding struct {
		index     int64
		order     int
		embedding any
	}
	items := make([]indexedEmbedding, 0, len(data))
	for order, item := range data {
		items = append(items, indexedEmbedding{
			index:     doc.Int(item, "index"),
			order:     order,
			embedding: doc.Get(item, "embedding"),
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].index != items[j].index {
			return items[i].index < items[j].index
		}
		return items[i].order < items[j].order
	})
	if len(items) != len(texts) {
		return BatchEmbeddingResult{
			Error:   true,
			Message: fmt.Sprintf("LFM2 returned %d embeddings for %d inputs", len(items), len(texts)),
		}
	}
	embeddings := make([][]float64, 0, len(items))
	for _, item := range items {
		vector, valid := decodeEmbeddingVector(item.embedding)
		if !valid || len(vector) == 0 {
			return BatchEmbeddingResult{Error: true, Message: "Invalid embedding shape", Model: model}
		}
		embeddings = append(embeddings, vector)
	}
	tokens := doc.Int(payload, "usage", "total_tokens")
	return BatchEmbeddingResult{
		Embeddings: embeddings,
		Model:      model,
		Tokens:     tokens,
	}
}
