# dima-cron Go interface contract

Scope: replace the entire `dima-cron` workers container with native Go workers and a Go supervisor. No Node/TS runtime, wrapper, stub port, new persistence, migrations, or live deployment. Go behavior must match the existing TS worker sources and their imported helpers.

## Module and layout

`go.mod` at repository root of the Go module: `module dimacron`, `go 1.25`. Imports are limited to stdlib (`context`, `time`, `net/http`, `encoding/json`, `log/slog`, …), `go.mongodb.org/mongo-driver/v2/mongo` (with `/bson`, `/mongo/options`), and `github.com/redis/go-redis/v9`. Qdrant, OpenRouter, email, Twitch, Polar and growth use these plus stdlib HTTP. No provider SDK, ORM, cron library or test framework.

One binary: `cmd/cron/main.go`. It is supervisor normally and re-executes itself (`os.Executable()`) as a child with `--worker=<registry-name>`; the child validates `CRON_SUPERVISOR=true` and dispatches through `registry`.

Files, one concern each:
- `internal/platform/env.go`, `clients.go`, `log.go`, `metrics.go`, `loop.go`, `keys.go`, `http.go`, `integrations.go`
- `internal/adapters/mongo/{client,spans}.go`, `redis/{client,locks}.go`, `http/{client,trace}.go`, `log/logger.go`, `metrics/telemetry.go`
- `internal/integrations/twitch/{client,auth,helix}.go`, `polar/{client,usage,queue,plans}.go`, `growth/{config,ids,producer,outbox,delivery,commercial,health}.go`
- `internal/supervisor/{config,launch,supervisor}.go`, `internal/registry/registry.go`, `cmd/cron/main.go`
- `internal/jobs/<name-without-hyphens>/{worker,config,service,store}.go` and tests. Every job package exports `func Run(ctx context.Context, env *platform.Env) error`; `worker.go` contains only that function and the `platform.Spec`; `config.go` parses settings; `service.go` holds bounded decisions over local interfaces; `store.go` is the thin adapter to platform clients/integrations. Tests use those local interfaces.

## Registry and supervisor

`registry.Worker{Name, Prefix, EnabledEnv string; Run func(context.Context, *platform.Env) error}`; `Prefix` is the TS metric prefix (hyphens→underscores, e.g. `roulette_completion`). Exact order/names:

`dashboard-activity`, `raid-analytics`, `stream-activity`, `goals`, `duel`, `widgets`, `credit-gifts`, `semantic-moderation`, `roulette-actions`, `roulette-completion`, `follow-defense-baseline`, `raid-sessions`, `follow-defense-actions`, `follow-defense`, `follow-ledger`, `stream-analytics`, `domain-events`, `eventsub-reconciliation`, `free-credit-reset`, `ai-usage-receipts`, `ai-usage-backfill`, `tts-usage`, `stream-memory`, `temporary-roles`, `timer`, `activation-reminder`, `vod-clip-recommender`, `chat-log-retention`, `media-optimize`, `growth-commercial`, `growth-delivery`.

Job package names are those names with hyphens removed. `EnabledEnv` matches TS exactly and disables only when its value is exactly `"false"` (`eventsub-reconciliation`, `free-credit-reset`, `ai-usage-receipts`, `ai-usage-backfill`, `chat-log-retention`, `media-optimize`, `growth-commercial`, `growth-delivery`).

Supervisor flags are `--once` and `--dry-run` (passed to children). Child env is the parent env plus `CRON_SUPERVISOR=true`, `CRON_WORKER_NAME=<name>`, minus growth keys exactly as TS: delete `GROWTH_BUSINESS_KEY` unless `growth-commercial`; for `growth-delivery` delete `GROWTH_HMAC_KEY`; otherwise delete `GROWTH_INGEST_KEY` and, unless `growth-commercial`, delete `GROWTH_URL`. Stdio is inherited. Restart only the exited child after `CRON_WORKER_RESTART_DELAY_MS` (default 5000 ms, minimum 1000 ms, finite-number fallback 5000 ms); no restart in `--once` or while stopping. Emit `worker/<prefix>.errors` and `.restarts` metrics and logs under `cron_supervisor`. On SIGINT/SIGTERM stop scheduling, send children SIGTERM, wait 25 s (`SHUTDOWN_MS=25000`), then SIGKILL; do not restart. `--once` waits for all children and returns nonzero if any failed; an interrupted once run is failure. `--dry-run` connects to nothing and only prints each spec's dry-run description.

## Platform API

```go
package platform // dimacron/internal/platform

type Env struct {
    Name, Prefix string
    Args []string // forwarded flags, e.g. --once, --dry-run
    Vars Vars; Log Logger; Metrics Metrics; Clock Clock
    Mongo Mongo; Cache Cache; HTTP Doer
    Twitch Twitch; Polar Polar; Growth Growth
}
type Vars interface { Get(string) string; Lookup(string) (string, bool) }
type Clock interface {
    Now() time.Time
    After(time.Duration) <-chan time.Time
    Sleep(context.Context, time.Duration) error
}
func (e *Env) Int(key string, def, min, max int64) (int64, error)
func (e *Env) Duration(key string, def, min, max time.Duration) (time.Duration, error)

type Mongo interface { Database(ctx context.Context, caller string) (*mongo.Database, error) }
type Cache interface { Client(ctx context.Context, caller string) (redis.UniversalClient, error) }
type Doer interface { Do(*http.Request) (*http.Response, error) }
```

Mongo uses `MONGO_URI`; cache uses historical `DRAGONFLY_HOST/PORT/USERNAME/PASSWORD` (port default 6379, no hand-built URL, `default` ACL user when only password, validate bare host). Connections are lazy, process-wide, closed by the process entry; a failed attempt is forgotten. Keep the configured caller name in connection logs. `Cache.Client` uses go-redis. Spans/metrics cover `database`, `cache`, `cache_lookup` and provider-labelled `http_client` as TS does.

Logger: `Log(ctx, level, worker, message string, fields map[string]any, opt LogOptions) error`; `LogOptions{Destination "cache"|"console"|"both"; Platform, ChannelID string}`, defaults `both`/`twitch`. Preserve console JSON/structured fields and cache keys `logger:<platform>:<channelId>:<level>:<logId>` with 7-day TTL. Never log bodies, query strings, headers, credentials, secrets or unbounded user text.

Metrics: `Observe(kind, name string, value float64, outcome, channel string)`; `Batch(prefix, metric string, events int, d time.Duration, ok bool, phases map[string]float64)`; `Health(prefix string, values map[string]any, lastSuccessAge *time.Duration)`; `Close(ctx) error`. Batch emits `worker/<prefix>.<metric>` and `queue_run/<prefix>.project_batch` with outcome `error|ok|idle`; health emits `health_query`, `health_errors`, numeric/boolean fields and `last_success_age_ms`. Telemetry is bounded metadata, flushed as the version-1 envelope through the existing Redis LPUSH/LTRIM/EXPIRE script to `observability:v1:inbox` (overflow counter likewise); disabled without cache host or `OBSERVABILITY_DISABLED=true`. Runtime gauges stay under the worker process name. Close/drain is bounded.

Run loop (jobs must use it):

```go
type Outcome struct { Events int; Failed bool }
type Runtime struct {
    Pass func(ctx context.Context) (Outcome, error)
    Delay func(Outcome, error) time.Duration
    Health func(ctx context.Context) (map[string]any, error)
}
type Spec struct {
    Name, Prefix, BatchMetric, DryRun string
    OnFailure Failure // Exit | Retry
    Watchdog time.Duration
    Setup func(ctx context.Context, env *Env) (*Runtime, error)
}
func Run(ctx context.Context, env *Env, spec Spec) error
func IdleBackoff() func(worked bool) time.Duration
func BurstBackoff(burst int) func(*Outcome) time.Duration
```

`Run` handles `--dry-run` before Setup; honors `--once`; runs Health before a pass at most every 30 s with a 2 s timeout (failure never fails a pass or invents backlog); bounds Setup/pass by `Watchdog`, logs the stall, cancels work, allows at most 4 s flush then exits failure (process exit on return). Failed Setup exits nonzero. On failure, `Exit` stops the job (supervisor restarts), `Retry` logs and continues. In `--once`, exit success only when the pass succeeded. Successful `Events>0` updates last-success; phases may accompany failures when the job error carries them. Delay `0` yields once without sleeping (`runtime.Gosched`), never sleep while work is ready. Signals cancel waits and between-item loops so an in-flight pass can stop cleanly; do not discard committed work. On graceful cancellation return nil (except interrupted `--once`, which fails). Flush telemetry before return; command entry exits with the returned code. `IdleBackoff` is 1,2,4,5 s (worked resets and returns 0). `BurstBackoff` resets on nil/failed, waits 1 s on failure, returns idle delay on zero events, otherwise 0 except 1 s after each `burst`.

Keys: preserve every TS Redis/Valkey literal, queue/list name, TTL and Lua semantic; no `KEYS` (use SCAN). `adapters/redis` exports `AcquireLease(ctx context.Context, c redis.UniversalClient, key, token string, ttl time.Duration) (bool, error)`, `RenewLease(ctx context.Context, c redis.UniversalClient, key, token string, ttl time.Duration) (bool, error)` and `ReleaseLease(ctx context.Context, c redis.UniversalClient, key, token string) error`; they use owner tokens, `SET NX PX`, token-compare renewal/delete Lua, and require positive TTL. Jobs own their exact key templates/TTLs; shared key code must not rename them.

HTTP: `adapters/http` named package `httpx` exports `func NewClient(timeout time.Duration) *httpx.Client` (implements `Doer`). It wraps stdlib `http.Client` (timeout per caller), records provider-labelled spans, forwards internal `traceparent` plus HMAC-SHA256 `x-observability-signature` using `SECRET_KEY` as TS, and bounds response bodies. Jobs set explicit timeouts, decode JSON with unknown-field tolerance where TS does, never follow cross-origin redirects with credentials, and honor provider 429/Retry-After semantics where existing code does.

## Shared integrations

```go
type TwitchAuth struct { Kind string; ChannelID, RejectedAccessToken string } // Kind: app|bot|streamer|moderator
type HelixResponse struct { Status int; Header http.Header; Body []byte }
type Twitch interface {
    Helix(ctx context.Context, auth TwitchAuth, method, path string, query url.Values, body any) (HelixResponse, error)
}
```

Twitch owns `CLIENT_ID`, app/bot/streamer token lookup, refresh/cache behavior, Helix headers and timeouts. `moderator` always uses the bot token and bot account ID `698614112`; never a chatter/streamer ID. Non-2xx responses return as responses for caller policy. Never log tokens.

Polar is the sole owner of `ai_usage` metadata and durable event queue semantics. Types: `AIUsage{CustomerID, ChannelID, EntryID, Reason string; ProviderCostUSD *float64; Credits int64; LLM *LLMUsage; Characters *int64; Usage map[string]any}`, `Delivery{Recorded, Queued bool; Message string}`. `Polar` exposes `SendAIUsage(ctx, AIUsage) (Delivery, error)`, `FlushAIUsage(ctx, channelID) (Delivery, error)`, `RetentionTier(ctx, channelID) (string, error)` (`free|premium|pro` from active subscriptions). Preserve: `cost` is provider USD, `_cost.amount` is the same in cents, `credits` is what the streamer pays (fixed-per-character TTS never follows provider price), idempotent per entry, ingest locks, typed queue, immutable events. `tts-usage` keeps the pending row until Polar recorded it, OpenRouter lookup via stdlib HTTP wait 30 s then 20 s, 15-minute list-price fallback, 25-row lease/2-minute claim, 5 s pacing and 60 s delivery retry.

Growth owns `GROWTH_URL` validation (`http://dima-growth:3212` where TS requires it), role-key exclusivity, HMAC IDs, event serialization, `growth_outbox`/`growth_product_outbox`, `growth_health`, heartbeat, delivery, and read-only commercial projection. Preserve role-specific env stripping, first-run cutoff, batch limits, retries/backoff, halt behavior, no billing writes/provider calls in commercial, and health fields. Interfaces: `Heartbeat(ctx) error`; `DrainRuntime(ctx) (GrowthDrain, error)`; `SyncCommercial(ctx, startedAt time.Time, budget time.Duration) (GrowthCommercial, error)`; `DeliveryHealth(ctx)`/`CommercialHealth(ctx) (map[string]any, error)`. Types carry sent/deduplicated/rejected/retried/exhausted/halted/failed and commercial more/consecutive-failures counters matching TS.

## Per-worker preservation and tests

Each job's contract is its `.worker.ts` file plus every helper it imports. Copy exact collection/field/update/index assumptions, document shapes, Redis keys/TTLs/queues/dead-letter/dedupe keys, domain-event topics/schema versions/consumer names, JSON/wire/timestamp formats, external provider paths, config names/defaults/clamps, batch sizes, lock leases/recovery, schedules (UTC), on-failure, watchdog, dry-run text and health keys. No new collections, migrations or renames. Preserve special mechanisms: per-consumer durable execution and wakeups for `domain-events`; durable cron-job claims/heartbeats/reconciliation for VOD clips and stream memory; Qdrant/polar retention daily 00:00 UTC and run-attempt limits; EventSub reconciliation circuit breaker; free-credit reset/idempotency; AI usage receipts/backfill queues; media host-pressure checks; timer Redis key contracts and delivery/growth recording; activation email signing; follow defense/ledger/session leases; roulette/goal/widget/duel durable deadlines. Only Go code implements them.

Tests: `go test ./...` must pass without external calls—no Mongo, Redis/Valkey, Twitch, Polar, Qdrant, OpenRouter, email, growth or other network service, no production data/secrets, no real sleeps. Inject fake `Vars`, `Clock`, `Log`, `Metrics`, local store interfaces and integration interfaces; use `httptest`/stub `Doer` only as an in-process transport. Supervisor tests inject a fake spawner/signaler and fake clock for flags, env filtering, enabled gates, once/shutdown/restart fencing. Loop tests cover dry-run isolation, success/failure/once, backoff, health timeout, watchdog and cancellation. Integration/adapters are tested through their interfaces and pure helpers, never live dependencies. Builds and deployment are out of scope for this contract.
