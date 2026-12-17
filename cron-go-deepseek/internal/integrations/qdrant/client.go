// Package qdrant implements the Qdrant REST calls and chat-log retention logic
// used by the cron workers. The retention rules mirror
// dimabot/src/utils/qdrant/functions/chat_logs/chat_log_retention.qdrant.ts.
package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	qdrantUserAgent    = "qdrant-js/1.20.0"
	maxResponseBytes   = 64 << 20
	unrecognizedStatus = "(Unrecognized Status Code)"
)

// RequestError carries the TS error name and optional HTTP status so failure
// reports stay short and credential-free (name and status only, never bodies
// or URLs).
type RequestError struct {
	Name    string
	Status  int
	Message string
}

func (e *RequestError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Name
}

// ErrorName mirrors the TypeScript error.name used by describeError.
func (e *RequestError) ErrorName() string {
	if e == nil || e.Name == "" {
		return "Error"
	}
	return e.Name
}

// StatusCode returns the HTTP status when the error came from a response.
func (e *RequestError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.Status
}

// Client is the minimal Qdrant REST client needed by chat log retention.
type Client struct {
	baseURL string
	apiKey  string
	doer    platform.Doer
}

// NewClient validates QDRANT_HOST, QDRANT_PORT and QDRANT_API_KEY exactly as
// the TypeScript connection helper does.
func NewClient(vars platform.Vars, doer platform.Doer) (*Client, error) {
	if vars == nil {
		return nil, errors.New("QDRANT_HOST, QDRANT_PORT, or QDRANT_API_KEY is not set")
	}
	host := vars.Get("QDRANT_HOST")
	port := vars.Get("QDRANT_PORT")
	apiKey := vars.Get("QDRANT_API_KEY")
	if host == "" || port == "" || apiKey == "" {
		return nil, errors.New("QDRANT_HOST, QDRANT_PORT, or QDRANT_API_KEY is not set")
	}
	return &Client{
		baseURL: "http://" + host + ":" + port,
		apiKey:  apiKey,
		doer:    doer,
	}, nil
}

// CollectionPath builds a collection REST path with the percent-escaped
// collection name and caller-supplied suffix (which may carry a query string).
func CollectionPath(collection, suffix string) string {
	return "/collections/" + url.PathEscape(collection) + suffix
}

// CollectionNames performs the startup GET /collections handshake and returns
// the collection count, matching getQdrantConnection's connection probe.
func (c *Client) CollectionNames(ctx context.Context) ([]string, error) {
	root, err := c.do(ctx, http.MethodGet, "/collections", nil)
	if err != nil {
		return nil, err
	}
	if doc.Map(root, "result") == nil {
		return nil, &RequestError{Name: "Error", Message: "Result came uninitialized"}
	}
	collections := doc.Array(root, "result", "collections")
	if collections == nil {
		return nil, &RequestError{Name: "TypeError", Message: "collections is not iterable"}
	}
	names := make([]string, 0, len(collections))
	for _, item := range collections {
		names = append(names, doc.String(item, "name"))
	}
	return names, nil
}

type facetRequest struct {
	Key    string  `json:"key"`
	Limit  int64   `json:"limit"`
	Filter *Filter `json:"filter,omitempty"`
	Exact  bool    `json:"exact"`
}

type countRequest struct {
	Filter *Filter `json:"filter,omitempty"`
	Exact  bool    `json:"exact"`
}

type deleteRequest struct {
	Filter *Filter `json:"filter,omitempty"`
}

// Facet calls POST /collections/{collection}/facet with the exact qdrant-js
// body shape ({key, limit, filter?, exact}).
func (c *Client) Facet(ctx context.Context, collection string, args FacetArgs) (FacetResult, error) {
	path := CollectionPath(collection, "/facet")
	root, err := c.do(ctx, http.MethodPost, path, facetRequest{
		Key:    args.Key,
		Limit:  args.Limit,
		Filter: args.Filter,
		Exact:  args.Exact,
	})
	if err != nil {
		return FacetResult{}, err
	}
	if doc.Map(root, "result") == nil {
		return FacetResult{}, &RequestError{Name: "Error", Message: "Result came uninitialized"}
	}
	var hits []FacetHit
	hitsRaw := doc.Get(root, "result", "hits")
	if hitsRaw != nil {
		array := doc.Array(hitsRaw)
		if array == nil {
			return FacetResult{}, &RequestError{Name: "TypeError", Message: "hits is not iterable"}
		}
		hits = make([]FacetHit, 0, len(array))
		for _, item := range array {
			hits = append(hits, FacetHit{
				Value: facetValue(item),
				Count: doc.Int(item, "count"),
			})
		}
	}
	return FacetResult{Hits: hits}, nil
}

// Count calls POST /collections/{collection}/points/count with exact:true.
func (c *Client) Count(ctx context.Context, collection string, args CountArgs) (CountResult, error) {
	path := CollectionPath(collection, "/points/count")
	root, err := c.do(ctx, http.MethodPost, path, countRequest{Filter: args.Filter, Exact: args.Exact})
	if err != nil {
		return CountResult{}, err
	}
	if doc.Map(root, "result") == nil {
		return CountResult{}, &RequestError{Name: "Error", Message: "Result came uninitialized"}
	}
	count, ok := NonNegativeInt(doc.Get(root, "result", "count"))
	if !ok {
		return CountResult{}, &RequestError{Name: "TypeError", Message: "count is not a non-negative integer"}
	}
	return CountResult{Count: count}, nil
}

// Delete calls POST /collections/{collection}/points/delete?wait=true with the
// filter in the JSON body.
func (c *Client) Delete(ctx context.Context, collection string, args DeleteArgs) (DeleteResult, error) {
	path := CollectionPath(collection, "/points/delete")
	if args.Wait {
		path += "?wait=true"
	}
	root, err := c.do(ctx, http.MethodPost, path, deleteRequest{Filter: args.Filter})
	if err != nil {
		return DeleteResult{}, err
	}
	result := doc.Map(root, "result")
	if result == nil {
		return DeleteResult{}, &RequestError{Name: "Error", Message: "Result came uninitialized"}
	}
	return DeleteResult{
		Status:      doc.String(result, "status"),
		OperationID: doc.Int(result, "operation_id"),
	}, nil
}

// Request sends one JSON request through the shared Qdrant transport to path
// (which may include a query string) and returns the decoded JSON document.
func (c *Client) Request(ctx context.Context, method, path string, body any) (any, error) {
	return c.do(ctx, method, path, body)
}

func encodeJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) (any, error) {
	if c == nil || c.doer == nil {
		return nil, &RequestError{Name: "TypeError", Message: "http client is not configured"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var payload io.Reader
	if body != nil {
		encoded, err := encodeJSON(body)
		if err != nil {
			return nil, &RequestError{Name: "TypeError", Message: err.Error()}
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return nil, &RequestError{Name: "TypeError", Message: err.Error()}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("User-Agent", qdrantUserAgent)
	req.Header.Set("api-key", c.apiKey)

	resp, err := c.doer.Do(req)
	if err != nil {
		name := "TypeError"
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			name = "AbortError"
		}
		return nil, &RequestError{Name: name, Message: err.Error()}
	}
	if resp == nil {
		return nil, &RequestError{Name: "TypeError", Message: "http response is nil"}
	}
	var raw []byte
	if resp.Body != nil {
		defer resp.Body.Close()
		var readErr error
		raw, readErr = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		if readErr != nil {
			return nil, &RequestError{Name: "TypeError", Message: readErr.Error()}
		}
		if len(raw) > maxResponseBytes {
			return nil, &RequestError{Name: "TypeError", Message: "Qdrant response body exceeds limit"}
		}
	}

	var parsed any
	parseErr := json.Unmarshal(raw, &parsed)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		statusText := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
		if statusText == "" {
			statusText = unrecognizedStatus
		}
		// Keep request bodies, response bodies and URLs out of error text; only
		// the status and short reason phrase are safe to log.
		message := fmt.Sprintf("Unexpected Response: %d (%s)", resp.StatusCode, statusText)
		return nil, &RequestError{
			Name:    "QdrantClientUnexpectedResponseError",
			Status:  resp.StatusCode,
			Message: message,
		}
	}
	if parseErr != nil {
		return nil, &RequestError{Name: "SyntaxError", Message: parseErr.Error()}
	}
	return parsed, nil
}

func facetValue(item any) any {
	value := doc.Get(item, "value")
	if value == nil {
		return ""
	}
	return value
}

// facetString renders a facet value as the TypeScript `String(hit.value ?? ”)`
// expression would for keyword/JSON scalar values.
func facetString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case float64:
		if typed == 0 {
			return "0"
		}
		return strings.TrimSpace(fmt.Sprintf("%v", typed))
	case float32:
		return facetString(float64(typed))
	case int:
		return fmt.Sprintf("%d", typed)
	case int64:
		return fmt.Sprintf("%d", typed)
	case int32:
		return fmt.Sprintf("%d", typed)
	case uint:
		return fmt.Sprintf("%d", typed)
	case uint64:
		return fmt.Sprintf("%d", typed)
	default:
		return fmt.Sprintf("%v", typed)
	}
}

// NonNegativeInt parses a decoded JSON/BSON integral value for Qdrant counts.
func NonNegativeInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed < 0 || typed != math.Trunc(typed) {
			return 0, false
		}
		if typed >= 9223372036854775808.0 {
			return 0, false
		}
		return int64(typed), true
	case float32:
		return NonNegativeInt(float64(typed))
	case int:
		if typed < 0 {
			return 0, false
		}
		return int64(typed), true
	case int64:
		if typed < 0 {
			return 0, false
		}
		return typed, true
	case int32:
		if typed < 0 {
			return 0, false
		}
		return int64(typed), true
	case uint:
		if uint64(typed) > math.MaxInt64 {
			return 0, false
		}
		return int64(typed), true
	case uint64:
		if typed > math.MaxInt64 {
			return 0, false
		}
		return int64(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil || parsed < 0 {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}
