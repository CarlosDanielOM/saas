# internal/twitch

Native Go port of dimabot's shared Twitch layer at `bb6f4075`:
`src/classes/twitch_streamers.class.ts`, `src/utils/tokens.ts`, `header.ts`,
`crypto.ts`, `plan_cache_fence.ts` (account fences), `twitch_helix_retry.ts`,
`oauth_debug_cache.ts`, `functions/chats/send_message.chat.ts` (HTTP part) and
`functions/channels/remove_{vip,moderator}.channel.ts`.
Feature packages and jobs import it; it imports only `internal/core`.

## API reference

```go
import "dimacron/internal/twitch"

c := twitch.New(env)              // env *core.Env; no I/O until a method runs
c = c.WithCaller("timer")         // label for token diagnostics (default: CRON_WORKER_NAME or "unknown")
```

Settings come from `env.Vars`: `CLIENT_ID`, `CLIENT_SECRET`, `SECRET_KEY`
(AES-256-CTR key, space-padded to 32 characters like `padEnd(32)`).
Cache is `env.Redis.Client`, users are `env.Mongo.Database(...).Collection("users")`,
HTTP is `env.HTTP`, time and sleeps are `env.Clock`.

### Constants and secrets

```go
twitch.BotAccountID = "698614112"; twitch.BotLogin = "domdimabot"
twitch.HelixBaseURL = "https://api.twitch.tv/helix"; twitch.OAuthBaseURL = "https://id.twitch.tv/oauth2"
type Secret string        // %v, %s, %q, JSON and slog print "[redacted]"; s.Reveal() gives the value
func (Secret) Fingerprint() string // "sha256:<12 hex>", safe for logs
```

### Accounts (cache `accounts:twitch:<id>:data`, plan fences)

```go
type Account struct {
    ID, Name, Email, PlanTier, PlanTierUntil, PolarCustomerID string
    AccessToken, RefreshToken Secret
    ExpiresAt string // unix seconds as text, "" when unknown
    Actived, ChatEnabled, HasPermissions, UpToDatePermissions bool
}
func (c *Client) Account(ctx, id string) (*Account, error)       // nil, nil = no such Twitch account; hydrates from Mongo when missing or fenced
func (c *Client) Accounts(ctx) ([]Account, error)                // getTwitchAccountsFromCache (twitch:accounts list, fenced, rebuilt by SCAN)
func (c *Client) StreamerIDs(ctx) ([]string, error)              // SMEMBERS streamers:by:id
func (c *Client) SyncAccountsFromDB(ctx) ([]string, error)       // getTwitchAccountsFromDB / updateTwitchAccountsInCache; returns accepted IDs
func PlanCacheFenceKey(id string) string                         // twitch:<id>:ai:credits:plan-version
func PlanCacheVersion(at *time.Time, key string) string          // "%013d:<key>" or ""
const PlanCacheVersionField = "__polar_plan_version"
```

### Tokens and credentials

```go
func (c *Client) AccessToken(ctx, userID string, rejected Secret) (Secret, error) // getAccountTokenById: 300 s skew, refresh lock, rotation
func (c *Client) AppToken(ctx) (Secret, error)   // app:twitch:token, client_credentials on miss
func (c *Client) BotToken(ctx) (Secret, error)   // bot account token, mirrored to app:twitch:bot
type Role string // RoleApp "app", RoleBot "bot", RoleStreamer "streamer"
type Credential struct { Role Role; UserID, ClientID string; Token Secret }
func (Credential) Header() http.Header // Client-Id, Authorization: Bearer, Content-Type: application/json
func (c *Client) AppCredential(ctx) (Credential, error)
func (c *Client) BotCredential(ctx) (Credential, error)
func (c *Client) ModeratorCredential(ctx, channelID, moderatorID string) (Credential, error) // always the bot (moderator_id = BotAccountID)
func (c *Client) StreamerCredential(ctx, channelID string, rejected Secret) (Credential, error)
func (c *Client) EncryptToken(Secret) (EncryptedToken, error); func (c *Client) DecryptToken(EncryptedToken) (Secret, error)
var ErrTokenUnavailable  // errors.Is for every token/credential failure
type TokenError struct { UserID, Reason, Kind string; Status int; Message string; Err error } // Reason e.g. refresh_token_not_found, refresh_failed, refresh_lock_unavailable, exception
type AuthError struct { Role Role; UserID, Message string; Err error } // Message = dimabot's user-facing text
```

### Helix

```go
type Request struct {
    Method, Path string        // Path relative to /helix, e.g. "channels/followers"; Method defaults to GET
    Query url.Values; RawQuery string
    JSON any; Body []byte      // JSON is encoded without HTML escaping
    Worker, Operation string; Context core.Fields   // diagnostics only
    RetryDelays []time.Duration // 401 retries; nil/empty = 1s, 3s, 5s
    UnauthorizedStatus int     // status when no credential (default 403)
    Timeout time.Duration      // per attempt; 0 = none
}
type Response struct { Status int; Header http.Header; Body []byte } // body capped at 16 MiB
func (*Response) OK() bool; func (*Response) Decode(v any) error; func (*Response) Problem() (Problem, error)
type Problem struct { Error string; Status int; Message string }

func (c *Client) Helix(ctx, cred Credential, req Request) (*Response, error)          // one attempt, any status returned
func (c *Client) HelixApp(ctx, req Request) (*Response, error)                       // executeHelixAppRequestWith401Retry
func (c *Client) HelixBot(ctx, req Request) (*Response, error)                       // executeHelixBotRequestWith401Retry
func (c *Client) HelixStreamer(ctx, channelID string, req Request) (*Response, error) // executeHelixStreamerRequestWith401Retry
type HelixError struct { Role Role; ChannelID string; Status int; Message string; RefreshUnavailable bool; Response *Response; Err error }
var ErrRefreshUnavailable // errors.Is when a streamer 401 could not get a new token (Status 503, Response set)
```

Non-2xx responses are not errors: check `resp.OK()` and `resp.Problem()`.
Missing credentials and app-token failures return `*HelixError` (403 or
`UnauthorizedStatus`; app: 500 "Failed to get Twitch app token"). Transport
errors and context cancellation return the wrapped error.

### Chat and roles

```go
func (c *Client) SendChatMessage(ctx, channelID, message, replyToMessageID string) ChatResult
type ChatResult struct {
    Error bool; Message string; Status int; Type, Reason string
    Outcome ChatOutcome // sent, held, rejected, no_token, exception, empty
    MessageID, TwitchMessage, Text string; Data json.RawMessage; Duration time.Duration
}
func (c *Client) RemoveChannelVIP(ctx, channelID, userID string) RoleResult
func (c *Client) RemoveChannelModerator(ctx, channelID, userID string) RoleResult // also updates twitch:<id>:moderators caches
type RoleResult struct { Error bool; Message string; Status int; Type string }
```

`SendChatMessage` sends plain text as the bot with the app token
(`for_source_only: true`). AST parsing (`parseSpecialCommands`,
`deliverAstMessage`) and the activity row (`recordBotMessage`) stay with the
caller: `Outcome`, `MessageID`, `TwitchMessage`, `Status` and `Duration` carry
everything the activity row needs. `Outcome == ChatEmpty` means the text was
blank (JavaScript whitespace) and nothing was sent.

## Diagnostics

Logs go to `env.Log` (console) and, like dimabot's logger, to Valkey
`logger:twitch:<channelId|global>:<level>:<ms>-<rand>` (7 days). OAuth
failures go to `oauth:failures:api:<ms>` and `oauth:failures:token_refresh:<ms>`
(1 day). Access tokens, refresh tokens and the client secret never reach a log
or failure record: Authorization headers become `Bearer <token_length:N>` and
refresh tokens are recorded as `Secret.Fingerprint()`.

## Differences from the TypeScript, on purpose

- `refreshTokenPrefix` in `oauth:failures:token_refresh:*` holds the token's
  SHA-256 fingerprint instead of its first 8 characters.
- The refresh lock is released with an atomic compare-and-delete script
  instead of GET then DEL.
- OAuth token requests time out after 15 s (TypeScript: no timeout).
- Removing a moderator from a cached list whose `ids` lacks the user no longer
  drops the list's last ID (`splice(-1, 1)` in TypeScript).
- `getTwitchAccountsFromCache` rebuilds with `SCAN` instead of `KEYS`.
- `caller` comes from `WithCaller`/`CRON_WORKER_NAME` plus the Helix
  operation, not from a JavaScript stack trace. `recordLog` telemetry is
  left to `core.Log`.

Lengths and previews count Unicode code points of UTF-8 text, never UTF-16
units.
