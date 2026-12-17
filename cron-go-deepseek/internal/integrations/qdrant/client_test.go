package qdrant

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

type capturedRequest struct {
	method      string
	url         string
	rawQuery    string
	apiKey      string
	userAgent   string
	contentType string
	accept      string
	body        string
}

type fakeDoer struct {
	captured []capturedRequest
	respond  func(req *http.Request, body []byte) (*http.Response, error)
}

func (f *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	var raw []byte
	if req.Body != nil {
		raw, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	f.captured = append(f.captured, capturedRequest{
		method:      req.Method,
		url:         req.URL.String(),
		rawQuery:    req.URL.RawQuery,
		apiKey:      req.Header.Get("api-key"),
		userAgent:   req.Header.Get("User-Agent"),
		contentType: req.Header.Get("Content-Type"),
		accept:      req.Header.Get("Accept"),
		body:        string(raw),
	})
	return f.respond(req, raw)
}

func response(status int, body string) *http.Response {
	statusText := http.StatusText(status)
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, statusText),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newTestClient(t *testing.T, doer *fakeDoer) *Client {
	t.Helper()
	client, err := NewClient(platform.MapVars{
		"QDRANT_HOST":    "qdrant.test",
		"QDRANT_PORT":    "6333",
		"QDRANT_API_KEY": "test-key",
	}, doer)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

func TestNewClientRequiresHostPortAndKey(t *testing.T) {
	for _, vars := range []platform.MapVars{
		{},
		{"QDRANT_PORT": "6333", "QDRANT_API_KEY": "k"},
		{"QDRANT_HOST": "h", "QDRANT_API_KEY": "k"},
		{"QDRANT_HOST": "h", "QDRANT_PORT": "6333"},
	} {
		if _, err := NewClient(vars, &fakeDoer{}); err == nil || err.Error() != "QDRANT_HOST, QDRANT_PORT, or QDRANT_API_KEY is not set" {
			t.Fatalf("NewClient(%v) error = %v", vars, err)
		}
	}
}

func TestCollectionNamesHandshake(t *testing.T) {
	doer := &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return response(200, `{"status":"ok","result":{"collections":[{"name":"twitch_chat_logs"},{"name":"twitch_channel_memories"}]}}`), nil
	}}
	client := newTestClient(t, doer)
	names, err := client.CollectionNames(context.Background())
	if err != nil {
		t.Fatalf("CollectionNames: %v", err)
	}
	if len(names) != 2 || names[0] != "twitch_chat_logs" || names[1] != "twitch_channel_memories" {
		t.Fatalf("names = %#v", names)
	}
	if len(doer.captured) != 1 {
		t.Fatalf("requests = %d", len(doer.captured))
	}
	req := doer.captured[0]
	if req.method != http.MethodGet || req.url != "http://qdrant.test:6333/collections" {
		t.Fatalf("request = %+v", req)
	}
	if req.apiKey != "test-key" || req.userAgent != qdrantUserAgent {
		t.Fatalf("headers = %+v", req)
	}
	if req.body != "" {
		t.Fatalf("GET body = %q", req.body)
	}
}

func TestCollectionNamesRejectsMalformedResponse(t *testing.T) {
	for _, body := range []string{
		`{"result":{"collections":"nope"}}`,
		`{"result":null}`,
		`{"status":"ok"}`,
	} {
		doer := &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
			return response(200, body), nil
		}}
		if _, err := newTestClient(t, doer).CollectionNames(context.Background()); err == nil {
			t.Fatalf("body %s: expected error", body)
		}
	}
}

func TestFacetRequestWireShape(t *testing.T) {
	cases := []struct {
		name     string
		args     FacetArgs
		wantBody string
	}{
		{
			name:     "without filter",
			args:     FacetArgs{Key: "channel_id", Limit: 2, Exact: true},
			wantBody: `{"key":"channel_id","limit":2,"exact":true}`,
		},
		{
			name: "with except filter",
			args: FacetArgs{Key: "channel_id", Limit: 10000, Exact: true, Filter: &Filter{Must: []Condition{{
				Key: "channel_id", Match: &Match{Except: []string{"a", "b"}},
			}}}},
			wantBody: `{"key":"channel_id","limit":10000,"filter":{"must":[{"key":"channel_id","match":{"except":["a","b"]}}]},"exact":true}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
				return response(200, `{"result":{"hits":[]}}`), nil
			}}
			client := newTestClient(t, doer)
			result, err := client.Facet(context.Background(), ChatLogsCollection, tc.args)
			if err != nil {
				t.Fatalf("Facet: %v", err)
			}
			if len(result.Hits) != 0 {
				t.Fatalf("hits = %#v", result.Hits)
			}
			req := doer.captured[0]
			if req.method != http.MethodPost || req.url != "http://qdrant.test:6333/collections/twitch_chat_logs/facet" {
				t.Fatalf("request = %+v", req)
			}
			if req.body != tc.wantBody {
				t.Fatalf("body = %s, want %s", req.body, tc.wantBody)
			}
			if req.contentType != "application/json" || req.accept != "application/json" {
				t.Fatalf("content headers = %+v", req)
			}
			if req.apiKey != "test-key" {
				t.Fatalf("api-key = %q", req.apiKey)
			}
		})
	}
}

func TestFacetParsesHitsAndMissingHits(t *testing.T) {
	doer := &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return response(200, `{"result":{"hits":[{"value":"a","count":2},{"value":null,"count":1},{"count":4},{"value":"日本語","count":2}]}}`), nil
	}}
	result, err := newTestClient(t, doer).Facet(context.Background(), ChatLogsCollection, FacetArgs{Key: "channel_id", Limit: 10, Exact: true})
	if err != nil {
		t.Fatalf("Facet: %v", err)
	}
	if len(result.Hits) != 4 {
		t.Fatalf("hits = %#v", result.Hits)
	}
	if result.Hits[0].Value != "a" || result.Hits[0].Count != 2 {
		t.Fatalf("hit0 = %#v", result.Hits[0])
	}
	if result.Hits[1].Value != "" || result.Hits[2].Value != "" || result.Hits[3].Value != "日本語" {
		t.Fatalf("hits = %#v", result.Hits)
	}

	doer = &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return response(200, `{"result":{"hits":null}}`), nil
	}}
	result, err = newTestClient(t, doer).Facet(context.Background(), ChatLogsCollection, FacetArgs{Key: "channel_id", Limit: 10, Exact: true})
	if err != nil || len(result.Hits) != 0 {
		t.Fatalf("null hits: result=%#v err=%v", result, err)
	}

	for _, body := range []string{
		`{"result":{"hits":"oops"}}`,
		`{"result":null}`,
		`{"status":"ok"}`,
	} {
		doer = &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
			return response(200, body), nil
		}}
		if _, err := newTestClient(t, doer).Facet(context.Background(), ChatLogsCollection, FacetArgs{Key: "channel_id", Limit: 10, Exact: true}); err == nil {
			t.Fatalf("body %s: expected error", body)
		}
	}
}

func TestCountAndDeleteWireShapeAndParsing(t *testing.T) {
	filter := ExpiredFilter("cha-日本", 1_700_000_000)
	doer := &fakeDoer{respond: func(req *http.Request, _ []byte) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/points/count") {
			return response(200, `{"result":{"count":3}}`), nil
		}
		return response(200, `{"result":{"status":"completed","operation_id":11}}`), nil
	}}
	client := newTestClient(t, doer)
	count, err := client.Count(context.Background(), ChatLogsCollection, CountArgs{Filter: &filter, Exact: true})
	if err != nil || count.Count != 3 {
		t.Fatalf("Count = %#v, %v", count, err)
	}
	deleted, err := client.Delete(context.Background(), ChatLogsCollection, DeleteArgs{Wait: true, Filter: &filter})
	if err != nil || deleted.Status != "completed" || deleted.OperationID != 11 {
		t.Fatalf("Delete = %#v, %v", deleted, err)
	}
	if len(doer.captured) != 2 {
		t.Fatalf("requests = %d", len(doer.captured))
	}
	wantFilter := `{"must":[{"key":"channel_id","match":{"value":"cha-日本"}},{"key":"timestamp","range":{"lt":1700000000}}]}`
	countReq := doer.captured[0]
	if countReq.method != http.MethodPost || countReq.url != "http://qdrant.test:6333/collections/twitch_chat_logs/points/count" {
		t.Fatalf("count request = %+v", countReq)
	}
	if countReq.body != `{"filter":`+wantFilter+`,"exact":true}` {
		t.Fatalf("count body = %s", countReq.body)
	}
	deleteReq := doer.captured[1]
	if deleteReq.method != http.MethodPost || deleteReq.url != "http://qdrant.test:6333/collections/twitch_chat_logs/points/delete?wait=true" {
		t.Fatalf("delete request = %+v", deleteReq)
	}
	if deleteReq.rawQuery != "wait=true" {
		t.Fatalf("delete query = %q", deleteReq.rawQuery)
	}
	if deleteReq.body != `{"filter":`+wantFilter+`}` {
		t.Fatalf("delete body = %s", deleteReq.body)
	}

	doer = &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return response(200, `{"result":{}}`), nil
	}}
	if _, err := newTestClient(t, doer).Delete(context.Background(), ChatLogsCollection, DeleteArgs{Filter: &filter}); err != nil {
		t.Fatalf("Delete wait=false: %v", err)
	}
	if len(doer.captured) != 1 || doer.captured[0].rawQuery != "" || strings.HasSuffix(doer.captured[0].url, "?") {
		t.Fatalf("delete wait=false request = %+v", doer.captured)
	}
}

func TestCountFailClosedOnMalformedResult(t *testing.T) {
	for _, body := range []string{
		`{"result":{}}`,
		`{"result":{"count":"3"}}`,
		`{"result":{"count":-1}}`,
		`{"result":{"count":1.5}}`,
		`{"result":{"count":true}}`,
		`{"result":null}`,
		`{"status":"ok"}`,
	} {
		doer := &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
			return response(200, body), nil
		}}
		if value, err := newTestClient(t, doer).Count(context.Background(), ChatLogsCollection, CountArgs{Exact: true}); err == nil {
			t.Fatalf("body %s: Count = %#v, expected error", body, value)
		}
	}
}

func TestClientErrorsKeepCredentialFreeNameAndStatus(t *testing.T) {
	doer := &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return response(503, `{"detail":"secret-body-token"}`), nil
	}}
	client := newTestClient(t, doer)
	_, err := client.Count(context.Background(), ChatLogsCollection, CountArgs{Exact: true})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("error type = %T (%v)", err, err)
	}
	if requestErr.Name != "QdrantClientUnexpectedResponseError" || requestErr.Status != 503 {
		t.Fatalf("error = %+v", requestErr)
	}
	if strings.Contains(err.Error(), "secret-body-token") {
		t.Fatalf("error leaked response body: %v", err)
	}
	if got := DescribeError(err); got != "QdrantClientUnexpectedResponseError 503" {
		t.Fatalf("DescribeError = %q", got)
	}

	doer = &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return response(200, `not-json`), nil
	}}
	_, err = newTestClient(t, doer).Count(context.Background(), ChatLogsCollection, CountArgs{Exact: true})
	if !errors.As(err, &requestErr) || requestErr.Name != "SyntaxError" {
		t.Fatalf("malformed JSON error = %#v (%v)", err, err)
	}

	doer = &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return nil, errors.New("dial failed")
	}}
	_, err = newTestClient(t, doer).Count(context.Background(), ChatLogsCollection, CountArgs{Exact: true})
	if !errors.As(err, &requestErr) || requestErr.Name != "TypeError" || requestErr.Status != 0 {
		t.Fatalf("transport error = %#v (%v)", err, err)
	}
	if got := DescribeError(err); got != "TypeError" {
		t.Fatalf("DescribeError transport = %q", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	doer = &fakeDoer{respond: func(req *http.Request, _ []byte) (*http.Response, error) {
		return nil, req.Context().Err()
	}}
	_, err = newTestClient(t, doer).Count(ctx, ChatLogsCollection, CountArgs{Exact: true})
	if !errors.As(err, &requestErr) || requestErr.Name != "AbortError" {
		t.Fatalf("canceled error = %#v (%v)", err, err)
	}

	doer = &fakeDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return response(500, `{}`), nil
	}}
	_, err = newTestClient(t, doer).Delete(context.Background(), ChatLogsCollection, DeleteArgs{Wait: true})
	if got := DescribeError(err); got != "QdrantClientUnexpectedResponseError 500" {
		t.Fatalf("DescribeError delete = %q", got)
	}
}
