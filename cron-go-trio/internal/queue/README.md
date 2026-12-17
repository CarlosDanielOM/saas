# internal/queue

Go port of the TypeScript cron job queues at bb6f4075: `utils/cron_jobs_queue.ts`, `utils/durable_cron_jobs.ts`, `schemas/cron_job_intent.schema.ts`, the producers in `stream_memory_queue.ts`, `clip_recommendations_queue.ts`, `follow_ledger_queue.ts`, and the worker-side locks and processing-list scripts (`clip_recommendation_claims.ts`, `vod_clip_recommender_policy.ts`, the stream-memory and follow-ledger workers). The Go and TypeScript processes share Redis lists and Mongo intents. The wire rules and known differences are below.

## Construction

```go
q := queue.FromEnv(env, "StreamMemoryWorker") // no connection until first use
```

`FromEnv` uses `env.Redis.Client`, `env.Mongo.Database`, `env.Vars` and `env.Clock.Now`. Tests use `queue.New(queue.Deps{Redis, Intents, Vars, Now, UUID})` with fakes. Schema indexes (`cron_job_intents`, mongoose names) are created once on first Mongo use; a failed build is retried next time.

## Wire format: `Job`

`Job{ID, Job, RequestedAt, RequestedBy, UserID, AccountID, ChannelID, Data bson.D, DedupeKey}` is CronQueueJob. For new jobs, empty strings and nil `Data` are absent. A non-nil empty `bson.D{}` encodes as `data: {}`.

- `queue.Serialize(job) string` = `JSON.stringify` with the TypeScript key order and raw UTF-8 (see `internal/doc`). `Data` is ordered, so Go and TS producers write identical bytes.
- `queue.Parse(raw, now, uuid) (Job, bool)` = `parseCronQueueJob` (trims strings, fills missing id/requestedAt, rejects a missing job name). `FromDocument` does the same for a decoded document.
- Helpers: `job.Channel()` (channelID → accountID → data.channelID), `job.NotBeforeUnix()`, `job.RequestedTime()`, `job.WithData(key, v)`, `job.Clone()`. `Job` implements `doc.Getter`: `doc.String(job, "data.sessionID")`.

### Durable wire identity

At bb6f4075, `publish` and `recover` stringify the **stored** `payload` read by Mongoose `lean()`. The Go BSON decoder preserves field positions, explicit nulls and empty objects. Use `Parse` for physical Redis messages only. Re-parsing a Mongo payload would normalize its fields and could cause Redis `LPOS` to miss an existing copy.

- Mongoose 8.24.2 minimizes empty objects and omits undefined fields on creation. All four durable producers supply nonempty data. Already minimized rows stay absent. For a custom Go job explicitly supplying an empty object, Go retains it even on insert.
- A stream-memory retry spreads the stored payload. A new `attempt` goes last inside `data`. If `data` was absent, it goes last on the job.
- The clip worker reparses before retry. Adoption of an old payload against a legacy acceptance also uses the parsed object. Both write a Mixed `$set` with all optional slots. MongoDB Node driver 6.21.0 defaults to `ignoreUndefined: false`, so those undefined slots become explicit nulls. The next publication includes them.

`job_wire_test.go` compares ordered BSON round trips and literal Redis bytes using the driver and in-memory stores. The duplicate check scans only the first 1,000 queued items. Copies deeper in the list or already in processing can still coexist. The Mongo claim fences execution.

## Producing

| Call | TypeScript |
| --- | --- |
| `q.Enqueue(ctx, queue.EnqueueInput{...}) (EnqueueResult, error)` | `enqueueCronJob` |
| `q.EnqueueStreamMemorySummary(ctx, SummaryInput)` | `enqueueStreamMemorySummaryJob` |
| `q.EnqueueMemoryMaintenance(ctx, MaintenanceInput{Cadence: queue.Weekly})` | `enqueueMemoryMaintenanceJob` |
| `q.EnqueueClipRecommendation(ctx, ClipInput)` | `enqueueClipRecommendationJob` |
| `q.EnqueueFollowLedgerSync(ctx, channelID, reason, requestedBy)` | `enqueueFollowLedgerSyncJob` |
| `q.ClearDedupe(ctx, dedupeKey)` | `clearCronJobDedupeByKey` |

Producer results are `ProducerResult{Enqueued, Message, DedupeKey, Job *Job}` with the TypeScript messages (`queue.Message*`). Key helpers: `DedupeKey(token)`, `StreamMemorySummaryDedupeKey`, `MaintenanceDedupeKey`, `ClipRecommendationDedupeKey`, `FollowLedgerDedupeKey`, `WeeklyPeriodToken(t)` (ISO week, UTC), `MonthlyPeriodToken(t)`.

Routing inside `Enqueue`:

- Stream-memory jobs on `cron:stream-memory:queue` and clip analysis on `cron:clip-recommendations:queue` are **durable**: Mongo accepts first (`Prepare`), then Redis gets the payload (`Publish`). A legacy `cron:jobs:accepted:*` marker without a Mongo intent becomes `legacy_accepted` and is never published on its own. An error after acceptance is returned, and `Recover` publishes later.
- Everything else runs `EnqueueDeduplicated` (one Lua script: SET NX EX marker + LPUSH, rolled back if the push fails). A stream-offline job with a sessionID also sets a permanent `cron:jobs:accepted:<job>:<channel>:<session>` key that survives lost replies and dedupe expiry.

Dedupe durations come from `CRON_JOBS_DEDUPE_SECONDS`, `STREAM_MEMORY_{SUMMARY,WEEKLY,MONTHLY}_DEDUPE_SECONDS`, `CLIP_RECOMMENDATIONS_DEDUPE_SECONDS`, `FOLLOW_LEDGER_QUEUE_DEDUPE_SECONDS` (minimum 60 s, whole seconds).

## Durable intents

| Call | Meaning |
| --- | --- |
| `q.Prepare(ctx, job, queueKey, PrepareOptions)` | accept once; expired ordinary terminal dedupe releases its `activeKey` |
| `q.Publish(ctx, job, queueKey) (bool, error)` | push a due queued intent (LPOS-bounded duplicate check) |
| `q.Claim(ctx, physicalJob, queueKey, owner) (ClaimResult, error)` | adopt old payloads, then CAS to `processing` with a 5-minute lease; `Claimed`, `Busy` or `Terminal`. **Process `result.Job`**, the canonical payload |
| `q.Complete / Dead(reason) / Uncertain(reason)(ctx, claim) (bool, error)` | fenced transitions; false = claim lost |
| `q.Retry(ctx, claim, job, due)` | requeue with an updated payload (same id, job, channel, automatic key) |
| `q.Renew(ctx, claim)`, `q.Active(ctx, claim)` | lease renewal / check; `q.RenewClaim(claim)` adapts Renew for `StartRenewal` |
| `q.Recover(ctx, queueKey, limit) (RecoverResult, error)` | ≤100 expired leases → `uncertain` (never replayed), then ≤100 due queued intents republished at most every 30 s. `result.Full(limit)` = run again now |

Statuses: `queued`, `processing`, `completed`, `dead`, `uncertain`, `legacy_accepted`. `AutomaticKey(job)`, `DueAt(job, now)`, `Intent`, `IntentStore`, `NewMongoIntentStore(db)` and `IntentIndexes()` are exported for tools and checks.

## Consuming

- `q.Lock(key, owner, ttl)` → `Acquire`, `Extend` (owner-checked EXPIRE), `Release` (owner-checked DEL), `ForceRelease` (plain DEL, the follow-ledger channel lock).
- `q.Transport(queueKey, processingKey, deadLetterKey, lease)`:
  - `TakeWhileRunning(stop, work, from, to, timeout)` wraps `Take` and returns an unclaimed payload to the queue under the worker lock if shutdown races the reply. `Finish(work, raw, record)` shares one detached two-second deadline between the fenced durable transition and ACK.
  - `Take(ctx, from, to, timeout)` BLMOVE into processing (stream memory `Left, Right`; clip `Right, Left`). `Pop(ctx, timeout)` BLPOP (follow ledger).
  - Fenced by `lease` (fail with `ErrLeaseLost`): `Acknowledge(raw, alsoDelete...)`, `Requeue(raw, replacement)`, `DeadLetter(raw, payload, alsoDelete...)`, `RecoverOne`, `RecoverInterrupted(limit)`.
  - Unfenced: `Remove(raw)` (LREM), `MoveBack(limit)` (RPOPLPUSH processing→queue), `PushBack(payload)` (RPUSH), `MirrorDeadLetter(payload)` (best-effort RPUSH; Mongo is authoritative).
- Attempts: `Attempt(job)`, `WithNextAttempt(job)`, `FailureDisposition(job, max)`, `WorkflowFailureDisposition(job, max, retryable *bool)`, `HeartbeatLimitReached(n, limit)`.
- `StartRenewal(ctx, env.Clock, time.Minute, renew)` → `Lost()`, `Stop()`.

Clip-style delivery (TypeScript `vod_clip_recommender.worker.ts`):

1. Between jobs, while holding the lock: `RecoverInterrupted(ctx, 100)` and `q.Recover(ctx, queueKey, 100)`; repeat at once when either is full, else after 30 s.
2. `raw := Take(...)`; malformed or unsupported → `DeadLetter(raw, payload)`.
3. `q.Claim(parsed)`; not claimed → `Acknowledge(raw)`. An error before a claim → `Requeue(raw, raw)`.
4. Renew every minute; before each effect check `Active` and `Renewal.Lost()`.
5. Finish with `Complete`/`Retry`/`Dead` (+ `MirrorDeadLetter`), then `Acknowledge(raw)`. An unexpected error after work started → `Uncertain`, never a blind retry. If a transition returns false or the lease is lost, stop consuming and keep the payload.

Stream memory takes LEFT→RIGHT and uses the same fenced recovery and ACK. It renews the worker, channel and intent together at the shorter of one minute or one third of either Redis TTL. Both workers stop and join intent renewal before finalization. Follow ledger uses `Pop`, `PushBack` when the channel lock is busy, and `ClearDedupe` when done.

## Differences from TypeScript

- An unparseable dedupe environment variable falls back to its default (TypeScript produced NaN and failed at Redis); fractional seconds are floored.
- `Parse` keeps `data` only when it is an object (TypeScript also kept arrays; no producer writes one).
- `EnqueueMemoryMaintenance` rejects an unknown cadence (`MessageInvalidCadence`); TypeScript's type allowed only the two values.
- The stream-memory "restore after failed adoption" script is replaced by the fenced `Requeue(raw, raw)`, which keeps the payload in processing if the push fails instead of losing it.
- `Attempt` caps at 2^31-1.
