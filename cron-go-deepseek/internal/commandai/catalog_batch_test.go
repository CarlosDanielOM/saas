package commandai

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

type catalogBatchTestRequest struct {
	Inputs []string
	Array  bool
	Model  string
	Kind   string
}

type catalogBatchTestHTTP struct {
	mu        sync.Mutex
	textIndex map[string]int
	requests  []catalogBatchTestRequest
	failAt    int
	shortAt   int
}

func (s *catalogBatchTestHTTP) setFailAt(requestNumber int) {
	s.mu.Lock()
	s.failAt = requestNumber
	s.mu.Unlock()
}

func (s *catalogBatchTestHTTP) snapshotRequests() []catalogBatchTestRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]catalogBatchTestRequest, len(s.requests))
	for index, request := range s.requests {
		out[index] = catalogBatchTestRequest{
			Inputs: append([]string(nil), request.Inputs...),
			Array:  request.Array,
			Model:  request.Model,
			Kind:   request.Kind,
		}
	}
	return out
}

func catalogBatchTestInputs(value any) ([]string, bool, bool) {
	switch typed := value.(type) {
	case string:
		return []string{typed}, false, true
	case []any:
		inputs := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, true, false
			}
			inputs = append(inputs, text)
		}
		return inputs, true, true
	default:
		return nil, false, false
	}
}

func catalogBatchTestVector(index int) []float64 {
	vector := make([]float64, astCatalogDim)
	vector[0] = float64(index + 1)
	return vector
}

func catalogBatchTestResponse(status int, body string) *http.Response {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func (s *catalogBatchTestHTTP) Do(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || req.URL.String() != "http://embed.test/v1/embeddings" {
		return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	inputs, isArray, ok := catalogBatchTestInputs(body["input"])
	if !ok {
		return nil, fmt.Errorf("unexpected input shape %T", body["input"])
	}
	model, _ := body["model"].(string)
	kind, _ := body["kind"].(string)
	s.mu.Lock()
	s.requests = append(s.requests, catalogBatchTestRequest{
		Inputs: append([]string(nil), inputs...),
		Array:  isArray,
		Model:  model,
		Kind:   kind,
	})
	call := len(s.requests)
	fail := s.failAt == call
	short := s.shortAt == call
	s.mu.Unlock()
	if fail {
		return catalogBatchTestResponse(500, `{"error":{"message":"fixture batch failure"}}`), nil
	}
	data := make([]map[string]any, 0, len(inputs))
	for position, text := range inputs {
		var vector []float64
		if kind == "query" {
			vector = make([]float64, astCatalogDim)
			vector[0] = 1
		} else {
			entryIndex, exists := s.textIndex[text]
			if !exists {
				return nil, fmt.Errorf("unknown embedding text")
			}
			vector = catalogBatchTestVector(entryIndex)
		}
		data = append(data, map[string]any{
			"embedding": vector,
			"index":     position,
			"object":    "embedding",
		})
	}
	if short && len(data) > 0 {
		data = data[:len(data)-1]
	}
	// Reverse response order to prove the client restores index ordering.
	for left, right := 0, len(data)-1; left < right; left, right = left+1, right-1 {
		data[left], data[right] = data[right], data[left]
	}
	payload, err := json.Marshal(map[string]any{
		"data":  data,
		"model": "lfm2.5-embedding-350m",
		"usage": map[string]any{"total_tokens": len(inputs)},
	})
	if err != nil {
		return nil, err
	}
	return catalogBatchTestResponse(200, string(payload)), nil
}

func catalogBatchTestEntries(count int) ([]ast.RegisteredFunction, []string) {
	registered := make([]ast.RegisteredFunction, 0, count)
	for index := 0; index < count; index++ {
		name := fmt.Sprintf("batch.action.%02d", index)
		registered = append(registered, ast.RegisteredFunction{Name: name, Meta: ast.FunctionMeta{
			Description:  fmt.Sprintf("Acción número %d ñandú 日本語", index),
			Syntax:       name,
			Category:     "batch",
			Examples:     []string{name},
			Keywords:     []string{fmt.Sprintf("batchkey%d", index)},
			MinUserLevel: 1,
			Surfaces:     []string{"action", "authoring"},
		}})
	}
	catalog := BuildCatalog(registered)
	texts := make([]string, len(catalog.Entries))
	for index, entry := range catalog.Entries {
		texts[index] = buildEntryEmbeddingText(entry)
	}
	return registered, texts
}

func catalogBatchTestClient(server platform.Doer, clock platform.Clock) *memory.EmbeddingsClient {
	return memory.NewEmbeddingsClient(&platform.Env{
		Vars: platform.MapVars{
			"LFM2_EMBEDDINGS_URL":        "http://embed.test/v1/embeddings",
			"LFM2_EMBEDDINGS_TIMEOUT_MS": "1000",
			"LFM2_EMBEDDINGS_RETRIES":    "0",
		},
		HTTP:  server,
		Clock: clock,
	})
}

func catalogBatchTestTextIndex(texts []string) map[string]int {
	index := make(map[string]int, len(texts))
	for position, text := range texts {
		index[text] = position
	}
	return index
}

func TestCatalogVectorsBatchUsesTwoCallsCacheShapeAndQueryIdentity(t *testing.T) {
	entries, texts := catalogBatchTestEntries(33)
	server := &catalogBatchTestHTTP{textIndex: catalogBatchTestTextIndex(texts)}
	cache := newCatalogTestCache()
	clock := newCatalogTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &catalogTestLogger{}
	service := newCatalogTestService(entries, catalogBatchTestClient(server, clock), cache, clock, logger)
	if !service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("batch vector build failed")
	}
	requests := server.snapshotRequests()
	if len(requests) != 2 {
		t.Fatalf("batch HTTP requests = %d, want 2: %#v", len(requests), requests)
	}
	if !requests[0].Array || len(requests[0].Inputs) != astCatalogBatchSize {
		t.Fatalf("first batch = %#v, want 32 array inputs", requests[0])
	}
	for index := 0; index < astCatalogBatchSize; index++ {
		if requests[0].Inputs[index] != texts[index] {
			t.Fatalf("first batch input %d = %q, want %q", index, requests[0].Inputs[index], texts[index])
		}
	}
	// A one-entry final window reuses the single-text behavior (string input).
	if requests[1].Array || len(requests[1].Inputs) != 1 || requests[1].Inputs[0] != texts[32] {
		t.Fatalf("second batch = %#v, want one string input", requests[1])
	}
	for _, request := range requests {
		if request.Model != astCatalogModel || request.Kind != "document" {
			t.Fatalf("document request model/kind = %q/%q", request.Model, request.Kind)
		}
	}

	values, ttls, gets, sets := cache.snapshot()
	if gets != 1 || sets != 1 || len(values) != 1 {
		t.Fatalf("cache gets=%d sets=%d values=%d", gets, sets, len(values))
	}
	keyPattern := regexp.MustCompile(`^ast_catalog:vectors:v1:[0-9a-f]{24}$`)
	for key, value := range values {
		if !keyPattern.MatchString(key) {
			t.Fatalf("cache key = %q", key)
		}
		if ttls[key] != astCatalogVectorCacheTTL {
			t.Fatalf("cache ttl = %v", ttls[key])
		}
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil || len(decoded) != len(texts)*astCatalogDim*4 {
			t.Fatalf("cache value bytes = %d err=%v", len(decoded), err)
		}
		for vectorIndex := 0; vectorIndex < len(texts); vectorIndex++ {
			offset := vectorIndex * astCatalogDim * 4
			got := math.Float32frombits(binary.LittleEndian.Uint32(decoded[offset : offset+4]))
			if got != float32(vectorIndex+1) {
				t.Fatalf("cached vector %d first value = %v, want %d", vectorIndex, got, vectorIndex+1)
			}
		}
	}

	rawQuery := "  intención ñandú 日本語  "
	matches, vectorUsed := service.catalog.SearchContext(context.Background(), rawQuery, "action", 7, 3)
	if !vectorUsed || len(matches) == 0 {
		t.Fatalf("semantic query = %#v vector=%v", matches, vectorUsed)
	}
	allRequests := server.snapshotRequests()
	if len(allRequests) != 3 {
		t.Fatalf("HTTP requests after query = %d, want 3", len(allRequests))
	}
	queryRequest := allRequests[2]
	if queryRequest.Kind != "query" || queryRequest.Model != astCatalogModel || queryRequest.Array ||
		len(queryRequest.Inputs) != 1 || queryRequest.Inputs[0] != rawQuery {
		t.Fatalf("query request = %#v, want raw UTF-8 query identity", queryRequest)
	}
}

func TestCatalogVectorBatchPartialFailureDoesNotPoisonCache(t *testing.T) {
	entries, texts := catalogBatchTestEntries(33)
	textIndex := catalogBatchTestTextIndex(texts)
	server := &catalogBatchTestHTTP{textIndex: textIndex, failAt: 2}
	cache := newCatalogTestCache()
	clock := newCatalogTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &catalogTestLogger{}
	service := newCatalogTestService(entries, catalogBatchTestClient(server, clock), cache, clock, logger)
	if service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("warm-up should fail when the second batch fails")
	}
	if got := len(server.snapshotRequests()); got != 2 {
		t.Fatalf("requests after second-batch failure = %d, want 2", got)
	}
	values, _, _, sets := cache.snapshot()
	if sets != 0 || len(values) != 0 {
		t.Fatalf("partial failure wrote cache sets=%d values=%d", sets, len(values))
	}
	matches, vectorUsed := service.catalog.Search("batch.action.00", "action", 7, 3)
	if vectorUsed || len(matches) != 1 || matches[0].Name != "batch.action.00" {
		t.Fatalf("keyword fallback = %#v vector=%v", matches, vectorUsed)
	}

	clock.advance(31 * time.Second)
	server.setFailAt(0)
	if !service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("retry after partial failure should succeed")
	}
	if got := len(server.snapshotRequests()); got != 4 {
		t.Fatalf("requests after successful retry = %d, want 4", got)
	}
	values, _, _, sets = cache.snapshot()
	if sets != 1 || len(values) != 1 {
		t.Fatalf("retry cache sets=%d values=%d", sets, len(values))
	}
	for _, value := range values {
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil || len(decoded) != len(texts)*astCatalogDim*4 {
			t.Fatalf("retry cache value bytes = %d err=%v", len(decoded), err)
		}
		for vectorIndex := 0; vectorIndex < len(texts); vectorIndex++ {
			offset := vectorIndex * astCatalogDim * 4
			got := math.Float32frombits(binary.LittleEndian.Uint32(decoded[offset : offset+4]))
			if got != float32(vectorIndex+1) {
				t.Fatalf("retry cached vector %d first value = %v, want %d", vectorIndex, got, vectorIndex+1)
			}
		}
	}

	// A short first batch is rejected before any second request or cache write.
	shortServer := &catalogBatchTestHTTP{textIndex: textIndex, shortAt: 1}
	shortCache := newCatalogTestCache()
	shortService := newCatalogTestService(entries, catalogBatchTestClient(shortServer, clock), shortCache, clock, logger)
	if shortService.catalog.EnsureVectors(context.Background()) {
		t.Fatal("short batch response should fail warm-up")
	}
	if got := len(shortServer.snapshotRequests()); got != 1 {
		t.Fatalf("requests after short first batch = %d, want 1", got)
	}
	shortValues, _, _, shortSets := shortCache.snapshot()
	if shortSets != 0 || len(shortValues) != 0 {
		t.Fatalf("short batch response wrote cache sets=%d values=%d", shortSets, len(shortValues))
	}
}
