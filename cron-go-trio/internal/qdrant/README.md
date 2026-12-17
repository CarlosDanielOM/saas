# Shared Qdrant HTTP client

Import `dimacron/internal/qdrant`. Construct once per worker with `qdrant.New(env)`. No startup I/O.
Reads `QDRANT_HOST`, `QDRANT_PORT`, and `QDRANT_API_KEY` from `env.Vars`, connects over `env.HTTP`
(rejecting redirects), and authenticates with the `api-key` header.

```go
const (
	ChatLogsCollection        = "twitch_chat_logs"
	ChannelMemoriesCollection = "twitch_channel_memories"
)

type Client struct{ ... }
func New(env *core.Env) *Client

type HTTPError struct {
	Status  int
	Message string
}
func (e *HTTPError) Error() string // credential-free: "Qdrant HTTP <status>"

// Request sends an authenticated JSON HTTP request to Qdrant (path starts with "/",
// e.g. "/collections/twitch_channel_memories/points/query/batch"). If out != nil,
// decodes the full JSON response body into out.
func (c *Client) Request(ctx context.Context, method, path string, body, out any) error

// RequestResult calls Request and unwraps Qdrant's standard {"status":"ok","result":...}
// envelope, decoding the "result" field into resultOut when non-nil.
func (c *Client) RequestResult(ctx context.Context, method, path string, body, resultOut any) error

// Ping calls GET /collections and returns the number of collections.
func (c *Client) Ping(ctx context.Context) (int, error)

// Filter and query types matching Qdrant REST JSON.
type Filter struct {
	Must    []Condition `json:"must,omitempty"`
	Should  []Condition `json:"should,omitempty"`
	MustNot []Condition `json:"must_not,omitempty"`
}
type Condition struct {
	Key   string `json:"key,omitempty"`
	Match *Match `json:"match,omitempty"`
	Range *Range `json:"range,omitempty"`
}
type Match struct {
	Value  any      `json:"value,omitempty"`
	Any    []any    `json:"any,omitempty"`
	Except []string `json:"except,omitempty"`
}
type Range struct {
	Lt  *float64 `json:"lt,omitempty"`
	Lte *float64 `json:"lte,omitempty"`
	Gt  *float64 `json:"gt,omitempty"`
	Gte *float64 `json:"gte,omitempty"`
}

type FacetRequest struct {
	Key    string  `json:"key"`
	Limit  int     `json:"limit,omitempty"`
	Exact  bool    `json:"exact,omitempty"`
	Filter *Filter `json:"filter,omitempty"`
}
type FacetHit struct {
	Value any   `json:"value"`
	Count int64 `json:"count"`
}
func (h FacetHit) ValueString() string
type FacetResult struct {
	Hits []FacetHit `json:"hits"`
}

type CountRequest struct {
	Filter *Filter `json:"filter,omitempty"`
	Exact  bool    `json:"exact,omitempty"`
}

type DeleteRequest struct {
	Filter *Filter `json:"filter,omitempty"`
	Points []any   `json:"points,omitempty"`
}

type OrderBy struct {
	Key       string `json:"key"`
	Direction string `json:"direction,omitempty"` // "asc" or "desc"
}
type ScrollRequest struct {
	Filter      *Filter  `json:"filter,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	Offset      any      `json:"offset,omitempty"`
	OrderBy     *OrderBy `json:"order_by,omitempty"`
	WithPayload any      `json:"with_payload,omitempty"`
	WithVector  any      `json:"with_vector,omitempty"`
}
type Point struct {
	ID      any            `json:"id"`
	Vector  any            `json:"vector,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}
type ScrollResult struct {
	Points         []Point `json:"points"`
	NextPageOffset any     `json:"next_page_offset,omitempty"`
}

type RetrieveRequest struct {
	IDs         []any `json:"ids"`
	WithPayload any   `json:"with_payload,omitempty"`
	WithVector  any   `json:"with_vector,omitempty"`
}

// Typed collection operations (wait=true adds ?wait=true).
func (c *Client) Facet(ctx context.Context, collection string, req FacetRequest) (FacetResult, error)
func (c *Client) Count(ctx context.Context, collection string, req CountRequest) (int64, error)
func (c *Client) Delete(ctx context.Context, collection string, req DeleteRequest, wait bool) error
func (c *Client) Scroll(ctx context.Context, collection string, req ScrollRequest) (ScrollResult, error)
func (c *Client) Retrieve(ctx context.Context, collection string, req RetrieveRequest) ([]Point, error)
func (c *Client) Upsert(ctx context.Context, collection string, points []Point, wait bool) error
```

Errors never include `QDRANT_API_KEY`, URLs, or raw response bodies.
