package platform

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// TwitchAuth selects the credential a Helix call uses. Kind is one of app,
// bot, streamer or moderator. ChannelID/RejectedAccessToken are only read for
// streamer authentication.
type TwitchAuth struct {
	Kind                string
	ChannelID           string
	RejectedAccessToken string
}

// Twitch credential kinds.
const (
	TwitchAuthApp       = "app"
	TwitchAuthBot       = "bot"
	TwitchAuthStreamer  = "streamer"
	TwitchAuthModerator = "moderator"
)

// HelixResponse is a complete Helix response. Non-2xx responses are returned
// as responses so the caller can apply its own retry and failure policy.
type HelixResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Twitch owns CLIENT_ID, app/bot/streamer token lookup and refresh, Helix
// headers and timeouts. A moderator call always uses the bot credential.
type Twitch interface {
	Helix(ctx context.Context, auth TwitchAuth, method, path string, query url.Values, body any) (HelixResponse, error)
}

// LLMUsage is the LLM usage metadata carried by an ai_usage event: the
// provider-qualified model name and token counts reported by the provider.
type LLMUsage struct {
	Model            string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}

// AIUsage is one ai_usage event request. ProviderCostUSD is the real provider
// charge in USD (stored as cost and as _cost.amount in cents); Credits is what
// the streamer pays. FixedPriceCents, when non-nil for a fixed-price charge
// without ProviderCostUSD or LLM, is the exact price in cents before rounding:
// Polar derives cost USD and ceil(price*1000) credits from it (matching the TS
// generic branch), while Credits remains the fallback for integer pricing.
// Mode is "immediate", "cache" or "batch" (empty defaults to "batch").
// ChargeCredits nil defaults to true; false records the cost with zero credits
// and no local debit. Characters and Usage are optional TTS/receipt metadata.
type AIUsage struct {
	CustomerID      string
	ChannelID       string
	EntryID         string
	Reason          string
	ProviderCostUSD *float64
	Credits         int64
	FixedPriceCents *float64
	LLM             *LLMUsage
	Characters      *int64
	Usage           map[string]any
	Mode            string
	ChargeCredits   *bool
}

// Delivery reports the durable outcome of a Polar AI usage operation.
// Recorded means Polar has the event; Queued means the event waits in the
// channel's durable queue and a later FlushAIUsage/retry will send it.
type Delivery struct {
	Recorded bool
	Queued   bool
	Message  string
}

// Polar is the sole owner of ai_usage event metadata, local projection and the
// durable event queue.
type Polar interface {
	SendAIUsage(ctx context.Context, usage AIUsage) (Delivery, error)
	FlushAIUsage(ctx context.Context, channelID string) (Delivery, error)
	RetentionTier(ctx context.Context, channelID string) (string, error)
}

// GrowthDrain is the bounded result of one runtime outbox delivery pass.
type GrowthDrain struct {
	Claimed      int
	Sent         int
	Deduplicated int
	Rejected     int
	Retried      int
	Exhausted    int
	Deferred     int
	Requests     int
	Halted       bool
	Failed       bool
}

// GrowthCommercial is the bounded result of one commercial projection pass.
type GrowthCommercial struct {
	Sent                int
	Deduplicated        int
	Rejected            int
	Retried             int
	Exhausted           int
	Halted              bool
	Failed              bool
	More                bool
	ConsecutiveFailures int
}

// Growth exposes the private growth engine's bounded operations. Heartbeat
// persists producer delivery health counters at most once per minute;
// DeliveryHealth and CommercialHealth return read-only health maps.
type Growth interface {
	Heartbeat(ctx context.Context) error
	DrainRuntime(ctx context.Context) (GrowthDrain, error)
	SyncCommercial(ctx context.Context, startedAt time.Time, budget time.Duration) (GrowthCommercial, error)
	DeliveryHealth(ctx context.Context) (map[string]any, error)
	CommercialHealth(ctx context.Context) (map[string]any, error)
}
