# MongoDB maintenance receiver (phase 1, isolated)

Preparation for [the offline MongoDB migration](../mongodb-migration.md). This folder is **self-contained and not wired into anything**: no Compose service, NPM route, `saas-ops` target, app hook or environment variable uses it yet. Nothing here pauses production writers. It holds:

| Path | What it is |
|---|---|
| `src/server.mjs`, `src/receiver.mjs`, `bin/maintenance-receiver.mjs` | Independent maintenance receiver: plain Node `http`, no dependencies, no MongoDB or Valkey. |
| `src/twitch.mjs` | `POST /eventsub`: the bot's signature, timestamp and challenge rules; protected types stored, ordinary ones dropped and counted. |
| `src/polar.mjs` | `POST /polar/webhook`: the Standard Webhooks check from `@polar-sh/sdk` `validateEvent`; every event stored by `webhook-id`. |
| `src/dimafx.mjs` | `/extensions/dimafx/internal/*`: service token, `overlay-status` offline, EBS-verified Bits receipts stored by Twitch transaction ID. |
| `src/page.mjs` | Static maintenance page (no scripts, no external resources, dark first, English + es-MX). |
| `src/spool.mjs`, `src/crypto-box.mjs`, `src/fs-atomic.mjs`, `src/state.mjs` | Bounded, encrypted, crash-safe spool, abort latch and counters. |
| `src/replay.mjs` | Replay contract to an in-process consumer, plus the fake consumer used in tests. No HTTP repost. |
| `src/writer-pause.mjs` | Writer-pause file format, the reference gate an app would embed, and the operator controller. |
| `bin/maintenance-ctl.mjs` | Operator commands: `status`, `clear-abort`, `unlock`, `gen-key`, `pause …`. |
| `test/` | Synthetic `node:test` suites (no network beyond loopback, no browser, no real secrets). |

Run the tests: `cd ops/mongo-maintenance && node --test --test-concurrency=1 test/*.test.mjs` (about 2 s, under 100 MB).

## Behaviour

### Proposed routing during maintenance

| Request | Answer |
|---|---|
| `POST /eventsub` (any host) | Twitch handling below |
| `POST /polar/webhook` | Polar handling below |
| `/extensions/dimafx/internal/*` | DimaFX handling below (internal **and** public API address) |
| Host in `MM_MCP_HOSTS`, or path `/mcp…` | 503 JSON-RPC error `-32000`, `id: null`, `retryable: true` |
| `GET`/`HEAD` with `Accept: text/html` | 503 maintenance page, `Retry-After`, `no-store`, `noindex`, `default-src 'none'` CSP |
| Anything else (API, checkout, admin, OAuth, media) | 503 JSON `{ error, status, code: "MAINTENANCE", retryable: true, retryAfterSeconds }`; CORS only for `MM_CORS_ORIGINS` |
| WebSocket upgrade | 503, connection closed |
| `GET /__maintenance/health` | 200 `{ ok: true, abort: false }`, or 503 once the abort is latched |

Bodies are bounded (1 MiB Twitch and Polar, 64 KiB DimaFX, 16 KiB elsewhere; 413 past that). Header, request and keep-alive timeouts are 10, 15 and 5 s. `Retry-After` is retry advice only; no copy promises a return time or payment processing.

### Twitch EventSub

- Signature: `sha256=` HMAC over message ID + timestamp + raw body, constant-time compare; failure → 403.
- Timestamp: within 10 minutes; a retried notification (`Twitch-Eventsub-Message-Retry` > 0) up to 24 h only for the bot's durable types (`DURABLE_TYPES` = keys of `TWITCH_DOMAIN_EVENT_TYPES`, i.e. `isDurableTwitchEventsubType`). `test/twitch-sync.test.mjs` fails when the bot's list changes.
- Verification: 200 with the exact raw `challenge`, `text/plain`.
- **Stored before 204** (spool key = message ID): `PROTECTED_TYPES` (cheers, Bits use, subscriptions, `channel.chat.notification`, hype train and Creator Goal events, Bits-paid automatic rewards, extension Bits transactions, charity donations), `channel.chat.message` carrying `cheer` or a `power_ups_*` message type, every type in neither list (unknown), revocations and unknown message types. A redelivery of a stored ID → 204, not stored again.
- **Dropped with 200** (owner-accepted): `ORDINARY_TYPES`, counted per type in `counters.json`. No bodies, IDs or names are logged or counted.
- Not JSON, malformed body, missing message ID / subscription / event → 400.

### Polar

Headers `webhook-id`, `webhook-timestamp`, `webhook-signature` required; key = UTF-8 bytes of the secret; any matching `v1,` signature; ±5 min. Failure → 403. Every verified event is stored by `webhook-id` before 202; a redelivery → 202, stored once. Reconcile with [Polar delivery history](https://polar.sh/docs/integrate/webhooks/delivery) by the same `webhook-id`.

### DimaFX

- Every internal call needs `x-dimafx-service-token` or `Authorization: Bearer` (constant-time); otherwise 401.
- `GET`/`POST …/channels/:id/overlay-status` → 200 `{ data: { connected: false, maintenance: true } }`. Open panels poll every 5 s (`dimafx/panel.js` `refreshOverlayStatus`) and close checkout on `connected: false`; hidden panels re-check before any action.
- `POST …/items/:item/purchase` with `bitsTransaction`: same shape rules as `dimafx.route.ts` (verified channel, transaction ID, user, SKU, amount / in-development rules; bad → 400). Stored by transaction ID with binding `{ channelID, userID }`, then **503** `code: MAINTENANCE_RECEIPT_KEPT`, `retryable: true`, `Retry-After`. The panel keeps the receipt on 5xx; the EBS falls back to the public address, which must also reach this receiver; both land on the same entry. The same transaction ID with another channel or buyer is kept separately in `conflicts/`, never replaces the original, and answers 503 "retain this receipt". Recovery requires a replay consumer. If the viewer leaves before the EBS confirms the transaction, this spool has no receipt. Rehearse independent reconciliation before use.
- Free plays, credits, saved copies, `init` and everything else → retryable 503. Nothing else is stored.

### Spool, abort latch, counters

- Private disk directory (mode 700, owned by the receiver's user, not `/tmp`, `/dev/shm` or `/run`), with `pending/`, `replayed/`, `conflicts/`, `tmp/`. One file per provider ID; file names are HMACs, contents AES-256-GCM with the name and header as associated data. The 32-byte key lives in a separate private file (`MM_SPOOL_KEY_FILE`, mode 600) and never with the data. **Losing the key loses the spool**: back it up privately.
- Each `put` runs alone from the capacity check through the directory fsync. Temp file → fsync → hard link (never overwrites) → fsync directory. A duplicate is acknowledged only after its file and directory are fsynced again. A failed fsync is never acknowledged; the retry finds the file and syncs it.
- Bounds: 50 000 entries, 256 MiB, 1.5 MiB per encoded entry, 512 MiB free-disk floor (`MM_MAX_ENTRIES`, `MM_MAX_BYTES`, `MM_MIN_FREE_BYTES`). Full, `ENOSPC`, I/O error, unhealthy lock or any unexpected error on a protected route → 503 and the **abort latch**.
- Start-up refuses before listening when: the key does not decrypt `keycheck` (or `keycheck` is missing while entries exist), any entry fails to decrypt, a directory or secret file is readable by others, a secret is missing, or `lock.json` exists. A stale lock is **never taken over**: after confirming the old process is gone, run `maintenance-ctl unlock --spool DIR --confirm-stopped`. A failed heartbeat, or `lock.json` naming another instance, makes every later `put` fail closed.
- Stop the receiver before running `maintenance-ctl clear-abort --spool DIR --reason "…"`. This archives the persisted latch with a dated record. If the disk cannot persist the latch, an in-memory abort can be lost on restart. Treat any outage as a separate abort signal. `maintenance-ctl status` exits 2 while latched.
- `counters.json` (flushed every 5 s and on shutdown) holds drop, store, duplicate, conflict and rejection counts only.

### Replay contract

`replaySpool({ spool, consumer, verify })` (spool opened with role `replayer`, allowed while the receiver still runs) hands `pending/` entries in arrival order to `consumer.apply(envelope)` in process. `envelope.rawBody` is the exact verified bytes; `meta` holds the provider headers needed to rebuild the app's input. Twitch and Polar signatures are re-checked (not their timestamps); DimaFX receipts rely on the EBS verification plus the spool's authenticated encryption. `apply` returns `applied` or `duplicate`; anything else, a throw, a failed re-check or an unreadable entry stops the replay and leaves the rest pending, in order. After each success the entry moves to `replayed/` (fsynced). Unfiltered replay records `lastSeq` in `replay-cursor.json`. **The consumer must be idempotent by provider ID**: a crash between `apply` and the move re-applies the entry, and the live path may receive the same ID after cutover. A redelivery of an ID already in `replayed/` is acknowledged without storing it again. Nothing is reposted over HTTP. `createFakeConsumer()` is the test stand-in (unique index on source + ID, failure and crash injection).

### Writer pause contract

The file (`DIMA_WRITER_PAUSE_FILE`, written only by `maintenance-ctl pause …`) is `{ format: "dima-writer-pause/1", state: open|draining|paused, epoch, changedAt, reason, checksum }`, checksum = SHA-256 of the other fields' canonical JSON. Mount the parent directory read-only to each app so it sees file replacements. Provide a separate, writable acknowledgements directory. Epochs only increase (`max(previous + 1, now in ms)`).

An app's gate (`createWriterGate`):
- variable unset → refuse startup, including on rollback;
- set → closed when the file is missing, unreadable, malformed, has a bad checksum or unknown state, its epoch went backwards, or the last good read is older than 3 s. Only `open` allows **new** writes; `draining` lets running ones finish;
- `run(kind, fn)` wraps each write, lease claim or external send; refused writes throw retryable `WriterPausedError`;
- on transitions and periodic refresh it writes `DIMA_WRITER_PAUSE_ACK_DIR/<instance>.json` `{ instance, epoch, state, inflight, at }`, computed in the same synchronous step as the new state, so a write that started before the read is counted and one starting after it is refused;
- `waitForOpen()` is the startup gate: it keeps the process alive and returns only on `open`; `readiness()` gives 503 while not open.

Operator controller: `install` (only when no file exists; never over a corrupt one), `drain` (from open), `pause-when-drained` (draining → paused only when every expected instance acknowledged the current epoch, the matching state, `inflight: 0`, its own name, within 5 s and not in the future), `release` (draining or paused → open), `close` (emergency: always allowed, also over a corrupt or missing file). `pause status` lists blockers; `--assume-stopped` names must be among `--expect` and are reported.

## Exact enable and disable sequence (future; needs the owner's authorization and the repository workflow)

None of this has been applied. Names and paths are proposals; `<state>` = a private disk directory outside the repo, e.g. `/root/.local/state/mongo-maint/`.

**Before the date (released inactive, no behaviour change)**

1. `node bin/maintenance-ctl.mjs gen-key --out <state>/spool.key`; back the key up privately. Create `<state>/spool` (mode 700).
2. Write the Twitch, Polar and DimaFX secrets from the existing `dimabot/.env` / DimaFX env into mode-600 files without printing them, via the configuration workflow.
3. Prepare a reviewed first install for the receiver, with private networking and health check `/__maintenance/health`. The current helper has no receiver target and configuration changes require a running baseline. Verify the isolated receiver before routing.
4. `pause install --file <state>/writer-pause.json --reason "install"`; release the app hooks below with `DIMA_WRITER_PAUSE_FILE` and `DIMA_WRITER_PAUSE_ACK_DIR` set (state `open`: no behaviour change). Verify every expected instance acknowledges.

**Enable (window)**

1. Route `/extensions/dimafx/internal/*` on the internal address (`DIMABOT_INTERNAL_API_URL`, `dima-server:3000`) and the public API host to the receiver. Verify both paths and already-open panels. Rising poll counts alone cannot prove checkout is closed. Keep the public extension server available for receipt verification.
2. Route the EventSub host (`subscriptions.domdimabot.com` → `dima-bot:3333`) and `api…/polar/webhook` to the receiver. Confirm Twitch drop/protect counters move and `status` shows no abort.
3. Route the site, API and MCP hosts to the receiver (maintenance page and 503s).
4. `pause drain --reason maintenance`; repeat `pause status --expect api,bot,cron,…` until drained (in-flight EventSub handlers, leases, AI/TTS usage, credit grants and shutdown flushes finish); then `pause pause-when-drained …` and `pause status` again to see every instance acknowledge `paused`.
5. Confirm quiescence at the database (separate read-only check: no application operations or opcounter changes). Only then continue with the migration steps.
6. Throughout: `maintenance-ctl status` exit 2 (abort latched) means abort the migration per the runbook.

**Disable (reopen, in this order)**

1. Keep the apps paused while switching and validating every client. Follow the runbook decision clock. Record the authority decision before enabling destination TTL or any application or replay write. Verify all indexes. On any abort or unresolved conflict, keep the pause. A later rollback to local is unsafe after remote commitment, writes, replay or expiry.
2. Permit only the chosen replay path and required payment consumers. Reconcile all sources through a recorded queue position. Require zero unresolved conflicts, zero pending entries and no replay errors. Only unfiltered replay updates the shared cursor. Check pending entries directly even after a cursor update.
3. Only after reconciliation, use `pause release --reason "cutover decided"`. Resume each worker once.
4. Route EventSub and Polar back to the apps. Replay again for anything that arrived in between; confirm the receiver's counters stop moving and `pending` stays empty (last handoff).
5. Route the site, API and MCP hosts back.
6. Route the DimaFX internal and public paths back last (checkout reopens).
7. Stop the receiver with SIGTERM (releases its lock). Keep the spool and key private for at least seven days.

**Abort before commitment**: keep routes on the receiver, `pause close` if unsure, roll back per the runbook, replay to the local database, then the disable steps above.

## Future app hooks (not implemented here)

| Where | Hook |
|---|---|
| `dimabot/src/server/index.ts` | `gate.start()` + `waitForOpen()` before `getDragonflyClient`/`getMongoDBConnection`, so `initializeOAuth`, `QdrantStartUp`, `getTwitchAccountsFromDB`, `startSiteAnalytics`, clip/TTS queue `init`, `releaseStaleProcessingLocks`, `reconcileLiveSessionsOnStartup`, `startGrowth`, `startDesktopAiRuntime` and `startSiteAgentRuntime` never run while paused. SIGTERM handler: skip `overlayUsage.endAll`, `petUsage.endAll` and `closeGrowth` writes unless `gate.allowsWrites()`. |
| `dimabot/src/bot/index.ts` | Same startup gate before Mongo; `startAstTimerScheduler`, `startKeywordCacheSubscription`, `startBotRuntimeMetricsLoop`, `twitchEventsub()` listen and `ensureAstCatalogVectors` after it; the same SIGTERM rule. |
| `dimabot/src/bot/eventsub.twitch.ts` | Wrap the async `handleEvent` that runs after the 204 in `gate.run`, so a drain waits for it. |
| `dimabot/src/utils/databases/mongodb.database.ts` | `autoIndex`/`autoCreate` off unless the gate is open (Mongoose index builds are writes). |
| `cron-go-trio/cmd/cron`, `internal/core` | Go port of the gate (same file format; `encodeState` output is the test vector): supervisor waits before starting children; `internal/core/mongo_indexes.go` index creation and each `core.Run` lease claim go through it; one ack per worker (`cron.<name>`). |
| API readiness | `saas-ops` health uses `/config/site/analytics`; keep it available internally with HTTP 200 without starting application work. Also require a fresh acknowledgement of the current pause epoch. |
| Replay consumers | Twitch: rebuild the producer input from `meta` + `rawBody` and call `ingestDomainEvent` (dedupe by `sourceEventId` = message ID, `staleRetry: true`); revocations → `revocationHandler`. Polar: `ingestDomainEvent(DOMAIN_EVENT_PRODUCERS.polar, { webhookId, event })` after `validateEvent`-equivalent parsing. DimaFX: the purchase route's `DimafxTransactionClaim` upsert by `_id = transactionID` and `materializeBitsClaim`. Each must be confirmed idempotent against the real database. |
| `dimadb`, scripts, consoles | Block writes or stop them; they have no gate. |

## Limitations and open points

- The replay contract stops on unknown outcomes. Implement explicit reconciliation for revocations, foreign shared chat, paid chat and types without a journal producer. Normalize anonymous chat notifications as the live handler does. Decode Polar payloads using the SDK inbound schemas after signature verification. Resubmitting an old webhook to the live endpoint can fail its timestamp check.
- The [receipt fixture](../mongo-rehearsal/receipts.mjs) uses a private HTTP listener to test the compiled DimaFX make-good route. Real replay needs in-process fulfillment while the public API is paused, plus tests for playable items and all pending states.

- **No full writer pause can be claimed.** Only code wrapped by the gate pauses. Unwrapped Mongoose calls, Go workers without the port, `dimadb`, `mongosh` sessions and scripts keep writing; quiescence must be proven at the database.
- One receiver per spool. After a crash it will not restart until an operator unlocks it; meanwhile NPM returns 502 and Twitch and Polar retry. Repeated EventSub failures can make Twitch revoke subscriptions, so receiver downtime must stay short and be watched.
- Routing the internal address: `dima-server:3000` is the API container's name. Prepare an explicit DimaFX upstream switch for both the internal and fallback addresses. Keep the API baseline container available to the configuration helper.
- Dropped ordinary events are gone: follows, raids, chat, polls, predictions, ad breaks, stream online/offline (stream sessions need reconciliation), and channel-point redemptions, which stay unfulfilled in Twitch's queue. Owner decision.
- Answering a verification challenge enables that subscription. None should be created while the bot is paused.
- Drop-count dedupe is in memory (a restart can count a retry twice); counters can lose up to 5 s of counts on a crash (counts only, never stored deliveries).
- Protected Twitch types that are not durable in the bot (`extension.bits_transaction.create`, Bits-paid automatic rewards, charity) accept only the 10-minute window, like the bot. The bot does not subscribe to them today; if stored, they are for reconciliation.
- DimaFX free plays, credits and saved copies are refused during maintenance; the panel shows its own retry text. Whether a late replayed Bits receipt plays or becomes credits is the app's decision in `materializeBitsClaim`.
- Timestamps use the host clock.
- Before production use, complete the application hooks, Go gate, paused readiness checks, durable consumer integration, route rehearsal and timed recovery for all clients. The isolated checks in [mongo-rehearsal](../mongo-rehearsal/) exercise only selected paths.
