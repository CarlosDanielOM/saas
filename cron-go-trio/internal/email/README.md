# Shared Resend email client and templates

Import `dimacron/internal/email`. Construct once per worker with `email.New(env)`. No startup I/O.
All methods take `ctx context.Context`, respect `env.Clock`, use `env.HTTP` (rejecting redirects),
and read credentials/URLs from `env.Vars` (`RESEND_API_KEY`, `EMAIL_FROM`, `EMAIL_AUTH_BASE_URL`,
`EMAIL_AUTH_JWT_SECRET`, `DASHBOARD_URL`, `ACTIVATION_URL`, optional `RESEND_API_BASE_URL`).

```go
const (
	DefaultFrom             = "DomDimaBot <noreply@notifications.domdimabot.com>"
	DefaultActivationURL    = "https://domdimabot.com/login"
	DefaultDashboardURL     = "https://domdimabot.com"
	DefaultEmailAuthBaseURL = "https://api.domdimabot.com/email/auth"
	DefaultAPIBaseURL       = "https://api.resend.com"
)

var (
	ErrNotConfigured = errors.New("email service not configured")
	ErrNoRecipient   = errors.New("no recipient email provided")
	ErrInvalidToken  = errors.New("invalid activation token")
)

type Client struct{ ... }
func New(env *core.Env) *Client

func (c *Client) From() string
func (c *Client) DashboardURL() string
func (c *Client) EmailAuthBaseURL() string
func (c *Client) ActivationURL() string

// Message matches TypeScript's RenderedEmailPayload for Mongo persistence
// (e.g. VOD clip recommendation notificationPayload) plus an optional
// Resend Idempotency-Key header (not persisted in BSON/JSON).
type Message struct {
	From           string   `json:"from" bson:"from"`
	To             []string `json:"to" bson:"to"`
	Subject        string   `json:"subject" bson:"subject"`
	HTML           string   `json:"html" bson:"html"`
	Text           string   `json:"text" bson:"text"`
	IdempotencyKey string   `json:"-" bson:"-"`
}

type SendResult struct {
	ID string `json:"id"`
}

type HTTPError struct {
	Status  int
	Name    string
	Message string
}
func (e *HTTPError) Error() string // credential-free: "Resend HTTP <status>" or with safe name

// Send delivers msg via Resend POST /emails. Defaults From to c.From() when empty.
// Sends Idempotency-Key header when msg.IdempotencyKey is non-empty.
// Fails closed with ErrNotConfigured when RESEND_API_KEY is unset.
func (c *Client) Send(ctx context.Context, msg Message) (SendResult, error)

// SendRendered delivers a persisted RenderedEmailPayload with an explicit
// IdempotencyKey (overrides payload.IdempotencyKey when non-empty).
// Preserves persisted payload.From, HTML, Text, Subject, and To verbatim.
func (c *Client) SendRendered(ctx context.Context, payload Message, idempotencyKey string) (SendResult, error)

// Language and theme helpers (unknown languages fall back to "en"; default theme "dark").
func ResolveLanguage(language string) string

// Activation JWT (HS256, 1h expiry, matches email-activation-token.ts).
type ActivationTokenClaims struct {
	UserID string
	Login  string
}
func SignActivationToken(env *core.Env, userID, twitchLogin string, now time.Time) (string, error)
func VerifyActivationToken(env *core.Env, token string, now time.Time) (ActivationTokenClaims, error)

// One-number localized HTML + plain-text email templates.
type ActivationReminderParams struct {
	StreamerName   string
	ActivationLink string
	Language       string
	Theme          string // "dark" (default) or "light"
}
func ActivationReminderSubject(language string) string
func RenderActivationReminder(from, to string, params ActivationReminderParams) Message

type VodClipAnalysisFinishedParams struct {
	StreamerName  string
	ApprovedCount int
	DashboardURL  string
	Language      string
	Theme         string
}
func VodClipAnalysisFinishedSubject(language string) string
func RenderVodClipAnalysisFinished(from, to string, params VodClipAnalysisFinishedParams) Message

type StreamSummaryStats struct {
	AverageViewers float64
	PeakViewers    float64
	Follows        float64
	Subs           float64
	Bits           float64
	Donations      float64
}
type StreamSummaryParams struct {
	StreamerName    string
	StreamDate      string
	StreamDuration  float64 // minutes
	Headline        string
	RecapSnippet    string
	Highlights      []string
	Stats           StreamSummaryStats
	Viewers         []float64 // draws the viewer chart when present
	MemoryCount     int
	FullSummaryLink string
	DashboardLink   string
	Language        string
	Theme           string
}
func StreamSummarySubject(streamDate, language string) string
func RenderStreamSummary(from, to string, params StreamSummaryParams) Message
```

All templates render native UTF-8 table-based HTML with inline styles (no flexbox),
properly HTML-escaped dynamic text, brand assets at `https://domdimabot.com/assets/brand/`,
and matching plain-text bodies.

## Billing emails

`billing_templates.go` renders the renewal reminder, plan payment, free start, trial, failed payment, credit pack and gift
emails from one `BillingParams`. The [billing-emails worker](../jobs/billingemails) is their only sender. `Message.Attachments`
carries the invoice PDF. To look at every email in a browser, write them as files:
`EMAIL_SAMPLES_DIR=<dir> go test ./internal/email`.

The design (dark card, one giant number) also lives in `dimabot/src/utils/email/templates/components/email-layout.tsx`
for the activation reminder sent from the admin site and the TypeScript rollback workers. Change both together.

## Welcome email

`welcome_template.go` is the only copy. The API adds a row to `billing_emails` when a streamer activates the bot
(`dimabot/src/utils/email/welcome_email.ts`) and the billing-emails worker sends it, before it asks Polar for anything.

Rolling back: `api` first, wait until no `{kind: "welcome", status: "pending"}` row is left, then `cron`. A worker from before
this kind existed marks such a row as failed for good, and that streamer never gets the email.
