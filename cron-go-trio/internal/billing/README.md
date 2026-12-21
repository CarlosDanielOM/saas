# Shared cron billing

Import `dimacron/internal/billing`. Construct once per worker. No startup I/O.
Methods below use `ctx context.Context`. Maps use the TypeScript JSON names including
`usage.receipt.costUsd` and `usage.receipt.actor`. Use a stable ExternalID for retries.

```go
func New(env *core.Env) *Client
const Free = "free" // also Premium, Pro
const FreeProductID = "fccf0669-adab-447d-89c8-d77d8b83bea5" // also PremiumProductID, ProProductID
const MeterID = "5103e79b-fd74-4ba8-a287-f95574f9addf"
const FreeLimit = 25000 // also PremiumLimit, ProLimit
func CreditLimit(tier string) int
func PlanTier(productID string) string
func PlanCacheVersion(at time.Time, key string) string
func PlanCacheFenceKey(channelID string) string
type User struct {
    CustomerID, PlanTier, ExternalID, PlanEventKey string // ExternalID = Mongo user ID
    PlanUntil, PlanEventAt time.Time
}
func (c *Client) ChatRetentionPlanTier(ctx context.Context, user User, now time.Time) (string,error)
type Credits struct {
    Version int
    Used, Limit, Balance float64
    MeterID, UpdatedAt, Status string
    Available, HasCreditPack bool
}
func (c *Client) GetCredits(ctx context.Context, user User, channelID string, requireVerified bool) (Credits,error)
func (c *Client) RefreshCredits(ctx context.Context, user User, channelID string, requireVerified bool) (Credits,error) // bypass read
func (c *Client) InvalidateCredits(ctx context.Context, channelID string) error // delete snapshot + both flags
func (c *Client) Exhausted(ctx context.Context, channelID string) (bool,error)
func (c *Client) RecordUsage(ctx context.Context, channelID string, credits float64, externalID string) bool
type Grant struct {
    CustomerID, ChannelID, ExternalID, Reason, AdminLogin, Source string
    Credits float64
}
func (c *Client) GrantCredits(ctx context.Context, grant Grant) error
type LLM struct { Model string; PromptTokens, CompletionTokens, TotalTokens int }
type Usage struct {
    CustomerID, ChannelID, ExternalID, Reason, Mode string
    Cost float64 // USD for LLM or fixed Credits, otherwise cents
    Credits *float64 // TTS fixed charge
    Characters *int
    LLM *LLM
    NoCharge bool // keep provider cost and report zero credits
    Discount Discount // logo banner discount; the zero value never discounts
    Usage map[string]any // AiUsageContextInput, including receipt
    OnProjected func()
}
func ApplyDiscount(eligible bool) Discount // billing discounts the credits it computes
func PreappliedDiscount(listCredits float64) Discount // Credits are already discounted: label only
func (c *Client) BrandBannerEligible(ctx context.Context, channelID string) bool // one GET, fails closed
func BrandBannerEligible(ctx context.Context, cache redis.Cmdable, channelID string) bool
func DiscountCanSave(credits float64) bool // false below 10 credits
type Result struct { Queued bool } // true on flush error after durable enqueue
func (c *Client) Ingest(ctx context.Context, usage Usage) (Result,error)
func (c *Client) Flush(ctx context.Context, channelID string) error
func (c *Client) EnqueueReceipt(ctx context.Context, receipt map[string]any) error // already built QueuedAiUsageReceipt
func ProviderReportedCostUSD(usage map[string]any) *float64
func (c *Client) Request(ctx context.Context, method, path string, body, out any) error // /v1/... incl query, JSON, nil body/out OK
func (c *Client) Get(ctx context.Context, path string, out any) error
type HTTPError struct { Status int; Body string }
type Event struct { Name, CustomerID, ExternalID string; Metadata map[string]any }
type Counts struct { Inserted, Duplicates int }
func (c *Client) SendNamed(ctx context.Context, events []Event) (Counts,error) // excludes ai_usage and credits
```

Credit snapshots use schema 3, 300s TTL, and the lexicographic
`__polar_plan_version` fence. A debit extends snapshot and SHA-256 entry marker
TTLs to 31 days. Flags persist until cleared. Check Available and Status even on
nil error. Grants send negative credits and leave invalidation to the caller.

When a credit read deadline expires during Polar's state request, the client
allows up to one second for read-only fence and exhaustion checks. Explicit
shutdown or lease cancellation aborts the read. A new or unreadable fence
returns an unavailable zero balance. Without a fence, either exhaustion flag
means exhausted. Otherwise the unavailable balance is the plan estimate.

Mode defaults to batch. Cache queues without flushing. Both project the debit and
receipt after durable append. Immediate projects only after Polar confirms.
On flush failure retry Flush for a queued event. Ingest and GrantCredits already
enqueue receipts. Provider cost is stored as USD in cost and cents in _cost.amount.

The logo banner discount (`dimabot/LOGO_BANNER_DISCOUNT.md`) is ceil(credits * 9 / 10)
and applies only when it saves a credit. Read eligibility when the work happens, store it
with a charge that is sent later, and pass list prices with ApplyDiscount. Never change
_cost, LLM cost or voice cost; the fixed-price branch's cost follows the credits. Both
languages run `dimabot/src/utils/brand_banner_discount.vectors.json`.

The TypeScript lock-busy path also applies to pending speech. When the channel
lock stays busy, Ingest appends and projects the event and returns success.
The TTS worker then removes the pending row. If the current sender already read
the queue, the new entry waits for the next channel flush, potentially
indefinitely on a quiet channel. Preserve the original speech entry ID so the
local marker prevents a second debit. A confirmed flush trims only its original
prefix while it still owns the token, even during shutdown. Legacy events
without external IDs cannot be deduplicated if the token expires before trim.

Domain projection helpers use JSON field names. Convert BSON maps into maps with
string keys, and pass nil subscriptions only when absent (different from empty).

```go
const CacheTTLSeconds = 300
const CacheVersion = 3
const PlanVersionField = "__polar_plan_version"
func CreditPackBillingContextCacheKey(customerID string) string
func IncludesPlanCredits(subscriptions []map[string]any) bool
func BuildCredits(meter map[string]any, tier string, at time.Time) Credits // includesPlanCredits on meter
```
