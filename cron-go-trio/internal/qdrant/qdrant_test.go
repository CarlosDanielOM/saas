package qdrant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/core"
)

type stubHTTP func(*http.Request) (*http.Response, error)

func (f stubHTTP) Do(req *http.Request) (*http.Response, error) { return f(req) }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestConfigValidationFailsClosed(t *testing.T) {
	called := false
	httpStub := stubHTTP(func(*http.Request) (*http.Response, error) {
		called = true
		return jsonResp(200, `{"status":"ok","result":{"collections":[]}}`), nil
	})
	cases := []core.MapVars{
		{},
		{"QDRANT_HOST": "qdrant.test", "QDRANT_PORT": "6333"},
		{"QDRANT_HOST": "http://qdrant.test", "QDRANT_PORT": "6333", "QDRANT_API_KEY": "k"},
		{"QDRANT_HOST": "qdrant.test", "QDRANT_PORT": "0", "QDRANT_API_KEY": "k"},
		{"QDRANT_HOST": "qdrant.test", "QDRANT_PORT": "99999", "QDRANT_API_KEY": "k"},
	}
	for i, vars := range cases {
		c := New(&core.Env{Vars: vars, HTTP: httpStub})
		if _, err := c.Ping(context.Background()); err == nil {
			t.Fatalf("case %d: expected config error", i)
		}
	}
	if called {
		t.Fatal("expected zero HTTP requests for invalid config")
	}

	// Path traversal / scheme injection rejected.
	c := New(&core.Env{
		Vars: core.MapVars{"QDRANT_HOST": "qdrant.test", "QDRANT_PORT": "6333", "QDRANT_API_KEY": "k"},
		HTTP: httpStub,
	})
	for _, badPath := range []string{"collections", "//evil.test/x", "/collections#frag", `/collections\bad`} {
		if err := c.Request(context.Background(), http.MethodGet, badPath, nil, nil); err == nil {
			t.Fatalf("path %q: expected validation error", badPath)
		}
	}
	if called {
		t.Fatal("expected zero HTTP requests for invalid paths")
	}
}

func TestTypedOperationsAndGenericRequest(t *testing.T) {
	type captured struct {
		method string
		path   string
		query  string
		apiKey string
		body   map[string]any
	}
	var calls []captured
	env := &core.Env{
		Vars: core.MapVars{
			"QDRANT_HOST":    "qdrant.test",
			"QDRANT_PORT":    "6333",
			"QDRANT_API_KEY": "qdrant-secret-key",
		},
		HTTP: stubHTTP(func(req *http.Request) (*http.Response, error) {
			var body map[string]any
			if req.Body != nil {
				raw, _ := io.ReadAll(req.Body)
				if len(raw) > 0 {
					_ = json.Unmarshal(raw, &body)
				}
			}
			calls = append(calls, captured{
				method: req.Method,
				path:   req.URL.Path,
				query:  req.URL.RawQuery,
				apiKey: req.Header.Get("api-key"),
				body:   body,
			})
			switch req.URL.Path {
			case "/collections":
				return jsonResp(200, `{"status":"ok","result":{"collections":[{"name":"twitch_chat_logs"},{"name":"twitch_channel_memories"}]}}`), nil
			case "/collections/twitch_chat_logs/facet":
				return jsonResp(200, `{"status":"ok","result":{"hits":[{"value":"ch-1","count":5},{"value":42,"count":2},{"value":"sofía_🎮","count":1}]}}`), nil
			case "/collections/twitch_chat_logs/points/count":
				return jsonResp(200, `{"status":"ok","result":{"count":17}}`), nil
			case "/collections/twitch_chat_logs/points/delete":
				return jsonResp(200, `{"status":"ok","result":{"operation_id":1,"status":"completed"}}`), nil
			case "/collections/twitch_channel_memories/points/query/batch":
				return jsonResp(200, `{"status":"ok","result":[{"points":[{"id":7,"score":0.91,"payload":{"summary":"¡Hola 日本語!"}}]}]}`), nil
			case "/collections/twitch_chat_logs/points/scroll":
				return jsonResp(200, `{"status":"ok","result":{"points":[{"id":"uuid-1","payload":{"message":"こんにちは 🎮"}}]}}`), nil
			case "/collections/twitch_channel_memories/points":
				if req.Method == http.MethodPut {
					return jsonResp(200, `{"status":"ok","result":{"operation_id":2,"status":"completed"}}`), nil
				}
				return jsonResp(200, `{"status":"ok","result":[{"id":7,"payload":{"summary":"¡Hola!"}}]}`), nil
			default:
				return jsonResp(404, `{"status":{"error":"not found"}}`), nil
			}
		}),
	}
	c := New(env)
	ctx := context.Background()

	n, err := c.Ping(ctx)
	if err != nil || n != 2 {
		t.Fatalf("Ping: n=%d err=%v", n, err)
	}

	facet, err := c.Facet(ctx, ChatLogsCollection, FacetRequest{Key: "channel_id", Limit: 100, Exact: true})
	if err != nil || len(facet.Hits) != 3 {
		t.Fatalf("Facet: %+v err=%v", facet, err)
	}
	if facet.Hits[0].ValueString() != "ch-1" || facet.Hits[1].ValueString() != "42" || facet.Hits[2].ValueString() != "sofía_🎮" {
		t.Fatalf("unexpected facet ValueString: %q %q %q", facet.Hits[0].ValueString(), facet.Hits[1].ValueString(), facet.Hits[2].ValueString())
	}

	cutoff := float64(1700000000)
	filter := &Filter{Must: []Condition{
		{Key: "channel_id", Match: &Match{Value: "ch-1"}},
		{Key: "timestamp", Range: &Range{Lt: &cutoff}},
	}}
	cnt, err := c.Count(ctx, ChatLogsCollection, CountRequest{Filter: filter, Exact: true})
	if err != nil || cnt != 17 {
		t.Fatalf("Count: cnt=%d err=%v", cnt, err)
	}

	if err := c.Delete(ctx, ChatLogsCollection, DeleteRequest{Filter: filter}, true); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// Generic HTTP request for stream memory query/batch.
	var batchOut []struct {
		Points []struct {
			ID      int64          `json:"id"`
			Score   float64        `json:"score"`
			Payload map[string]any `json:"payload"`
		} `json:"points"`
	}
	if err := c.RequestResult(ctx, http.MethodPost, "/collections/twitch_channel_memories/points/query/batch",
		map[string]any{"searches": []any{map[string]any{"query": []float64{0.1, 0.2}, "limit": 5}}}, &batchOut); err != nil {
		t.Fatalf("RequestResult query/batch: %v", err)
	}
	if len(batchOut) != 1 || batchOut[0].Points[0].Payload["summary"] != "¡Hola 日本語!" {
		t.Fatalf("unexpected batchOut: %+v", batchOut)
	}

	scroll, err := c.Scroll(ctx, ChatLogsCollection, ScrollRequest{Limit: 10, WithPayload: true, WithVector: false})
	if err != nil || len(scroll.Points) != 1 || scroll.Points[0].Payload["message"] != "こんにちは 🎮" {
		t.Fatalf("Scroll: %+v err=%v", scroll, err)
	}

	pts, err := c.Retrieve(ctx, ChannelMemoriesCollection, RetrieveRequest{IDs: []any{7}, WithPayload: true})
	if err != nil || len(pts) != 1 || pts[0].Payload["summary"] != "¡Hola!" {
		t.Fatalf("Retrieve: %+v err=%v", pts, err)
	}

	if err := c.Upsert(ctx, ChannelMemoriesCollection, []Point{{ID: 7, Vector: []float64{0.5}, Payload: map[string]any{"summary": "Sofía"}}}, true); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	// Every call carried api-key, and Delete/Upsert set wait=true.
	for i, call := range calls {
		if call.apiKey != "qdrant-secret-key" {
			t.Fatalf("call %d missing api-key", i)
		}
	}
	if calls[3].query != "wait=true" {
		t.Fatalf("expected Delete wait=true, got %q", calls[3].query)
	}
	if calls[7].method != http.MethodPut || calls[7].query != "wait=true" {
		t.Fatalf("expected Upsert PUT wait=true, got %s %q", calls[7].method, calls[7].query)
	}
}

func TestProviderFailuresRedirectsAndMalformedResponses(t *testing.T) {
	vars := core.MapVars{"QDRANT_HOST": "qdrant.test", "QDRANT_PORT": "6333", "QDRANT_API_KEY": "secret-xyz"}

	// 503 error returns *HTTPError without leaking API key or raw body in Error().
	c := New(&core.Env{
		Vars: vars,
		HTTP: stubHTTP(func(*http.Request) (*http.Response, error) {
			return jsonResp(503, `{"status":{"error":"secret-xyz service unavailable"}}`), nil
		}),
	})
	_, err := c.Count(context.Background(), ChatLogsCollection, CountRequest{Exact: true})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 503 {
		t.Fatalf("expected HTTPError 503, got %v", err)
	}
	if strings.Contains(httpErr.Error(), "secret-xyz") {
		t.Fatalf("HTTPError.Error() leaked secret: %q", httpErr.Error())
	}

	// Missing count field is rejected as malformed instead of returning 0.
	c = New(&core.Env{
		Vars: vars,
		HTTP: stubHTTP(func(*http.Request) (*http.Response, error) {
			return jsonResp(200, `{"status":"ok","result":{}}`), nil
		}),
	})
	if _, err := c.Count(context.Background(), ChatLogsCollection, CountRequest{Exact: true}); err == nil {
		t.Fatal("expected error for missing count field")
	}

	// Error status envelope rejected.
	c = New(&core.Env{
		Vars: vars,
		HTTP: stubHTTP(func(*http.Request) (*http.Response, error) {
			return jsonResp(200, `{"status":{"error":"collection missing"}}`), nil
		}),
	})
	if _, err := c.Ping(context.Background()); err == nil {
		t.Fatal("expected error for Qdrant error status envelope")
	}

	// Plain *http.Client still rejects redirects without following.
	redirectCalls := 0
	c = New(&core.Env{
		Vars: vars,
		HTTP: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				redirectCalls++
				return &http.Response{
					StatusCode: 307,
					Header:     http.Header{"Location": []string{"http://evil.test/steal"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}),
		},
	})
	if _, err := c.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected redirect error, got %v", err)
	}
	if redirectCalls != 1 {
		t.Fatalf("expected redirect not followed, got %d calls", redirectCalls)
	}
}
