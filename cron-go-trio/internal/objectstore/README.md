# dimacron/internal/objectstore

Use a single client per process. New reads configuration only. All methods use the injected core HTTP transport and clock. Keys are raw UTF-8 strings. PublicURL appends the original key verbatim, as in the TypeScript helper. Requests use SigV4 and path-style buckets for S3_ENDPOINT_URL, otherwise the regional endpoint. All uploads set public-read.

```go
func New(env *core.Env) *Client
func UniqueKeys(keys []string) []string
func (c *Client) PublicURL(key string) string
func (c *Client) UploadPreview(ctx context.Context, key, path string) (url string, err error)
func (c *Client) UploadTrigger(ctx context.Context, key, mimeType string, body []byte) (url string, err error)
func (c *Client) UploadFile(ctx context.Context, key, path, mimeType, cacheControl string) error
func (c *Client) UploadVariant(ctx context.Context, key, path, mimeType string, size int64, timeout time.Duration) error
func (c *Client) Download(ctx context.Context, key, destination string, maxBytes int64, timeout time.Duration) error
var ErrTooLarge error // use errors.Is
func (c *Client) Delete(ctx context.Context, key string) error
func (c *Client) DeleteKeys(ctx context.Context, keys []string) []string
func (c *Client) DeleteObjects(ctx context.Context, keys []string) error
```

UploadPreview sets video/mp4 and private, max-age=86400. VOD callers construct keys and validate scope for the entire collection before calling DeleteObjects. DeleteObjects sends quiet XML batches of up to 1000 unique nonempty keys, stopping at the first request or per-object error. DeleteKeys performs bounded concurrent individual deletes and returns failed nonempty unique keys in input order. For trigger deletion use Delete or DeleteKeys. Callers supply any operation deadline via context. Download and UploadVariant also enforce the supplied timeout.
