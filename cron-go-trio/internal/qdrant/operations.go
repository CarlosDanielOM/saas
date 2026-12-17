package qdrant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"dimacron/internal/doc"
)

const (
	ChatLogsCollection        = "twitch_chat_logs"
	ChannelMemoriesCollection = "twitch_channel_memories"
)

// Filter matches Qdrant's REST Filter schema.
type Filter struct {
	Must    []Condition `json:"must,omitempty"`
	Should  []Condition `json:"should,omitempty"`
	MustNot []Condition `json:"must_not,omitempty"`
}

// Condition matches a Qdrant field condition.
type Condition struct {
	Key   string `json:"key,omitempty"`
	Match *Match `json:"match,omitempty"`
	Range *Range `json:"range,omitempty"`
}

// Match matches exact values, any-of lists, or except lists.
type Match struct {
	Value  any      `json:"value,omitempty"`
	Any    []any    `json:"any,omitempty"`
	Except []string `json:"except,omitempty"`
}

// Range matches numeric ranges on payload fields such as timestamp.
type Range struct {
	Lt  *float64 `json:"lt,omitempty"`
	Lte *float64 `json:"lte,omitempty"`
	Gt  *float64 `json:"gt,omitempty"`
	Gte *float64 `json:"gte,omitempty"`
}

// FacetRequest requests facet counts over a payload key.
type FacetRequest struct {
	Key    string  `json:"key"`
	Limit  int     `json:"limit,omitempty"`
	Exact  bool    `json:"exact,omitempty"`
	Filter *Filter `json:"filter,omitempty"`
}

// FacetHit is a single value/count entry returned by Qdrant's facet endpoint.
type FacetHit struct {
	Value any   `json:"value"`
	Count int64 `json:"count"`
}

// ValueString formats Value the way JavaScript String(hit.value ?? ”) does.
func (h FacetHit) ValueString() string {
	switch v := h.Value.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return doc.FormatNumber(v)
	case int:
		return doc.FormatInt(int64(v))
	case int64:
		return doc.FormatInt(v)
	case uint64:
		return doc.FormatUint(v)
	case bool:
		return strconv.FormatBool(v)
	default:
		return ""
	}
}

// FacetResult wraps Qdrant's facet response payload.
type FacetResult struct {
	Hits []FacetHit `json:"hits"`
}

// CountRequest counts points matching an optional filter.
type CountRequest struct {
	Filter *Filter `json:"filter,omitempty"`
	Exact  bool    `json:"exact,omitempty"`
}

// DeleteRequest deletes points by filter or explicit IDs.
type DeleteRequest struct {
	Filter *Filter `json:"filter,omitempty"`
	Points []any   `json:"points,omitempty"`
}

// OrderBy configures ordered scroll results.
type OrderBy struct {
	Key       string `json:"key"`
	Direction string `json:"direction,omitempty"`
}

// ScrollRequest retrieves points from a collection.
type ScrollRequest struct {
	Filter      *Filter  `json:"filter,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	Offset      any      `json:"offset,omitempty"`
	OrderBy     *OrderBy `json:"order_by,omitempty"`
	WithPayload any      `json:"with_payload,omitempty"`
	WithVector  any      `json:"with_vector,omitempty"`
}

// Point represents a Qdrant point with ID, optional vector, and payload.
type Point struct {
	ID      any            `json:"id"`
	Vector  any            `json:"vector,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

// ScrollResult holds points returned by Scroll and any continuation offset.
type ScrollResult struct {
	Points         []Point `json:"points"`
	NextPageOffset any     `json:"next_page_offset,omitempty"`
}

// RetrieveRequest retrieves specific points by ID.
type RetrieveRequest struct {
	IDs         []any `json:"ids"`
	WithPayload any   `json:"with_payload,omitempty"`
	WithVector  any   `json:"with_vector,omitempty"`
}

func collectionPath(collection, suffix string) (string, error) {
	if collection == "" {
		return "", errors.New("Qdrant collection name is required")
	}
	return "/collections/" + url.PathEscape(collection) + suffix, nil
}

// Ping verifies Qdrant reachability by calling GET /collections and returning
// the number of collections.
func (c *Client) Ping(ctx context.Context) (int, error) {
	var res struct {
		Collections []struct {
			Name string `json:"name"`
		} `json:"collections"`
	}
	if err := c.RequestResult(ctx, http.MethodGet, "/collections", nil, &res); err != nil {
		return 0, err
	}
	return len(res.Collections), nil
}

// Facet calls POST /collections/{collection}/facet.
func (c *Client) Facet(ctx context.Context, collection string, req FacetRequest) (FacetResult, error) {
	path, err := collectionPath(collection, "/facet")
	if err != nil {
		return FacetResult{}, err
	}
	var out FacetResult
	if err := c.RequestResult(ctx, http.MethodPost, path, req, &out); err != nil {
		return FacetResult{}, err
	}
	return out, nil
}

// Count calls POST /collections/{collection}/points/count.
func (c *Client) Count(ctx context.Context, collection string, req CountRequest) (int64, error) {
	path, err := collectionPath(collection, "/points/count")
	if err != nil {
		return 0, err
	}
	var out struct {
		Count *int64 `json:"count"`
	}
	if err := c.RequestResult(ctx, http.MethodPost, path, req, &out); err != nil {
		return 0, err
	}
	if out.Count == nil || *out.Count < 0 {
		return 0, errors.New("malformed Qdrant count response")
	}
	return *out.Count, nil
}

// Delete calls POST /collections/{collection}/points/delete?wait=<wait>.
func (c *Client) Delete(ctx context.Context, collection string, req DeleteRequest, wait bool) error {
	path, err := collectionPath(collection, "/points/delete?wait="+strconv.FormatBool(wait))
	if err != nil {
		return err
	}
	return c.RequestResult(ctx, http.MethodPost, path, req, nil)
}

// Scroll calls POST /collections/{collection}/points/scroll.
func (c *Client) Scroll(ctx context.Context, collection string, req ScrollRequest) (ScrollResult, error) {
	path, err := collectionPath(collection, "/points/scroll")
	if err != nil {
		return ScrollResult{}, err
	}
	var out ScrollResult
	if err := c.RequestResult(ctx, http.MethodPost, path, req, &out); err != nil {
		return ScrollResult{}, err
	}
	return out, nil
}

// Retrieve calls POST /collections/{collection}/points.
func (c *Client) Retrieve(ctx context.Context, collection string, req RetrieveRequest) ([]Point, error) {
	path, err := collectionPath(collection, "/points")
	if err != nil {
		return nil, err
	}
	var out []Point
	if err := c.RequestResult(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Upsert calls PUT /collections/{collection}/points?wait=<wait>.
func (c *Client) Upsert(ctx context.Context, collection string, points []Point, wait bool) error {
	path, err := collectionPath(collection, "/points?wait="+strconv.FormatBool(wait))
	if err != nil {
		return err
	}
	return c.RequestResult(ctx, http.MethodPut, path, map[string]any{"points": points}, nil)
}
