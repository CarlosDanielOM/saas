# `internal/usage`: shared AI usage ledger

Go port of the TypeScript AI usage ledger (`dimabot` at `bb6f4075`) used by the
`ai-usage-receipts` and `ai-usage-backfill` workers. Storage shapes, Valkey keys,
Lua scripts and retry semantics match the TypeScript code exactly so both
implementations can share one database and one queue during the migration.
Polar `ai_usage` metadata keeps the root `AGENTS.md` units (`_cost.amount` cents,
`cost` USD, `credits` streamer price).

Text limits count Unicode code points (runes), never UTF-16 units. That is a
deliberate change from the TypeScript code: an emoji counts as one character.

## Files

| File | Contents |
|---|---|
| `receipt.go` | Constants, tiers, retention, generation keys, `ParseQueuedReceipt`, `BuildQueuedReceipt`, receipt document builder |
| `classification.go` | `ClassifyAdjustment` (adjustment types for grants, resets, refunds, corrections) |
| `context.go` | `NewContext`, `Context.PolarMetadata`, `ActorFromChatTags` (receipt context attached to Polar events) |
| `queue.go` | `Cache` interface, `Queue`, Lua scripts, `ClaimJob`/`CompleteJob`/`FailJob`, `MonitorQueues`, `SetNX`/`ReleaseLock` |
| `lock.go` | `WithLock`: per channel+customer ledger lock with heartbeat |
| `ledger.go` | `Ledger`: `PersistReceipt`, `Backfill`, daily aggregates, ledger state, pacing history, transactions, retention, `BumpGeneration` |
| `dashboard.go` | Dashboard summary and history, `RefreshDashboards` |
| `window.go` | `FreeCreditPeriod`, `BuildPacing` |
| `backfill_queue.go` | Backfill jobs: `EnqueueBackfill`, `ParseBackfillJob`, dedupe |
| `backfill.go` | `PlanBackfill`, `SyncBackfillJob` |
| `polar.go` | Polar event history: `NormalizeUsageEvent`, `NormalizeCreditEvent`, `FetchTransactions`, `PolarEventLister` |
| `creditsources.go` | `ClassifyCreditSources`: credit pack, gift and grant lookups for credit events |
| `users.go` | `FindChannelUser`, `ChannelPlanTier`, `EachBillingUser` |
| `js.go`, `jsjson.go` | JavaScript-compatible number, string, date, JSON and URL helpers (internal) |
| `usagetest/` | Offline fakes: an in-memory `Cache` that runs the usage scripts, and a manual `Clock` |

## Storage

| Store | Key or collection | Notes |
|---|---|---|
| Valkey list | `cron:ai-usage-receipts:queue`, `…:processing`, `…:queue:dead` | Receipt queue (`ReceiptsQueue`) |
| Valkey list | `cron:ai-usage-backfills:queue`, `…:processing`, `…:dead` | Backfill queue (`BackfillsQueue`) |
| Valkey string | `cron:ai-usage-backfills:dedupe:v3:<channel>:<customer>` | Holds the job ID; default TTL 172 800 s (`AI_USAGE_BACKFILL_DEDUPE_SECONDS`, minimum 300) |
| Valkey string | `twitch:<channel>:ai:usage-receipts:generation` | Read-cache generation, `INCR` after every ledger change |
| Valkey hash | `ai-usage:queue-health:<receipts\|backfills>` | `processingSince`, `failures`, `pendingSince`, `observedFailures`; `:snapshot` (300 s) and `:alert` (300 s) beside it |
| Valkey string | `locks:ai-usage-write:<sha256 of [channel, customer]>` | `WithLock`, 120 s TTL, 30 s heartbeat, 10 s wait (`ErrLedgerBusy`) |
| Mongo | `ai_usage_receipts` | One document per receipt, upserted by `channelID`, `customerId`, `entryId` |
| Mongo | `ai_usage_dailies` | UTC day aggregates (mongoose pluralizes `ai_usage_daily`) |
| Mongo | `ai_usage_ledger_states` | `coverageStart`, `backfilledAt`, `reportVersion` (int32 `3`) |
| Mongo | `ai_usage_dashboards` | Cached dashboards; `dirty`, `refreshedAt`, `data` |
| Mongo | `users` | Read only: `accounts`, `plan_tier`, `polar_sh_customer_id` |

Mongo writes reproduce mongoose: `created_at` through `$setOnInsert`, `updated_at`
through `$set` (an extra `$set` stage for pipeline updates), and `insertMany`
adds `_id`, `created_at`, `updated_at` and `__v: 0`. Integral numbers in the
int32 range are stored as int32, others as double, as the Node driver does.

## Queues

`ClaimJob` moves the head of a queue to processing and stamps `processingSince`.
`CompleteJob` removes the claimed entry and its attempt counter. `FailJob`
counts attempts per exact raw entry (`RetryKey` = SHA-256 of the entry): it
requeues the entry at the tail, or moves it to dead letters once the attempts
reach `maxAttempts`; invalid entries go to dead letters at once. It returns
`FailNotClaimed`, `FailRequeued` or `FailDead`. Workers reclaim processing
entries when they take the queue lease (receipts `RPOP`→`LPUSH`, backfills
`LPOP`→`LPUSH`, as in TypeScript).

`MonitorQueues` stores a 300 s snapshot per queue and warns at most once per
300 s (`AI usage queue requires attention`) with reasons `queue_age`
(`AI_USAGE_QUEUE_MAX_AGE_SECONDS`, 900), `processing_stalled`
(`AI_USAGE_PROCESSING_MAX_AGE_SECONDS`, 900), `dead_letters` and
`repeated_failures` (`AI_USAGE_QUEUE_FAILURE_THRESHOLD` new failures, 3).

## Ledger API

```go
l := usage.NewLedger(db, cache, clock)
result, err := l.PersistReceipt(ctx, receipt, planTier) // usage.Inserted | Duplicate | Expired
err = l.Backfill(ctx, usage.BackfillInput{...})         // whole UTC days, batches of 500
state, err := l.State(ctx, channelID, customerID)       // nil when never synced
history, err := l.LoadPacingHistory(ctx, channelID, customerID, planTier, accountCreatedAt, now)
n, err := l.RefreshDashboards(ctx, usage.DashboardRefreshLimit, stopping, bound)
err = usage.BumpGeneration(ctx, cache, channelID)
```

- `PersistReceipt` takes the ledger lock, marks the channel's dashboards dirty,
  skips receipts already past retention (`Expired`), upserts by receipt ID, fills
  missing enrichment fields on a duplicate, and rebuilds the receipt's UTC day.
- `Backfill` upserts fetched transactions, rebuilds every touched UTC day and
  moves `coverageStart` back with `$min`.
- `RefreshDashboards` refreshes up to 20 dirty or 60 s old dashboards, oldest
  first, each under the ledger lock. `bound` wraps each step with the worker's
  watchdog; `stopping` is checked between dashboards.
- Retention: free 30 days, premium 60, pro 90 (`RetentionDays`).

Pure helpers for tests and other callers: `BuildDailyRows`,
`BuildDashboardSummary`, `HistoryWindow`, `BuildHistory`, `BuildPacing`,
`FreeCreditPeriod`, `ClassifyAdjustment`, `ParseQueuedReceipt`,
`BuildQueuedReceipt`, `ParseBackfillJob`, `PlanBackfill`,
`NormalizeUsageEvent`, `NormalizeCreditEvent`, `ClassifyCreditSources`.

## Backfill

`EnqueueBackfill` queues one job per channel and customer unless the dedupe key
exists. `SyncBackfillJob` plans the fetch (`PlanBackfill`: skip a fresh ledger,
otherwise fetch from the stored coverage minus the overlap days, or from the
plan's desired start), reads Polar `ai_usage` and credit events through
`History`, classifies credit sources, writes with `Ledger.Backfill` and bumps
the generation. Polar errors are reduced to status-only messages: no URLs,
bodies or tokens are logged.

## Gaps

- API-only read paths are not ported: the dashboard request handler, transaction
  queries and their read cache, `usageLedgerStatus` and the time-zone window
  resolver (`Intl`). The workers do not call them.
- `localeCompare` is an ICU approximation that is exact for the ASCII category
  and adjustment names the ledger sorts.
- `ParseDate` accepts the ECMAScript ISO format (what the ledger stores and
  Polar returns), not every legacy `Date.parse` format.
- Lone UTF-16 surrogates in JSON input become U+FFFD.
- Polar event pages time out after 30 s and grant/order reads after 15 s; the
  TypeScript SDK had no timeouts.
