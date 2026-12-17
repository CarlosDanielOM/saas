package memory

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestEmbeddingsMultibyteAndProviderErrors(t *testing.T) {
	var lastBody map[string]any
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != "http://embed.local/v1/embeddings" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		}
		lastBody = readRequestBody(t, req)
		return jsonResponse(200, `{"data":[{"embedding":[0.25,-0.5,1.5],"index":0}],"model":"lfm2.5-embedding-350m","usage":{"total_tokens":7}}`), nil
	})
	clock := newTestClock(testFixedTime())
	client := &EmbeddingsClient{url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 2, doer: doer, clock: clock}
	result := client.GenerateEmbedding(context.Background(), "café ☕ 日本語 🎬", "lfm2.5-embedding-350m", "query")
	if result.Error || len(result.Embedding) != 3 || result.Embedding[2] != 1.5 || result.Tokens != 7 {
		t.Fatalf("result = %+v", result)
	}
	if lastBody["input"] != "café ☕ 日本語 🎬" || lastBody["kind"] != "query" || lastBody["model"] != "lfm2.5-embedding-350m" {
		t.Fatalf("request body = %#v", lastBody)
	}
	fail400 := &EmbeddingsClient{url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 2, doer: doerReturning(400, `{"error":{"message":"bad input"}}`), clock: newTestClock(testFixedTime())}
	if failed := fail400.GenerateEmbedding(context.Background(), "x", "m", "document"); !failed.Error || !strings.Contains(failed.Message, "LFM2 API error: 400") {
		t.Fatalf("400 result = %+v", failed)
	}

	calls := 0
	retryDoer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return jsonResponse(503, `{"error":{"message":"warming"}}`), nil
		}
		return jsonResponse(200, `{"data":[{"embedding":[1],"index":0}]}`), nil
	})
	retryClock := newTestClock(testFixedTime())
	retryClient := &EmbeddingsClient{url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 2, doer: retryDoer, clock: retryClock}
	if retried := retryClient.GenerateEmbedding(context.Background(), "x", "m", "document"); retried.Error || calls != 2 {
		t.Fatalf("retry result = %+v calls=%d", retried, calls)
	}
	if len(retryClock.sleeps) != 1 || retryClock.sleeps[0] != time.Second {
		t.Fatalf("retry sleeps = %v", retryClock.sleeps)
	}

	badJSON := &EmbeddingsClient{url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, doer: doerReturning(200, `nope`), clock: newTestClock(testFixedTime())}
	if malformed := badJSON.GenerateEmbedding(context.Background(), "x", "m", "document"); !malformed.Error {
		t.Fatalf("malformed result = %+v", malformed)
	}
	emptyData := &EmbeddingsClient{url: "http://embed.local/v1/embeddings", timeout: 1000, retries: 0, doer: doerReturning(200, `{"data":[]}`), clock: newTestClock(testFixedTime())}
	if empty := emptyData.GenerateEmbedding(context.Background(), "x", "m", "document"); !empty.Error || empty.Message != "Empty embedding returned from LFM2 service" {
		t.Fatalf("empty result = %+v", empty)
	}
}

func TestQdrantClientOperationsAndErrors(t *testing.T) {
	requests := make([]map[string]any, 0)
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		body := map[string]any{}
		raw, _ := io.ReadAll(req.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		requests = append(requests, map[string]any{
			"method": req.Method,
			"url":    req.URL.String(),
			"apiKey": req.Header.Get("api-key"),
			"body":   body,
		})
		switch {
		case strings.Contains(req.URL.Path, "/points/count"):
			return jsonResponse(200, `{"result":{"count":4}}`), nil
		case strings.Contains(req.URL.Path, "/points/scroll"):
			return jsonResponse(200, `{"result":{"points":[{"payload":{"channel_id":"ch","message":"hola 🎬","timestamp":10}}]}}`), nil
		case strings.HasSuffix(req.URL.Path, "/points") && req.Method == http.MethodPost:
			return jsonResponse(200, `{"result":[]}`), nil
		default:
			return jsonResponse(200, `{"result":true}`), nil
		}
	})
	client, err := NewQdrantClient(platform.MapVars{
		"QDRANT_HOST":    "qdrant.local",
		"QDRANT_PORT":    "6333",
		"QDRANT_API_KEY": "test-key",
	}, doer)
	if err != nil {
		t.Fatalf("NewQdrantClient: %v", err)
	}
	ctx := context.Background()
	count, err := client.CountPoints(ctx, QdrantChatLogsCollection, map[string]any{"must": []any{}}, true)
	if err != nil || count != 4 {
		t.Fatalf("count = %d err=%v", count, err)
	}
	points, err := client.ScrollPoints(ctx, QdrantChatLogsCollection, map[string]any{"limit": 5})
	if err != nil || len(points) != 1 || points[0]["payload"] == nil {
		t.Fatalf("scroll = %#v err=%v", points, err)
	}
	if err := client.UpsertPoints(ctx, QdrantMemoriesCollection, []any{map[string]any{"id": 1}}); err != nil {
		t.Fatalf("upsert err=%v", err)
	}
	if err := client.DeletePoints(ctx, QdrantMemoriesCollection, []int64{1}); err != nil {
		t.Fatalf("delete err=%v", err)
	}
	if len(requests) != 4 {
		t.Fatalf("requests = %#v", requests)
	}
	if requests[2]["method"] != http.MethodPut || !strings.Contains(requests[2]["url"].(string), "wait=true") || requests[2]["apiKey"] != "test-key" {
		t.Fatalf("upsert request = %#v", requests[2])
	}
	if requests[3]["method"] != http.MethodPost {
		t.Fatalf("delete request = %#v", requests[3])
	}
	failing, err := NewQdrantClient(platform.MapVars{
		"QDRANT_HOST":    "qdrant.local",
		"QDRANT_PORT":    "6333",
		"QDRANT_API_KEY": "k",
	}, doerReturning(500, `{}`))
	if err != nil {
		t.Fatalf("NewQdrantClient: %v", err)
	}
	if _, err := failing.CountPoints(ctx, QdrantChatLogsCollection, nil, true); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected status error, got %v", err)
	}
}

func TestMemoryEmbeddingSyncAndPointID(t *testing.T) {
	id1 := GenerateQdrantPointID("ch-ñ", "memory-🎬", 1700000000)
	id2 := GenerateQdrantPointID("ch-ñ", "memory-🎬", 1700000000)
	if id1 != id2 || id1 < 0 || id1 > 4294967295 {
		t.Fatalf("point ids = %d %d", id1, id2)
	}
	payload := map[string]any{"memory_id": "m1", "channel_id": "ch-ñ"}
	if !QdrantPointBelongsToMemory(payload, "m1", "ch-ñ") || QdrantPointBelongsToMemory(payload, "m2", "ch-ñ") {
		t.Fatal("point ownership mismatch")
	}

	var paths []string
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.Method+" "+req.URL.Path)
		if strings.Contains(req.URL.Path, "/points") && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/points") {
			return jsonResponse(200, `{"result":[]}`), nil
		}
		return jsonResponse(200, `{"result":true}`), nil
	})
	client, err := NewQdrantClient(platform.MapVars{
		"QDRANT_HOST":    "qdrant.local",
		"QDRANT_PORT":    "6333",
		"QDRANT_API_KEY": "k",
	}, doer)
	if err != nil {
		t.Fatalf("NewQdrantClient: %v", err)
	}
	var generatedText string
	generator := embeddingFunc(func(_ context.Context, text, model, kind string) EmbeddingResult {
		generatedText = text
		return EmbeddingResult{Embedding: []float64{0.1, 0.2}}
	})
	err = UpsertChannelMemoryEmbedding(context.Background(), client, generator, EmbeddingUpsertParams{
		QdrantPointID: 7,
		MemoryID:      "m1",
		ChannelID:     "ch-ñ",
		MemoryType:    MemoryTypeChannelLore,
		Status:        MemoryStatusConfirmed,
		Risk:          MemoryRiskLow,
		Confidence:    0.9,
		SubjectScope:  "channel",
		Summary:       "Café ☕",
		Content:       "Contenido 🎬",
	})
	if err != nil {
		t.Fatalf("upsert embed err=%v", err)
	}
	if generatedText != "Café ☕\nContenido 🎬" {
		t.Fatalf("embedding input = %q", generatedText)
	}
	if len(paths) != 2 || !strings.Contains(paths[1], "PUT") {
		t.Fatalf("paths = %v", paths)
	}

	collisionDoer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/collections/twitch_channel_memories/points") {
			return jsonResponse(200, `{"result":[{"payload":{"memory_id":"other","channel_id":"ch"}}]}`), nil
		}
		return jsonResponse(200, `{"result":true}`), nil
	})
	collisionClient, err := NewQdrantClient(platform.MapVars{
		"QDRANT_HOST":    "qdrant.local",
		"QDRANT_PORT":    "6333",
		"QDRANT_API_KEY": "k",
	}, collisionDoer)
	if err != nil {
		t.Fatalf("NewQdrantClient: %v", err)
	}
	collisionErr := UpsertChannelMemoryEmbedding(context.Background(), collisionClient, generator, EmbeddingUpsertParams{QdrantPointID: 7, MemoryID: "m1", ChannelID: "ch", Status: MemoryStatusConfirmed})
	if collisionErr == nil || !strings.Contains(collisionErr.Error(), "collision") {
		t.Fatalf("collision error = %v", collisionErr)
	}
	deleteCollision := DeleteChannelMemoryEmbedding(context.Background(), collisionClient, 7, "ch", "m1")
	if deleteCollision == nil || !strings.Contains(deleteCollision.Error(), "collision") {
		t.Fatalf("delete collision = %v", deleteCollision)
	}
}

type embeddingFunc func(ctx context.Context, text, model, kind string) EmbeddingResult

func (f embeddingFunc) GenerateEmbedding(ctx context.Context, text, model, kind string) EmbeddingResult {
	return f(ctx, text, model, kind)
}
