# Domain Events Worker Sub-contract (`dimacron` Go port)

## 1. Scope, precedence, ownership

Native Go 1.25 port of baseline commit `bb6f4075`: `dimabot/src/workers/domain_events.worker.ts`, `src/domain_events/`, `src/utils/domain_event_{consumer,execution,wakeups}.ts`, and the 15 consumers in `domain_event_consumers.ts`. `CONTRACT.md` is authoritative; flag any conflict. No Node, JS bridge, or stubs. Preserve collection/field names, JSON/env shapes, retry rules, leases, filters, and log fields. Go strings are native UTF-8; never emulate JS UTF-16. Count all JSON/key size limits in UTF-8 bytes (reject invalid UTF-8), choose bytes/runes deliberately, and test multibyte input.

Ownership (one owner per file; never edit another owner's files):

- **Runner/core owner:** `internal/jobs/domainevents/**`, per CONTRACT (`worker.go`: only `Run(ctx, *platform.Env)` + `platform.Spec`; `config.go`: `env.Int`/`env.Duration`; `service.go`: bounded decisions/local interfaces; `store.go`: platform adapter; other files: dispatcher, lease/retry, wakeups, consumer supervisor, wiring, tests/testdata). Also owns shared `internal/domain/core_*.go`: `types.go`, `contracts.go`, `delivery_policy.go`, `idempotency.go`, `bson.go`, fixture loader.
- **Handler owners** each own one independent file plus tests/testdata:
  - `internal/domain/raid_history.go` — `raid-history-v1`
  - `internal/domain/stream_timeline.go` — `stream-timeline-v1`
  - `internal/domain/stream_analytics.go` — `stream-analytics-v1`
  - `internal/domain/stream_operations.go` — `stream-operations-v1`
  - `internal/domain/goals.go` — `channel-goals-v1`, `goal-custom-contributions-v1`
  - `internal/domain/widgets.go` — `widget-actions-v1`
  - `internal/domain/interactions.go` — `overlay-interactions-v1`
  - `internal/domain/follow_defense.go` — `follow-defense-v1`
  - `internal/domain/chat_announcements.go` — `chat-announcements-v1`, `account-health-notifications-v1`
  - `internal/domain/polar_billing.go` — `polar-plan-v1`, `polar-credits-v1`, `polar-rewards-v1`
  - `internal/domain/credit_gifts.go` — `polar-gifts-v1`

Dependency direction: `cmd/dimacron -> internal/registry -> internal/jobs/domainevents -> {internal/domain, internal/platform, shared feature packages}`. `internal/domain` imports only stdlib, allowed mongo `bson`, and itself; it never imports `internal/jobs/domainevents`, `internal/platform`, or feature packages. Handlers define pure dependency interfaces (`*Deps`) and receive them by constructor; only runner wiring touches `*platform.Env` (through Env interfaces) and concrete shared packages. Feature packages own reusable business/persistence/cache logic for other jobs and never import `internal/jobs/domainevents`; handlers never duplicate it. Cross-handler helpers go in `internal/domain/core_*.go` or a feature package, never copied between handlers. Keep event-to-DTO conversion in handlers and I/O in feature packages to avoid cycles. No new persistence, migrations, or renamed keys.

## 2. Exact Go contracts

```go
package domain

type Topic string
const (
    TopicChannel Topic = "channel"; TopicActivity Topic = "activity"
    TopicTelemetry Topic = "telemetry"; TopicDomain Topic = "domain"
)

type Subject struct { Provider, Kind, ID string }

type Envelope struct {
    ID bson.ObjectID; EventKey, Source, SourceEventID, Type string
    Topic Topic; SchemaVersion int
    OwnerUserID, ChannelID, StreamID string
    Subject *Subject
    OccurredAt, JournaledAt time.Time
    Payload, Metadata bson.M
    ExpiresAt time.Time
}

type Handler interface { Handle(ctx context.Context, event Envelope) error }

type PrerequisiteMissingError struct { Prerequisite string }
func (e *PrerequisiteMissingError) Error() string // "Missing prerequisite: <p>"
type ContractError struct { Reason string }
func (e *ContractError) Error() string // "Domain event contract: <reason>"
```

`PrerequisiteMissingError` classifies `owner:` -> owner, `subject:` -> subject, `metric-session:` -> metric, else other. `ContractError` is permanent. Any other error is ordinary `handler_failed`. Handlers return these without retry sleeps; only the engine schedules retries.

Runner entry and handler constructors:

```go
func Run(ctx context.Context, env *platform.Env) error
func NewRaidHistoryHandler(deps RaidHistoryDeps) Handler
func NewStreamTimelineHandler(deps StreamTimelineDeps) Handler
func NewStreamAnalyticsHandler(deps StreamAnalyticsDeps) Handler
func NewStreamOperationsHandler(deps StreamOperationsDeps) Handler
func NewChannelGoalsHandler(deps GoalsDeps) Handler
func NewGoalCustomContributionsHandler(deps GoalsDeps) Handler
func NewWidgetActionsHandler(deps WidgetActionsDeps) Handler
func NewOverlayInteractionsHandler(deps OverlayInteractionsDeps) Handler
func NewFollowDefenseHandler(deps FollowDefenseDeps) Handler
func NewChatAnnouncementsHandler(deps ChatAnnouncementsDeps) Handler
func NewAccountHealthNotificationsHandler(deps ChatAnnouncementsDeps) Handler
func NewPolarPlanHandler(deps PolarBillingDeps) Handler
func NewPolarCreditsHandler(deps PolarBillingDeps) Handler
func NewPolarRewardsHandler(deps PolarBillingDeps) Handler
func NewPolarGiftsHandler(deps CreditGiftsDeps) Handler
```

Each `*Deps` interface exposes only context-aware typed methods for that handler's effects (no clients or `*platform.Env`). Runner builds them from shared feature packages and `platform.Env`; all I/O takes `context.Context` with bounded deadlines. Each preserves baseline source/schema/topic/type guards and nil returns; required-effect errors propagate. Runner validates Twitch (`twitch-eventsub`, `twitch-eventsub-test`) and Polar (`polar-webhook`) envelopes via shared `contracts.go` immediately before execution, retained-mode semantics included. `Run` follows CONTRACT `platform.Run`/`Spec` for parent lifecycle; a job-internal child role runs only that consumer's drain loop.

## 3. Consumer registry (all `schemaVersions: [1]`)

`twitchSources` = `{$in:["twitch-eventsub","twitch-eventsub-test"]}`; shared type/product/notice constants must match baseline exactly.

| Consumer | Topic | Max age | Replay | Filter (in addition to baseline schema) |
|---|---|---|---|---|
| `raid-history-v1` | channel | none | yes | source `twitch-eventsub`; type in raid received/sent |
| `stream-timeline-v1` | channel | none | yes | source `twitch-eventsub`; follow, sub received/gifted, bits received, raid received |
| `channel-goals-v1` | channel | none | yes | source `twitch-eventsub`; follow, sub received/gifted, bits received |
| `goal-custom-contributions-v1` | domain | none | yes | source `goals-custom`; type `goal.item.added` |
| `widget-actions-v1` | channel | 5m | no | `twitchSources`; `channelID` exists; type `$nin` `LIVE_EVENT_DOMAIN_TYPES` |
| `overlay-interactions-v1` | channel | 24h | no | source `twitch-eventsub`; poll/prediction types + `LIVE_EVENT_DOMAIN_TYPES` |
| `follow-defense-v1` | channel | 5m | no | source `twitch-eventsub`; `metadata.durableDefenseHandled:true`; follow/raid received |
| `stream-analytics-v1` | channel | none | yes | `twitchSources`; type `$nin` `LIVE_EVENT_DOMAIN_TYPES` |
| `stream-operations-v1` | channel | none | yes | `twitchSources`; type in `stream.started`,`stream.ended` |
| `chat-announcements-v1` | channel | 5m | no | `twitchSources`; `metadata.durableChatHandled:true`; baseline `$or` type/notice filter |
| `account-health-notifications-v1` | channel | 5m | no | `twitchSources`; `metadata.durableChatHandled:true`; type `stream.started` |
| `polar-plan-v1` | domain | none | yes | source `polar-webhook`; type in `POLAR_PLAN_EVENT_TYPES` |
| `polar-credits-v1` | domain | none | yes | source `polar-webhook`; type `billing.customer.state.changed` |
| `polar-rewards-v1` | domain | none | yes | source `polar-webhook`; type `billing.order.paid` |
| `polar-gifts-v1` | domain | none | yes | source `polar-webhook`; type `billing.order.paid`; `payload.productId` in gift pack IDs |

Go filters must be semantically identical `bson.M` predicates.

## 4. Engine, lease, wakeup contracts

Collections and fields are unchanged: `domain_event`, `domain_event_delivery` (unique `consumer+eventKey`), `domain_event_checkpoint` (unique `consumer+topic`). Dispatcher scans `dispatchPending:true` sorted `_id`, limit `batchSize` (1..500), idempotently creates matching deliveries with `$setOnInsert`, applies policy, then clears the marker with `updateMany` using durable journaled write concern only after every delivery exists. Schema incompatible = dead; policy age uses `min(occurredAt, journaledAt)` and boundary `now-age >= maxEventAgeMs` = skipped, checked again before execution.

Claim only `pending`, due `retry`, or expired `processing` with `attempts < maxAttempts`; atomically set `processing`, random UUID `leaseToken`, `lockedUntil=now+leaseMs`, `attempts+1`. Renew every `max(1s, leaseMs/3)` fenced on `_id,status,leaseToken,lockedUntil>now`; completion/failure writes are fenced by the same token/unexpired lease. Lost renewal/expiry/ownership triggers immediate process termination and no further writes. Ordinary retries: 5s, 30s, 5m, 30m, then dead on the fifth attempt; interrupted exhausted attempts become dead `interrupted`. Contract failures become dead without spending attempts. Prerequisite failures spend no attempt: owner/subject/other retry every 30s for 24h from `journaledAt`, capped by `expiresAt`; `metric-session:` retries at 30s,90s,210s,450s,750s,900s from journal age, capped by 15m or retention, then `skipped` with reason. Missing journal row becomes dead `journal_missing`. Checkpoints advance with `$max` after each processed/unsupported row; drain first processes ready deliveries sorted `updatedAt,_id`, then scans events newer than checkpoint for each topic.

Config env names/defaults/ranges match baseline via `env.Int`/`env.Duration`: `DOMAIN_EVENTS_POLL_INTERVAL_MS=1000` (>=250), `BATCH_SIZE=100` (1..500), `MAX_ATTEMPTS=5` (>=1), `LEASE_MS=60000` (>=5000), `EXECUTION_TIMEOUT_MS=120000` (>=1000), `OPERATION_TIMEOUT_MS=60000` (>=poll+1000), `SHUTDOWN_GRACE_MS=5000` (>=100), `RESTART_DELAY_MS=1000` (>=100), `WAKEUPS_ENABLED` default on unless `false`; `leaseSafetyMs=max(500,floor(leaseMs/6))`. Reject invalid values. Preserve forwarded `--once`/`--dry-run` and dry-run JSON/log shapes. Parent runs one persistent supervised consumer process per registry entry by re-executing `os.Executable()` via existing `--worker=domain-events` (`CRON_SUPERVISOR=true`, private role env + IPC fd; no new registry entry/top-level flag). IPC messages are `draining`, `beforeClaim`, `claimed`, `renewed`, `finished`, `polling`, `drained`, `wake`; enforce operation/execution/lease/shutdown watchdogs, no replacement before observed exit, SIGTERM then kill, wait before replacing. Wakeups use Redis PUB/SUB `domain-events:wakeup:v1` as hints only: one pending bit, coalesced publish, 500ms deadlines, no offline queue/auto-reconnect, destroy failed connections; polling fallback stays independent. Preserve exact baseline Lua scripts/KEYS/ARGV in shared feature files.

## 5. Fixture and test contract

Fixtures are hand-translated golden JSON under `internal/domain/testdata/<handler>/` and `internal/jobs/domainevents/testdata/`, loaded by the shared loader; tests never invoke Node or live services. Derive cases from baseline unit tests (`domain_event_consumers`, `contracts`, `delivery_policy`, `follow_defense_events`, `chat_announcement_events`, `polar_billing_events`, `stream_operations_events`, `goal_custom_events`, `goal_required_delivery`) and fixture collections `ops/checks/{goals,currency-goals,polar-entitlements,follow-defense,raid,overlay-interactions,widgets,timeline,credit-gifts,event-pipeline-recovery}-fixtures`; translate via the service-free pipeline script’s cases during authoring, not at runtime. Tests follow CONTRACT: inject fake `Vars`/`Clock`/`Log`/`Metrics`, local stores and integrations (in-process `Doer`/`httptest` only); no real sleeps, Mongo, Redis/Valkey, Twitch, Polar, network, production data, or secrets.

Fixture records contain explicit UTC RFC3339Nano times, 24-hex ObjectID strings, baseline test/case name, consumer/envelope, fixed `now`, and expected result (`ok`, prerequisite string, contract/dead/skip reason, error), captured handler calls/cache/Mongo writes, retry/status/checkpoint transitions. Use UTF-8 fixtures including multibyte text and boundary byte sizes. Handler owners test guards, filters, invalid payloads, expiry, prerequisites, idempotent retries, and partial-failure recovery with pure fakes for every `*Deps` method. Runner tests use command/collection/Redis fakes (no real Mongo/Valkey; harness only if parent assigns) and cover dispatch fanout, claim fencing, renewal loss, lease/retry timers, prerequisite horizons, wakeup outage, child watchdogs, shutdown, and `--once`/`--dry-run`. Shared contract tests cover JSON 32-level/256KiB UTF-8 limits, cycles, unsafe keys/accessors, nonfinite/unsafe integers, and Twitch/Polar/goals-custom shapes. No fixture may contain secrets or production identifiers.
