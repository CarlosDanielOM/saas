package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

func TestEmbeddingsBatchSingleReuseAndOrdering(t *testing.T) {
	requests := make([]map[string]any, 0)
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		body := readRequestBody(t, req)
		requests = append(requests, body)
		if inputs, ok := body["input"].([]any); ok {
			data := make([]map[string]any, 0, len(inputs))
			for index := len(inputs) - 1; index >= 0; index-- {
				data = append(data, map[string]any{
					"embedding": []float64{float64(index + 1), -0.5},
					"index":     index,
					"object":    "embedding",
				})
			}
			raw, err := json.Marshal(map[string]any{
				"data":  data,
				"model": "lfm2.5-embedding-350m",
				"usage": map[string]any{"total_tokens": 9},
			})
			if err != nil {
				t.Fatalf("marshal fixture batch response: %v", err)
			}
			return jsonResponse(200, string(raw)), nil
		}
		return jsonResponse(200, `{"data":[{"embedding":[7.5],"index":0}],"model":"lfm2.5-embedding-350m","usage":{"total_tokens":3}}`), nil
	})
	client := &EmbeddingsClient{url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, doer: doer, clock: newTestClock(testFixedTime())}

	empty := client.GenerateEmbeddings(context.Background(), []string{}, "", "")
	if !empty.Error || empty.Message != "No texts provided" || len(requests) != 0 {
		t.Fatalf("empty batch = %+v requests=%d", empty, len(requests))
	}

	single := client.GenerateEmbeddings(context.Background(), []string{"café ☕ 日本語"}, "", "")
	if single.Error || len(single.Embeddings) != 1 || len(single.Embeddings[0]) != 1 || single.Embeddings[0][0] != 7.5 ||
		single.Model != "lfm2.5-embedding-350m" || single.Tokens != 3 {
		t.Fatalf("single batch = %+v", single)
	}
	if len(requests) != 1 {
		t.Fatalf("single requests = %d, want 1", len(requests))
	}
	if _, isString := requests[0]["input"].(string); !isString || requests[0]["input"] != "café ☕ 日本語" ||
		requests[0]["model"] != "lfm2.5-embedding-350m" || requests[0]["kind"] != "document" {
		t.Fatalf("single request body = %#v", requests[0])
	}

	batch := client.GenerateEmbeddings(context.Background(), []string{"uno ñ", "dos 🎬", "tres"}, "custom-model", "query")
	if batch.Error || len(batch.Embeddings) != 3 || batch.Model != "custom-model" || batch.Tokens != 9 {
		t.Fatalf("batch = %+v", batch)
	}
	for index := 0; index < 3; index++ {
		if len(batch.Embeddings[index]) != 2 || batch.Embeddings[index][0] != float64(index+1) || batch.Embeddings[index][1] != -0.5 {
			t.Fatalf("batch embedding %d = %#v", index, batch.Embeddings[index])
		}
	}
	if len(requests) != 2 {
		t.Fatalf("total requests = %d, want 2", len(requests))
	}
	inputs, ok := requests[1]["input"].([]any)
	if !ok || len(inputs) != 3 || inputs[0] != "uno ñ" || inputs[1] != "dos 🎬" || inputs[2] != "tres" {
		t.Fatalf("batch request inputs = %#v", requests[1]["input"])
	}
	if requests[1]["model"] != "custom-model" || requests[1]["kind"] != "query" {
		t.Fatalf("batch request body = %#v", requests[1])
	}
}

func TestEmbeddingsBatchErrorsAndCancellation(t *testing.T) {
	clock := newTestClock(testFixedTime())
	shortClient := &EmbeddingsClient{
		url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, clock: clock,
		doer: doerReturning(200, `{"data":[{"embedding":[1],"index":0}]}`),
	}
	short := shortClient.GenerateEmbeddings(context.Background(), []string{"a", "b"}, "m", "document")
	if !short.Error || short.Message != "LFM2 returned 1 embeddings for 2 inputs" {
		t.Fatalf("length mismatch result = %+v", short)
	}

	errorObjectClient := &EmbeddingsClient{
		url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, clock: clock,
		doer: doerReturning(200, `{"error":{"message":"bad batch"}}`),
	}
	if result := errorObjectClient.GenerateEmbeddings(context.Background(), []string{"a", "b"}, "m", "document"); !result.Error || result.Message != "bad batch" {
		t.Fatalf("error object result = %+v", result)
	}

	statusClient := &EmbeddingsClient{
		url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, clock: clock,
		doer: doerReturning(400, `{"error":{"message":"bad input"}}`),
	}
	if result := statusClient.GenerateEmbeddings(context.Background(), []string{"a", "b"}, "m", "document"); !result.Error || !strings.Contains(result.Message, "LFM2 API error: 400") {
		t.Fatalf("status error result = %+v", result)
	}

	shapeClient := &EmbeddingsClient{
		url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, clock: clock,
		doer: doerReturning(200, `{"data":[{"embedding":[],"index":0},{"embedding":[1],"index":1}]}`),
	}
	if result := shapeClient.GenerateEmbeddings(context.Background(), []string{"a", "b"}, "m", "document"); !result.Error || result.Message != "Invalid embedding shape" {
		t.Fatalf("shape error result = %+v", result)
	}

	malformedClient := &EmbeddingsClient{
		url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, clock: clock,
		doer: doerReturning(200, `nope`),
	}
	if result := malformedClient.GenerateEmbeddings(context.Background(), []string{"a", "b"}, "m", "document"); !result.Error || result.Message != "Failed to generate batch embeddings" {
		t.Fatalf("malformed result = %+v", result)
	}

	singleFailure := statusClient.GenerateEmbeddings(context.Background(), []string{"a"}, "m", "document")
	if !singleFailure.Error || !strings.Contains(singleFailure.Message, "LFM2 API error: 400") {
		t.Fatalf("single reuse failure result = %+v", singleFailure)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelClient := &EmbeddingsClient{
		url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, clock: clock,
		doer: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return jsonResponse(200, `{"data":[]}`), nil
		}),
	}
	if result := cancelClient.GenerateEmbeddings(ctx, []string{"a", "b"}, "m", "document"); !result.Error {
		t.Fatalf("cancelled batch result = %+v", result)
	}
}
