# cron-go black-box cases (31 workers)

Scope: black-box parity cases for the 31 workers in `dimabot/src/workers/cron.index.ts`
and the 15 nested `domain-events` consumer children, against the exact `/app/cron`
binary. `checks/cases` is the static runner compiled from the candidate's saved
source snapshot by the no-argument `verify_candidate.py` wrapper (target
`cron-go-lab`); `checks/verify.sh` is the required candidate check that wrapper
invokes. `checks/lab` is the fixture framework (`checks/lab/CONTRACT.md`).
This file is the required case contract and gap list, not evidence that a check
ran or passed; the table may require more than the current tests cover.
Baseline behavior is `dimabot/src/workers/*` at commit `bb6f4075`,
`cron-go-deepseek/PARITY.md`, `CONTRACT.md`, `AST.md`, and `DOMAIN.md`.

## Runner and fixture prerequisites

Runner environment (never inherited by the worker child):

- `SAAS_TARGET=cron-go-lab`
- `MONGO_URI=mongodb://mongo:27017/cron_go_lab_fixture`
- `DRAGONFLY_HOST=redis`, `DRAGONFLY_PORT=6379` (or unset), no redis credentials

Proxy variables (`*_PROXY`, `PROXY`, any case) are forbidden in the runner
environment. `lab.Run` validates all 31 registrations, connects/pings the
disposable Mongo/Redis, and runs each registered test sequentially in canonical
order against `/app/cron --worker <name> --once` (or `--dry-run --once`) with
fresh process env, deterministic per-test database
`cron_go_lab_<worker_with_underscores>`, a 15 s default timeout (10 s minimum,
configurable), and a 64 KiB bound per output stream. Each test gets
`lab.Suite{Worker, DB *mongo.Database, Redis *redis.Client}`; the database is
dropped and Redis `FLUSHDB` runs before and after every test, including failures,
panics and cancellation. Tests pass actual TS env names in `s.RunOnce(ctx, env)`
and seed/read `s.DB`/`s.Redis` directly. Nonzero exits are returned in `Result`
with a nil error; framework/validation/timeout errors are non-nil.

Base child env (automatic): `PATH`, `HOME=/tmp`, `LANG=C.UTF-8`,
`LC_ALL=C.UTF-8`, `TZ=UTC`, `NODE_ENV=production`, `SAAS_TARGET=cron-go-lab`,
per-test `MONGO_URI`, `DRAGONFLY_HOST=redis`, `DRAGONFLY_PORT=6379`,
`CRON_SUPERVISOR=true`, `CRON_WORKER_NAME=<name>`. Test env keys must match
`^[A-Z][A-Z0-9_]*$`; values must be valid UTF-8 without NUL/CR/LF; reserved
names (`MONGO_URI`, `DRAGONFLY_*`, `SAAS_TARGET`, `CRON_SUPERVISOR`,
`CRON_WORKER_NAME`, `PATH`, `HOME`, `LANG`, `LC_ALL`, `TZ`, `NODE_ENV`) and
proxy names cannot be set. Every URL-like value and `*_HOST`/`*_HOSTNAME`/
`S3_ENDPOINT` value must be loopback only (`localhost`, `127.0.0.0/8`, `::1`)
with no URL credentials, valid numeric ports, and only
`http`/`https`/`ws`/`wss`/`redis`/`rediss` schemes; disposable
`mongo:27017`/`redis:6379` are the only non-loopback destinations.

`lab.Run` emits one sanitized valid-UTF-8 line per worker (`ok <worker>
(<duration>)` or `FAIL <worker> (<duration>): <error>`, with sensitive env
values redacted and overlong output bounded) plus `<passed> passed, <failed>
failed`. Every worker test must attempt at least one real non-dry-run
`/app/cron --worker <name> --once` launch for its own registered worker;
dry-run-only, pre-launch validation rejection and supplemental in-process checks
do not satisfy that requirement.

Every case must use synthetic data (no real IDs, secrets, tokens, chat, email,
payments or webhooks), native Go UTF-8 text (never UTF-16 emulation) including
multibyte/CJK/accents/combining marks/4-byte emoji where text crosses
JSON/BSON/Redis/HTTP, and must cover both success and failure paths listed for
its worker (including `--dry-run`/disabled gates where the worker has them).
Assert bytes or runes deliberately per contract, never UTF-16 code-unit lengths
or rune-splitting; captured output and failure lines remain valid UTF-8. No
test may report pass without exercising real behavior.

## Binary vs supplemental injected coverage

- The compiled `checks/cases` binary registers all 31 workers via `lab.Register`
  and runs their black-box `/app/cron` child cases. This is the required binary
  coverage.
- The `scheduled-*` and `stream_growth_*` case files may also run supplemental
  **in-process** integration checks after their black-box CLI cases (currently
  `timer`, `temporary-roles`, `growth-commercial` and `growth-delivery`). They
  call the real Go job entry points with a `platform.Env` over the shared
  disposable `Suite.DB`/`Suite.Redis` and strictly fake clocks/transports/ports
  (for example a fake HTTP `Doer`, fake Twitch, fake clock), covering configured
  paths that the child-process lab policy keeps loopback-only. They assert real
  state/output/calls/errors, never call `lab.Register`, never satisfy the
  mandatory real-binary launch for their worker, and emit non-result stdout
  lines only (no fake `ok`/`FAIL`/summary lines). They are not `/app/cron`
  binary coverage and never make real network calls.
- `checks/lab/lab_test.go` holds offline framework unit tests only; worker
  cases live in `checks/cases`, and source-policy tests live in
  `checks/sourceaudit`. No dummy success, `t.Skip` or unconditional pass is
  permitted.

## Required `checks/verify.sh` checks vs proven readiness

`checks/verify.sh` is the required candidate check invoked by
`verify_candidate.py` with disposable Mongo/Redis, the compiled cases fixture
and `checks/test-env.json`. Its required checks are: non-root check runner and
inert non-root PID 1 placeholder; loopback Qdrant fixture; candidate supervisor
started under the test env; all 31 workers and all 15 nested domain-event
consumer children stable (non-root, `GOMAXPROCS=1`, bounded cgroup tasks with no
pids-limit failures, no proxies); single `timer` child restart preserving every
other worker/consumer; graceful SIGTERM with no survivors, zombies or reparented
processes; supervisor `--dry-run`, empty-state supervisor `--once` aggregation
(8 `EnabledEnv`-disabled workers skipped) and a `--once` failure aggregation
case (`stream-memory` nonzero with no restart); all 31 worker dry-runs with no
connection environment; no Node executable or process; compiled cases reporting
exactly 31 `ok` lines and one `31 passed, 0 failed` summary; and final
supervisor readiness/shutdown. Passing these required checks does not by itself
prove every bullet in the table, long-running multi-tick behavior, real
provider interoperability or full parity. Report only checks actually run and
their real results; this file makes no pass claim.

## Cases by worker (canonical order)

Common expectations for every worker: `RunOnce` returns `ExitCode` 0 and no
framework error on the happy path; `--dry-run` where applicable prints the
expected inert configuration and makes no DB/provider write; startup failure
from missing/invalid required config exits nonzero without side effects; worker
output and state remain valid UTF-8. These per-worker rows target direct
`--once`/`--dry-run` invocations, not persistent multi-tick loops; failure and
long-running lifecycle cases require either a worker-level error pass under
`--once` or runner-owned supervisor orchestration in `checks/verify.sh` outside
this per-worker API.

| # | Worker | Env / fixtures | Required black-box cases |
|---|---|---|---|
| 1 | `dashboard-activity` | No worker-specific env in TS; seed `stream_activities`; health via `dashboard_insights` due row | Projects batch + refreshes activity/insights once (`events` sum); daily ranks (`!hello`=1, emote `twitch:25`=2, coverage=4), summary `error:false`, 7/30 payload/emoteCatalog ready, `leaseUntil=0`; insights keys `7:include,7:exclude,30:include,30:exclude`, `nextRefreshAt` ~+5m. Failure/restart: projection error retry pass `batch_events` error/0, kill/restart finishes due rows, `--once` exits 0 on success/1 on failed pass. |
| 2 | `raid-analytics` | No worker-specific env; seed `raid_analytics_histories`, queue summary | One claimed channel/pass; incoming/outgoing 7d+30d counts (2/1), reciprocity `lastOutgoingAt`, unchanged quiet payload no rewrite, duplicate queue no write, new raid updates (incoming 3/biggest 90), phases `claimMs`/`publishMs`, health `backlog_channels`/`oldest_due_age_ms`; no watchdog. Failure: failed pass exits 1 retaining queue/error and phases; fresh process retries; expired lease accepted; startup exits 1. |
| 3 | `stream-activity` | No worker-specific env; seed `stream_activities`, emote catalog key `twitch:<channel>:emote-catalog:v1` | 500-event bounded batch; summary messages=3, commands=1, emotes=2, emoteMessages=1, follows=1; chart distinct chatters=2; rank command=1; checkpoint `projector-v1` seq/active ids/lease released (`leaseUntil=0`); replay same seq no double-count; health `pending_work`/`checkpoint_seq`/`active_batch_events`; onFailure exit. Failure: failed batch keeps checkpoint; restart replays same sequence without duplication; startup exits 1. |
| 4 | `goals` | No worker-specific env; seed goals/contributions/action message or AST; fake Twitch chat via loopback only if supported | `settleGoals` fixed deadlines + rolling failures; completion/failure message or AST action once; literal `$(...)` in `type:"message"` unparsed; rolling expiry/recovery without new events; fixed late delivery by occurrence, end boundary exclusive; current mode pre-existing follows/subs, excludes ended/other channel, no receipts; free 2/premium 3/pro 4 limit; downgrade preserves; durable outcome/status/error/unknown. Failure: concurrent settle/restart never repeats action; interrupted claim → `actionStatus:'unknown'` no resend; delivery failure recorded `error` not auto-repeated; DB/startup exits 1; SIGTERM stops after pass. |
| 5 | `duel` | No worker-specific env; seed due runs/overlay state; loopback widget feed if exposed | Due runs settle/announce once; tracked overlay/default rules/leaderboard/rivalries recorded once (legacy missing `tracked` counts); custom rules/chat/bot fights unrecorded; bot winner rules/messages/custom HP text; `statsRevision` increments; one widget `type:'duel',phase:'ended'`. Failure: reset switch combos respected; pass throw exits 1; `--once` one pass; shutdown flushes publishes; dry-run exact description. |
| 6 | `widgets` | No worker-specific env; seed due widget state | Due state settles: joker poll `channel_points_voting_enabled:true` price `jokerPointsPerVote`, title has 8-char run id; normal poll keeps configured price 300; free poll voting disabled; mini roulette inner wheel `poolIds`; one tick per `--once`. Failure: startup/DB throw exits 1; restart leaves durable state/receipts idempotent; dry-run exact description. |
| 7 | `credit-gifts` | `POLARSH_API_BASE_URL=http://127.0.0.1:<mock>` for Polar mock; `POLARSH_ENVIRONMENT=sandbox` if needed; seed paid orders | `processCreditGift` flow delivering→native grant once→announce once→delivered; 40k/250k/550k grants with rollover/customer external ID/parent metadata; recipient balance adds gift to Free allowance; no chat before credit; lost response recovers without duplicate create/grant; concurrent claim one; unknown effect `needs_support`. Failure: per-tick errors caught/retried; startup exits 1; `--once` one tick; dry-run `{"worker":"credit-gifts"}`. |
| 8 | `semantic-moderation` | No worker env override; seed decisions/variation jobs; provider calls may fail fast (external AI base not env-overridable) | Maintenance every 1s; one variation job in flight ≥1s throttle; ≤4 concurrent reviews; regex ladder warn/delete/timeout, duplicate no offense increment, AI allow/violation/uncertain/timeout fallback, quota/plan limits, exemptions/permit, rule order/offense numbering; billing one credit + provider cost; variation cache/quota/no user debit; 31-day decision TTL; concurrent saves distinct policy versions. Failure: per-task failures logged/process stays; startup exits 1; dry-run exact text; `--once` one loop. |
| 9 | `roulette-actions` | No worker-specific env; seed due channels with action snapshots; loopback Twitch mock if Go supports none? (assert no real calls) | ≤4 due channels/pass; snapshot then CAS claim (`revision++`, `status:running`) before effect; frozen source/actor rendering with roulette variables; executed once across duplicate/replay/restart; `status:done`; delivery failure → `failed`, never auto-retry; remove-item keeps action record; free plan once. Failure: DB failure before claim leaves pending; loop throw exits 1; dry-run exact text. |
| 10 | `roulette-completion` | No worker-specific env; seed 205 due channels + future/stale | Drains 205 due by 100/100/5 (`<1.9s` in TS, ensure all settled); `revision` 4, `visible:false`, `hideAt`/`dueAt` null; future due untouched; stale unsettleable untouched; `batch_channels`=changed; no health. Failure: pass throw exits 1; startup exits 1; restart settles next due; dry-run exact text. |
| 11 | `follow-defense-baseline` | No worker env (or `FOLLOW_DEFENSE_` README names not used here); seed `follow:defense:baseline:due` zset + streamer history | One due channel/pass; baseline JSON exact keys `attackThreshold,averageDaily,averageStream,calculatedAt,excludedDays,sampleDays,streamCount`; no history → threshold `null`; TTL >6d; reschedule +1h; 30-day aggregation excluding today → threshold 40000/averageDaily/averageStream 20000; stale >3d disables; burst 8 then ≥800ms pause; health `backlog_channels`; phases queue/claim/ledger/streams/attacks/publish/reschedule. Failure: refresh failure `{events:0,failed:true}` keeps retry receipt/process; startup exits 1; `--once` one pass; dry-run JSON; restart resumes due. |
| 12 | `raid-sessions` | No worker-specific env; seed active raid session with retention 24h/backfill empty | Maintenance widens retention 24→72h, `expiresAt=started+72h`, `purgeAt=started+73h`, closes empty backfill; `batch_items`. Failure: 20s watchdog exits 1 in TS (test via process timeout only if Go honors watchdog); startup exits 1; no health; `--once` forces non-ready tick; dry-run JSON `{worker,batchSize:200}`; restart resumes. |
| 13 | `follow-defense-actions` | No worker-specific env; seed due action jobs; loopback Twitch mock only if base URL override exists | Fair global/channel-paced executor lock 60s lease; starts 5 r/s, adapts to 10, respects provider headers/429 60s pause; cancels protection/manual-reset/disabled/raid mismatch; expired jobs never execute; one bot-token call (`moderator_id=bot`); statuses succeeded/pending/failed/cancelled/expired; audit rows reconciled; growth `moderation` only applied new ban; busy delay 20ms else policy. Failure: tick errors caught/retried; lost lease no effect; startup exits 1; `--once` one pass; dry-run JSON pacing/deadline. |
| 14 | `follow-defense` | `FOLLOW_DEFENSE_WORKER_INTERVAL_MS`, `FOLLOW_DEFENSE_WORKER_LOCK_KEY`, `FOLLOW_DEFENSE_WORKER_LOCK_TTL_SECONDS`, `FOLLOW_DEFENSE_WORKER_LOCK_RETRY_MS`, `FOLLOW_DEFENSE_QUEUE_BATCH_SIZE`, `FOLLOW_DEFENSE_BAN_DELAY_MS`, `FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS`, `FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS` | Lock `worker:follow-defense:lock` NX EX 120 retry 5s; tick refresh lock→send due summaries→process queue→expire modes; summary one aggregate after cooldown (Spanish singular/plural, 4900→“4,900”, attack counts, suppression receipts/dedupe); escalation silent 10/5s, protection 100, attack 500, renew 60s, fresh-only enqueue, cancel legacy protection. Failure: lock contention waits; lost lock releases/reacquires; `--once` errors exit 1; startup fatal exit 1; dry-run JSON includes interval/locks/nodeEnv. |
| 15 | `follow-ledger` | `FOLLOW_LEDGER_LOCK_TTL_SECONDS`, `FOLLOW_LEDGER_REQUEST_DELAY_MS`, `FOLLOW_LEDGER_WRITE_BATCH_SIZE`, `FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS`, `FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS`, `FOLLOW_LEDGER_RUN_ON_START`; seed `cron:jobs:queue` | Queue consumes `cron:jobs:queue` BLOP 5s; invalid discarded; unsupported job dead-letter+dedupe clear; missing channel discarded+dedupe clear; `follow-ledger-sync` channel lock `cron:follow-ledger:running:<trimmed>` NX EX 3600, busy requeue 1.5s; independent followers/following 1s limiters; result `error:false,message:'Follow ledger sync completed',channelID,totalFromApi,requests,pages,activeUpserts,endedCount`; daily UTC sweep eligibility/lock EX 86400; `--once` runs daily sweep only. Failure: per-channel warns/continues; lock always released; queue errors log/retry 1s; startup fatal exit 1; dry-run JSON. (Helix base URL is not env-overridable; see limitations.) |
| 16 | `stream-analytics` | `STREAM_ANALYTICS_INTERVAL_MS`, `STREAM_ANALYTICS_RUN_ON_START`, `STREAM_ANALYTICS_WORKER_LOCK_KEY`, `STREAM_ANALYTICS_WORKER_LOCK_TTL_SECONDS`, `STREAM_ANALYTICS_WORKER_LOCK_RETRY_MS`, `STREAM_ANALYTICS_CACHED_LIVE_BOARD_MAX_AGE_MS`, `SITE_ANALYTICS_LIVE_CHANNELS_CACHE_TTL_SECONDS`, `SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS` | Lock `worker:stream-analytics:lock` NX EX 900 retry 10s; initial account load + live-session reconcile; tick refresh lock→recover reconciliations→sample all eligible streamers; samples increment `sample_count`, emit `stream_observed` with creator/channel/stream refs, `bot_records`, `bot_state`, scope authorized and no private title/viewer/login/user_id/game_name; ignore bot/test/stale; offline snapshot race finalizes offline/`closure_source:'eventsub'`/`event.ended_at`, preserves bits, markers, dedupes queue acceptance; `--once` one tick. Failure: lock contention waits then executes; lost lock logs/exits no duplicate; tick errors logged/continue; shutdown closes growth/releases lock; startup exits 1; dry-run config JSON. |
| 17 | `domain-events` | `DOMAIN_EVENTS_POLL_INTERVAL_MS`, `DOMAIN_EVENTS_BATCH_SIZE`, `DOMAIN_EVENTS_MAX_ATTEMPTS`, `DOMAIN_EVENTS_LEASE_MS`, `DOMAIN_EVENTS_EXECUTION_TIMEOUT_MS`, `DOMAIN_EVENTS_OPERATION_TIMEOUT_MS`, `DOMAIN_EVENTS_SHUTDOWN_GRACE_MS`, `DOMAIN_EVENTS_RESTART_DELAY_MS` | Dispatcher polls batches and supervises one persistent child per 15 consumers (`raid-history-v1` … `polar-gifts-v1`); child lifecycle messages/draining/lease; deliveries persisted succeeded/retry/dead with filters; stream-operations disabled auth skips editors/vips while refreshing admins; transient retry; lease lost stops effects; defaults (1000ms/100/5/60s/120s/60s/5s/1s); `--once` dispatch then all children drain; wakeups optional via `DOMAIN_EVENTS_WAKEUPS_ENABLED` (`false` disables). Failure: invalid env/consumer ID fails; `--consumer` without IPC fails unless dry-run; child crash restart; hung watchdog kills slot; drain failure exits 1; shutdown closes growth/Mongo; dry-run JSON. |
| 18 | `eventsub-reconciliation` | `EVENTSUB_RECONCILIATION_ENABLED`, `EVENTSUB_RECONCILIATION_INTERVAL_MS`, `EVENTSUB_RECONCILIATION_REQUEST_DELAY_MS`, `EVENTSUB_RECONCILIATION_LOCK_KEY`, `EVENTSUB_RECONCILIATION_LOCK_TTL_SECONDS`, `EVENTSUB_RECONCILIATION_MISSING_GRACE_MS`, `EVENTSUB_RECONCILIATION_UNHEALTHY_RATIO`, `EVENTSUB_RECONCILIATION_UNHEALTHY_MIN_COUNT`, `EVENTSUB_RECONCILIATION_RUN_ON_START` | `EVENTSUB_RECONCILIATION_ENABLED=false` prints disabled JSON and exits 0; dry-run JSON defaults interval 6h (min 1h), request delay 250, lock `worker:eventsub-reconciliation:lock` TTL 3h (min 600), grace 12h (min 60s), ratio .25 clamp, min count 5, run-on-start true; outside dry-run sync Twitch accounts/DB, run lock NX EX + heartbeat TTL/3, reconcile missing/gated/unhealthy counts, interval loop. Failure: lock busy no-op; lock lost/shutdown aborts; errors logged/next interval; shutdown releases/disconnects; startup fatal exit 1; `--once` one locked run. (Helix base URL not env-overridable.) |
| 19 | `free-credit-reset` | `FREE_CREDIT_RESET_ENABLED`, `FREE_CREDIT_RESET_INTERVAL_MS`, `FREE_CREDIT_RESET_BATCH_SIZE`, `FREE_CREDIT_RESET_LOCK_KEY`, `FREE_CREDIT_RESET_LOCK_TTL_SECONDS`, `FREE_CREDIT_RESET_RUN_ON_START`; `POLARSH_API_BASE_URL=http://127.0.0.1:<mock>` for Polar state pages | Enabled=false JSON exit 0; dry-run config; lock `worker:free-credit-reset:lock` NX EX 1800 heartbeat; scan free users with polar customer ordered `_id` batches; skip missing twitch/period; initialize baseline (`status:'initialized',credits:0`) without Polar read; wait 2m on just-closed period; Polar customer state + `ai_usage source=user` pages bounded; zero consumption/native refills no events; grant once `external_id:'free-credit-reset-<userId>-<periodDay>'`, `credits:-expected`, `cost:0`, no `_cost`, reason `free_monthly_credit_reset`, `usage_source:'free_credit_reset_worker'`, `entry_kind` adjustment; complete_zero no grant; clear `twitch:<ch>:ai:credits`, `twitch:<ch>:ai:exhaust`, `<ch>:ai:exhaust`; rerun no reads/grants; run 1 Polar failure deferred, run 2 completes, run 3 inert. Failure: per-account failed count/continue; pending grant stable key; lock lost stops scan; contention skips; startup fatal exit 1; `--once` one scan. |
| 20 | `ai-usage-receipts` | `AI_USAGE_RECEIPTS_ENABLED`, `AI_USAGE_RECEIPTS_INTERVAL_MS`, `AI_USAGE_RECEIPTS_BATCH_SIZE`, `AI_USAGE_RECEIPTS_LOCK_KEY`, `AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS`; seed queue/list + users/subscriptions | Enabled=false JSON exit 0; dry-run resolved config (interval min250 default1000, batch ceil clamp 1–1000 default200, lock key/TTL min30 default300); pass takes `worker:ai-usage-receipts:lock` NX EX, reclaims processing, drains batch; invalid dead-letter; valid persists tier free/premium/pro (cache 60s), duplicate no second row, generation key `twitch:<usage>:ai:usage-receipts:generation` incr, complete; errors requeue/dead-letter and failed batch; full clean batch ready→0 else interval; maintenance dashboards/queue monitor; retention TTL/indexes. Failure: unit timeout 20s throws with lock kept; storage/startup exits 1; per-receipt failures never exit; `--once` drains one batch; backlog 7 drains <1.9s. |
| 21 | `ai-usage-backfill` | `AI_USAGE_BACKFILL_ENABLED`, `AI_USAGE_BACKFILL_RUN_ON_START`, `AI_USAGE_BACKFILL_REQUEST_DELAY_MS`, `AI_USAGE_BACKFILL_MAX_ATTEMPTS`, `AI_USAGE_BACKFILL_QUEUE_WAIT_SECONDS`, `AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS`; also `AI_USAGE_BACKFILL_DEDUPE_SECONDS`, `AI_USAGE_BACKFILL_FRESHNESS_MS`, `AI_USAGE_BACKFILL_OVERLAP_DAYS` if used by ledger sync; seed users/queue | Enabled=false JSON exit 0; dry-run config; consumer lock `worker:ai-usage-backfill:consumer` NX EX 120 heartbeat 30s (lost exits 1); reclaim processing; startup sweep (default on) + daily UTC midnight, sweep lock EX 86400; enqueue users with polar customer+twitch per channel dedupe; claim queue; invalid dead-letter; user absent/customer mismatch completes+clears dedupe; sync logs `AI usage ledger sync completed`; success clears dedupe; failure retries to max attempts then dead; 1s delay after processed job; `--once` sweeps+drains+releases. Failure: exhaustion outcome 2 clears dedupe; queue empties idle 5s; startup fatal exit 1; restart resumes. |
| 22 | `tts-usage` | No worker-specific env; `POLARSH_API_BASE_URL=http://127.0.0.1:<mock>` for Polar queue; seed `tts_usage_pending`; OpenRouter generation lookup base is not env-overridable (see limitations) | Claims due pending rows, lookup OpenRouter generation `GET /generation?id=`; not ready/parked +30s; real charge sends one Polar `ai_usage` (`_cost.amount` cents, `cost` USD, fixed `credits`, `reason:'tts_fish'`, characters, usage_source, entry_id); no second local debit; receipt cost/credits/model/voice; failed lookup stores reason; after 15m fallback list price (0.00041 USD/0.041 cents); Polar outage keeps one durable queued event with fixed cost then flush removes; 5s interval, `more` continues 0; health backlog/queued/oldest. Failure: pass failure retries 5s; startup exits 1; `--once` drain; restart no duplicate lookup/send; dry-run exact description. |
| 23 | `stream-memory` | `STREAM_MEMORY_WORKER_LOCK_KEY`, `STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS`, `STREAM_MEMORY_WORKER_LOCK_RETRY_MS`, `STREAM_MEMORY_CHANNEL_LOCK_PREFIX`, `STREAM_MEMORY_CHANNEL_LOCK_SECONDS`, `STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS`, `STREAM_MEMORY_RUN_ON_START`, `STREAM_MEMORY_JOB_MAX_ATTEMPTS`, `STREAM_MEMORY_REQUEUE_DELAY_MS`, `STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC`, `STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC`, `STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC`, `STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC`, `STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC`, `STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC`, `STREAM_MEMORY_WEEKLY_DEDUPE_SECONDS`, `STREAM_MEMORY_MONTHLY_DEDUPE_SECONDS`, `STREAM_MEMORY_SUMMARY_DEDUPE_SECONDS`, `STREAM_MEMORY_EXISTING_MEMORY_LIMIT`, `STREAM_MEMORY_SUMMARY_MAX_ACTIONS` | Lock `worker:stream-memory:lock` NX EX 900 retry 10s; weekly Mon 00:15 UTC/monthly 1st 00:30 UTC default once per period token enqueues streamers; consumer `BLMOVE` queue→processing 5s; invalid dropped; unsupported dead-letter; durable claim adopts legacy before effects; missing channel dead; future `notBeforeUnix` retried; channel lock `cron:stream-memory:running:<channel>` NX EX 1200 owner `<owner>:<token>`; 60s renew; outcomes applied/skipped/noop/failed/uncertain; success completes, retry increments attempt≤3, uncertain/dead retained; channel busy retries 2.5s; summary disabled completes; recovery requeues; `--once` scheduler tick only. Failure: queue/loop errors log sleep 1s; lock lost exits; channel lock released; startup fatal exit 1; restart recovers uncertain without replay; dry-run JSON. |
| 24 | `temporary-roles` | `TEMPORARY_ROLES_INTERVAL_MS`, `TEMPORARY_ROLES_BATCH_SIZE`, `TEMPORARY_ROLES_WORKER_LOCK_KEY`, `TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS`, `TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS`, `TEMPORARY_ROLES_RUN_ON_START` | Lock `worker:temporary-roles:lock` NX EX 900 retry 10s; interval ≥30s default 60s, batch 100; tick refreshes lock, expires VIPs (`vip:true`, timestamp or legacy date; only due skipped otherwise) and temporary moderators (`expireTimestamp<=now`) in parallel; removes Twitch role with the channel streamer token (direct DELETE, no 401 retry wrapper); definitive API errors (“not a vip/is not vip/not a moderator/is not moderator/does not have moderator”) delete record; success deletes + enqueues announcement channel/role/username/userID; flush only live channels via cached status; counts log; run-on-start default true. Failure: other removal errors warn/retain; announcement enqueue/flush failures don't block; lock lost logs/breaks; startup fatal exit 1; `--once` run_once; dry-run JSON config. (Twitch Helix base not env-overridable; test via seeded rows/failure paths.) |
| 25 | `timer` | `TIMER_WORKER_INTERVAL_MS`, `TIMER_WORKER_RUN_ON_START`, `TIMER_WORKER_LOCK_KEY`, `TIMER_WORKER_LOCK_TTL_SECONDS`, `TIMER_WORKER_LOCK_RETRY_MS`; seed `timer:active` set + `timer:channel:<id>:timers` hash + streamer/user doc | Env defaults interval 60000 min, runOnStart only `'true'`, lock TTL 900 min120, retry 10000 min2000; dry-run JSON keys/environment; availability recovery; lock `worker:timer:lock` NX EX; tick refresh lock, `SMEMBERS timer:active`, `HGETALL` timers, skip missing streamer/inactive, parse errors logged; heartbeat from `timer:channel:<ch>:heartbeat:<id>`/unit migration; increment or when interval reached render special-command message, deliver origin timer; activity rows command ok/failed + bot_message ok; growth `timers` event only sent>0 without text; successful fire resets heartbeat 0/unit; due fires once, later increments 1, off silent, message expected; `--once` one tick; no watchdog. Failure: timer/channel errors caught, failed timer logs and resets heartbeat; lock lost exits; startup fatal exit 1; kill/restart no duplicate. |
| 26 | `activation-reminder` | `ACTIVATION_REMINDER_LOCK_KEY`, `ACTIVATION_REMINDER_LOCK_TTL_SECONDS`, `ACTIVATION_REMINDER_LOCK_RETRY_MS`, `ACTIVATION_REMINDER_DAYS`, `ACTIVATION_REMINDER_BATCH_SIZE`, `ACTIVATION_REMINDER_RUN_ON_START`; `EMAIL_AUTH_BASE_URL=http://127.0.0.1:<mock>`, `ACTIVATION_URL=http://127.0.0.1:<mock>`, `EMAIL_AUTH_JWT_SECRET`, `EMAIL_FROM`, `RESEND_API_KEY` if email mock is supported (Resend base is not env-overridable in TS; see limitations) | Lock TTL 3600 min60, retry 10000 min2000, days 3 min1, batch 50 min1; dry-run JSON config (source prints `false (default)` for run-on-start while runtime default true—preserve exact display/runtime); sweep selects `accounts.actived:false`, `created_at<cutoff`, `reminder_sent_at` null/absent, email nonempty, limit batch; first inactive account/name fallback; skip no email; signed activation token/link; language es only for `es`; subject/template; success sets `reminder_sent_at`, failure leaves unset; lock contention skips; UTC midnight schedule; `--once` one sweep. Failure: send error counted failed/retried next daily run; per-sweep error logged; lock released finally; startup fatal exit 1. |
| 27 | `vod-clip-recommender` | `CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY`, `CLIP_RECOMMENDATIONS_WORKER_LOCK_TTL_SECONDS`, `CLIP_RECOMMENDATIONS_WORKER_LOCK_RETRY_MS`, `CLIP_RECOMMENDATIONS_QUEUE_BLOCK_TIMEOUT_SECONDS`, `CLIP_RECOMMENDATIONS_JOB_MAX_ATTEMPTS`, `CLIP_RECOMMENDATIONS_HEARTBEAT_FAILURE_LIMIT`, `CLIP_RECOMMENDATIONS_REQUEUE_DELAY_MS`, `CLIP_RECOMMENDATIONS_JOB_MAX_AGE_SECONDS`, `CLIP_RECOMMENDATIONS_RECONCILIATION_INTERVAL_MS`, `CLIP_RECOMMENDATIONS_RECONCILIATION_BATCH_SIZE`, `CLIP_RECOMMENDATIONS_DEDUPE_SECONDS`, `CLIP_RECOMMENDATION_ANALYSIS_JOB` etc actual queue keys; seed `cron:jobs:queue`/durable jobs | Lock `worker:clip-recommendations:lock` NX EX 1800 retry10s; queue `BLMOVE` queue→processing, reconciliation 15m/batch25, heartbeat failure limit3, lock loss exits; startup recovers interrupted claims/durable jobs; invalid/unsupported dead-letter; stale age>24h dead without processing; missing channel dead; future `notBeforeUnix` requeues `max(+5s,due)`; latest VOD miss retries 2 then dead; workflow success durable complete then physical ack; retryable error/attempts requeue else dead with Redis mirror; unexpected post-effect exception → uncertain + ack, no replay; price [1,60,61,61.1]→[2750,2750,2800,2850]; completed fixture outputs (cost 2750, models, approved clip start/end/reason, S3 keys/variants, artifact ffprobe dimensions/fps/audio/duration/pixels, no temp dirs, uploads `7101,7105,7105`); stale clip dead/completed. Failure: claim transition loss retains transport/exits; heartbeat failures stop; queue errors log/retry 1s; bootstrap fatal exit 1; SIGTERM graceful/release; restart recovers uncertain; `--once` drains one queue item then breaks; dry-run config JSON. |
| 28 | `chat-log-retention` | `CHAT_LOG_RETENTION_ENABLED`, `CHAT_LOG_RETENTION_RUN_ON_START`; `QDRANT_HOST=127.0.0.1`, `QDRANT_PORT=<loopback-port>`, `QDRANT_API_KEY=<dummy>`, `POLARSH_API_BASE_URL=http://127.0.0.1:<mock>`; seed Qdrant fake HTTP + Polar subscription mock | Enabled=false logs disabled JSON exit0; dry-run JSON schedule/retention/runOnStart; catch-up on start if today's `worker:chat-log-retention:last-completed`≠today and attempts<3, else wait UTC midnight; invalid Redis waits midnight; attempts key `...:attempts:<day>` TTL 2d before listing; Qdrant facet channels bounded warn; one channel/pass; tier from unended Polar subscriptions (free15/premium45/pro120; past_due pro, downgraded premium, page2/external/manual pro, outage skip); run start timestamp fixed for all cutoffs; count then delete; JSON log `tier,cutoff,cutoffAt,deleted` or skip; complete marker only skipped=0 EX 8d; next midnight; health pending/next_run; `--once` stops after one channel. Failure: listing failure retried 60s; Polar 429 waits 60s; per-channel skip failed and doesn't mark complete; pass retry; startup exits 1; restart catch-up once. |
| 29 | `media-optimize` | `MEDIA_OPTIMIZE_ENABLED`, `MEDIA_OPTIMIZE_BACKFILL_LIMIT`; `S3_ENDPOINT_URL=http://127.0.0.1:<mock>`, `S3_ACCESS_KEY`, `S3_SECRET_KEY`, `S3_BUCKET`, `S3_REGION`; deliberately no `S3_ENDPOINT` and no `S3_PUBLIC_URL` in the black-box child env (path-style baseline env; Go fallback public URL `https://<bucket>.<region>.undefined` is never fetched); seed media assets; loopback S3 mock | Supervisor gate; dry-run description; validates backfill limit absent=Infinity else digits/safe integer; cleans orphans/work dir; connects Mongo/S3; one asset/pass; host pressure gate; big 1440×1080 60fps→h264/hevc/vp9 each ≤1920×1080/min≤1080/fps≤30/smaller, bytes match fake S3, pendingKeys empty; late mp4→h264 remux moov before mdat; PNG→webp ≤1920×1080; backfill limit converts 1 of 2 legacy, other untouched; deletions swept; idle 10s. Failure: per-asset errors recorded per failedKinds/reasons; invalid env/startup exits 1; SIGTERM stops between items; `--once` one pass exit0; fake S3 failure isolated; restart resumes state. (ffmpeg local binary in candidate. Explicit `S3_PUBLIC_URL` parsing/use is unit-only coverage, not black-box coverage; `checks/test-env.json` sets a loopback `S3_PUBLIC_URL` only for the supervisor/container env.) |
| 30 | `growth-commercial` | `GROWTH_BUSINESS_KEY` (32–512 printable), `GROWTH_HMAC_KEY` (≥32 UTF-8 bytes, ≠business), no other `GROWTH_*_KEY`; `GROWTH_URL` must be `http://dima-growth:3212` in TS (lab child rejects the private URL; configured path is exercised only by supplemental in-process checks with fake HTTP/clock); seed `growth` commercial source rows | No BUSINESS key → inert events0, 60s delay, no DB/cursor; else URL exact, BUSINESS regex, HMAC length/≠, no other role keys (`INGEST,ADMIN_READ,READ,ERASE,PREFERENCES,PRODUCT,SIGNALS`); first-run cutoff now skips history; Polar journal+receipt projection durable cursors advance, poison row isolated; accepted 6 events (subscription_paid 900, subscription_state canceling same ref, pack_paid 500, usage credits 15 tts cost_nanos 123456 + 27 ai no cost_nanos, grant 8000 pack); trial zero/veto/bot excluded; bodies no private refs/IDs/login/entry; health keys `polar_backlog,usage_backlog,accepted,rejected,unowned,vetoed,invalid,failures,halted,seen_rows`; `batch_events=sent+dedup`. Failure: failed backoff 5s·2^(failures-1) max300s; halted 300s; more→0 else idle10s; pass failure retry; startup fatal exit1; restart isolates payload/cursor; `--once` drain; supervisor env split preserves key isolation. |
| 31 | `growth-delivery` | `GROWTH_INGEST_KEY`, `GROWTH_URL` exact `http://dima-growth:3212` in TS (lab child rejects the private URL; configured path is exercised only by supplemental in-process checks with fake HTTP/clock), no other `GROWTH_*_KEY` (not HMAC); seed `growth_outbox` runtime rows | No URL and no INGEST → inert events0 delay60s; either set requires URL exact, INGEST key, no other role keys (HMAC/ADMIN_READ/READ/BUSINESS/ERASE/PREFERENCES/PRODUCT/SIGNALS); connects Mongo, initializes TTL queues, heartbeats cron once/min, drains runtime leases; events sent count; failed if halted/retried/rejected/exhausted; health backlog due (`next_at<=now, expires_at>now`), dead (`next_at=DEAD_AT_MS`), `oldest_due_ms`; 75s watchdog. Failure: 503 retains row attempts1 lease null, SIGTERM child restarts (supervisor), after ready retry sends byte-identical payload; rejected rows isolated `dead:'rejected'`; failed/no-events delay5s else idle backoff; pass retries; startup invalid credentials exits1; `--once` drain; shutdown clean. |

## Shared behaviors to retest explicitly

1. Exact Mongo collection/field names, Redis/Valkey keys, locks, queues, TTLs,
   Lua semantics, telemetry `observability:v1:inbox`, batch/phase/health metric
   names (`<prefix>.batch_*`, `health_query`, `health_errors`,
   `last_success_age_ms`).
2. At-most-once effects: Polar grants/events (`_cost.amount` cents, `cost` USD,
   `credits` fixed), credit gifts, timer/roulette messages, follow summaries/
   actions, activation emails, growth delivery. Test duplicate delivery, stale
   claim/lease, lock loss, crash-after-effect (uncertain never auto-replayed).
3. Config quirks: `EnabledEnv` disables only on exact string `"false"`; `NODE_ENV`
   is production in lab so no dotenv loading; numeric clamps/fallbacks and
   dry-run side effects differ per worker.
4. UTC schedules/anniversaries and date boundaries with `TZ=UTC`; Spanish/English
   formatting and number grouping.
5. Native Go UTF-8 round trips through Mongo/Redis/HTTP/JSON; byte-exact text
   or rune counts only where the contract says so, never UTF-16 code-unit
   lengths, never splitting a valid rune; invalid UTF-8 input rejected where
   required.

## Unresolved limitations / gaps

- **Hardcoded provider hosts:** the TS workers hardcode Twitch Helix
  (`api.twitch.tv`), OpenRouter (`openrouter.ai`), Resend (`resend` SDK) and
  some growth base URLs. The Go port may expose only the TS env names; lab
  forbids non-loopback provider URLs/hosts. Cases for workers whose main effect
  needs those providers exercise unconfigured/failure/seed-only paths unless a
  loopback endpoint env exists; do not weaken the lab's loopback policy to make
  them pass. Live provider interoperability and real rate limits remain
  unverified.
- **Growth configured path:** TS requires `GROWTH_URL=http://dima-growth:3212`,
  which the lab child policy rejects before launch. The black-box child cases
  verify that rejection plus inert/credential/role-key paths; the configured
  private URL path is covered only by supplemental in-process checks with a
  fake HTTP `Doer` and fake clock, never a real network request or a compiled
  CLI launch.
- **S3 public URL fixture:** `checks/test-env.json` sets loopback `S3_ENDPOINT`,
  `S3_ENDPOINT_URL` and `S3_PUBLIC_URL` for the supervisor/container env, but the
  black-box `media-optimize` child env intentionally sets only path-style
  `S3_ENDPOINT_URL` and omits `S3_ENDPOINT` and `S3_PUBLIC_URL` (matching the
  baseline worker env). Go's fallback public URL
  `https://<bucket>.<region>.undefined` is not fetched by media-optimize;
  explicit `S3_PUBLIC_URL` validation/URL formation is covered by unit tests,
  not by the black-box runner.
- **`chat-log-retention` Qdrant:** Qdrant is not a saas-ops `--dependency`;
  `QDRANT_HOST=127.0.0.1` plus a fixture HTTP server is the intended black-box
  route (Qdrant config is actual TS env). No Qdrant container is started by lab;
  `checks/verify.sh` starts a loopback Python HTTP fixture before the supervisor
  for the long-running readiness phase.
- **`media-optimize` ffmpeg:** relies on the candidate image's ffmpeg/ffprobe;
  tests must keep synthetic media tiny and deterministic, and never touch
  production S3.
- **Direct `--once` vs long-running behavior:** `Suite` executes single-worker
  `--worker <name> --once`/`--dry-run --once` invocations; supplemental
  in-process checks also call one job entry point with fake clocks. Neither
  proves multi-tick schedules, wall-clock cadence, lock renewal over time,
  crash/restart recovery across ticks, or real provider behavior. Persistent
  supervisor lifecycle (31 workers + 15 nested domain-event consumers, targeted
  restart, graceful SIGTERM, supervisor `--dry-run`/`--once` and failure
  aggregation) is covered only by the required checks in `checks/verify.sh`,
  which must actually be run to count; they still do not prove every bullet in
  this table or full parity.
- **Test location:** `checks/lab` contains only framework unit tests
  (`lab_test.go`); worker cases live in `checks/cases`, and source-policy tests
  live in `checks/sourceaudit`. No dummy success, `t.Skip` or placeholder may be
  reported as coverage.
