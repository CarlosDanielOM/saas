# Qdrant 1.17 → 1.20 move (2026-11-23)

**Status: live since 2026-11-24 00:05 UTC (code `a7c4ec74`, checks `8ea4e2e1`).**

The owner approved moving DomDimaBot's Qdrant from the `qdrant` 1.17.0 container on `databases` to a dedicated Qdrant 1.20.2 server at `10.10.0.22:6333` (API key required). A 1.17 snapshot cannot be restored into 1.20, so:

- **chat logs start from zero** on the new server;
- **memories are rebuilt from Mongo** with `resync_ai_memories.script.ts --execute`;
- the old `qdrant` container stays running and untouched (rollback target, nothing deleted).

## Owner decisions implemented

| Area | Decision | Where |
| --- | --- | --- |
| Chat collection | 1024 Cosine, `datatype: turbo8`, `memory: cached`, no quantization; `m: 0`, `payload_m: 16`; indexes `channel_id` (tenant), `timestamp` (integer), `message` (text, multilingual, lowercase, English + Spanish stopwords, BM25, cached), `username`/`user_id`/`language` (keyword, cold). No `channel`/`channel_name` index; `channel_name` stays in the payload. | `dimabot/src/utils/qdrant/collections/twitch/message.qdrant.collection.ts` |
| Memory collection | Same vectors and HNSW; indexes `channel_id` (tenant), `status`, `subject_scope`, `content`/`summary` (text, multilingual, lowercase, English + Spanish stopwords, BM25). Point IDs unchanged (stored on each Mongo memory). | `memory.qdrant.collection.ts` |
| Index bug | `tokenizer` was passed beside `field_schema: 'text'` and dropped by the client; every index now sends its parameters inside a `field_schema` object. | `functions/collections/create.collecion.ts` |
| Chat point ID | Twitch EventSub `message_id` (UUID), also in the payload as `message_id`, passed from `handlers/message.handler.ts` through `storeChatMessageEmbeddingBatched` and `EmbeddingBatcher`. A non-UUID ID is not stored (one bad ID would fail a whole batch). The deprecated single-message writer was removed; its only user, the smoke script, writes and deletes its own UUID point. | `functions/chat_logs/chat_log_point.qdrant.ts`, `store_chat_log.qdrant.ts`, `classes/embedding_batcher.class.ts` |
| Chat window | `scroll` with `order_by` on `timestamp` (one exact `count` first). | `functions/chat_logs/retrieve_chat_window.qdrant.ts` |
| Combined search | One `query/batch` request: the meaning search (cut at its minimum score), BM25 per text field with `params.idf.corpus` = the channel (1.19 per-tenant IDF), and the BM25 hits re-scored by the query vector. Merged with RRF (k = 60) in code; every item keeps its cosine `score`. | `functions/hybrid_search.qdrant.ts` |
| Chat context | Thresholds unchanged (0.75, fallback 0.69); BM25 on `message`; dedupe by text and per-tier limits kept. | `retrieve_chat_context.qdrant.ts` |
| Memory context | Minimum cosine unchanged (explicit 0.55, passive candidate 0.45); BM25 on `summary` + `content` (their best rank counts as one keyword list); `isPassiveMemoryRelevant` is now: cosine ≥ 0.72, or ≥ 0.45 and in the BM25 results. Filters `channel_id`, `status: confirmed`, `subject_scope` kept. | `retrieve_memory_context.qdrant.ts`, `utils/ai/memory/memory_relevance.ts` |
| Client | `@qdrant/qdrant-js` 1.20.0; `search`/`queryPoints`/`scrollPoints` fallbacks removed. | `dimabot/package.json` |
| Retention | New `chat-log-retention` cron worker, daily at 00:00 UTC: facet `channel_id`, resolve tier, count then delete `timestamp < now − days` (free 15, premium 45, pro 120), one JSON log line per channel. | `workers/chat_log_retention.worker.ts`, `functions/chat_logs/chat_log_retention.qdrant.ts` |
| Retention tier | Highest tier among Polar subscriptions that have not ended (active, trialing, past due without `ended_at`, canceled inside the paid period); product decides the tier, so pro → premium applies at once. All pages are read; a user without a linked customer is looked up by `external_customer_id`. Unknown user = free. Mongo or Polar errors (or a malformed page) skip the channel. | `getChatRetentionPlanTier` in `utils/billing.ts` |
| Monitoring | `dima-analytics` scrapes the new server through `QDRANT_URL`/`QDRANT_API_KEY` (configuration only). | `dima-analytics/.env` |

## Choices made where the brief left room

- **Chat window above the limit.** The only caller, `buildStreamSummaryContext`, summarizes a whole finished stream and then samples the beginning, middle and end of what it receives. Neither "oldest" nor "newest" matches that, and the old ID-order scroll happened to give a random spread. So when a window holds more than `limit` messages it is split into up to 12 equal time slices; each slice is counted and gets an equal share of `limit`, with what quiet slices cannot use going to busier ones (so exactly min(limit, stored) messages come back and the summary's 30-message threshold still sees a bursty stream). Each slice gives its oldest messages, the last slice its newest, so the end of the stream is included. The stream summary's private copy of the window scroll was removed; it now calls the shared function.
- **Keyword-only hits.** A BM25 hit that is not in the meaning results gets its cosine from the re-scored list. It is kept only if that cosine reaches the same threshold, so BM25 re-ranks and can add hits beyond the meaning search's top-N, but never adds an item below the cosine thresholds.
- **One request for both chat passes.** The meaning search runs once at the lower (fallback) threshold; results above the primary threshold are the same prefix the old first query returned, so the passes are decided in code.
- **Stopwords on the memory text indexes** (not in the brief). Without them a shared "the" or "de" made almost every memory a keyword match, which would have let every passive memory from cosine 0.45 through instead of 0.72. The old word-overlap rule also ignored such words.
- **Stored plan for retention.** `plan_tier` never counts on its own when Polar set it (`polar_plan_event_key` present), so a downgrade on a live subscription applies at once even if Mongo is stale. A paid plan Polar never set (legacy or manual grant) still counts while valid, combined with Polar by taking the higher tier.
- **Collections at startup.** An existing collection is left alone; one that is empty but missing indexes (an interrupted creation) gets them; one with data and missing or different indexes is reported as an error.
- **Catch-up run.** The worker records the last completed UTC day in Valkey (`worker:chat-log-retention:last-completed`, 8 days). On start it runs at once when today's run has not completed and fewer than three were started today (`worker:chat-log-retention:attempts:<day>`), so a restart during the nightly run finishes it. The first start after the deploy therefore runs once at deploy time; chat logs started empty, so it deletes nothing.
- **Registry test.** `cron.index.test.ts` already failed on master (it did not list `tts-usage`); it now lists all 28 workers.
## Pacing review (`chat-log-retention`)

| Pause | Why | Decision |
| --- | --- | --- |
| Until the next 00:00 UTC | Future-due work. The loop wakes at most every 60 s so its health card stays current, never before midnight. | Keep |
| Between channels in a run | Ready work; each channel is one bounded pass, with a yield only. Polar is asked one channel at a time (15 s timeout). | No sleep |
| After a failed channel listing | Qdrant unreachable; retry the listing after 60 s. | Keep |
| After a Polar 429 | Polar's rate limit; wait 60 s before the next channel (the limited channel is skipped for the night). | Keep |
| Watchdog | 5 minutes per pass (one channel: count, Polar lookup, filtered delete). | Keep |

A restart during a run starts the run again (idempotent), at most three runs per day.

## Reviews

Gemini 4 Neon and GPT-6.2 Sol (fast) reviewed the first version independently. Fixed from their findings: memory text indexes without stopwords (Neon); stale Polar-set `plan_tier` holding back a downgrade (both); unlinked Polar customers and first-page-only subscription lists (Sol; Neon on paging); partially created collections accepted on restart (both); uneven streams under-filling the summary window and missing its end (both); facet listing capped at 10,000 channels and a restart dropping the night's run (Sol); `shared-chat-origin.mjs` and `pet-runtime` fixtures using non-UUID message IDs and the old `/query` path (Sol); batcher accepting non-UUID IDs from direct callers, `with_payload` inside prefetches, startup miscounting existing collections, loose score slack in the integration check, rollback note (Neon). Not changed: `--once` runs one channel (documented in the worker), the pre-existing unused `language` variable.

Second round (both, on `b2cd21a5`), fixed in the next commit: malformed Polar pages (`max_page: null`, empty subscription objects) now throw instead of reading as free; existing indexes must match their functional settings (tokenizer, BM25, stopwords, tenant flag), not just the type, and an unknown point count is never treated as empty; the newest-first read applies to the last slice that holds messages; a run start is counted before the channel listing; a run that skipped channels is not marked complete; startup reads the clock once; facet paging uses Qdrant's raw values and stops when nothing new comes back; Polar is asked by external ID and by linked customer (merged, as account cancellation does) and a 429 pauses the next channel by 60 s; the cron check now proves both startup paths (catch-up on fresh Valkey, waiting when today's run completed), a second facet page, a second Polar page, an unlinked paid user and a stale Polar-set plan.

## Verification before the cutover

- Unit tests (`node --test`, 46): tier resolution (past due in the grace month, paid again, ended, pro → premium, stale Polar-set plan, canceled in period, manual plan, unlinked customer, all pages, Polar error), merge/threshold/RRF, chat window slices and quotas, collection creation and completion, retention steps, chat point IDs, worker registry and loop: all pass. Existing `polar_billing_events`, `ai.tools_disabled`, `chat_context` tests: 138/138 pass. `tsc --noEmit` clean.
- `ops/checks/qdrant-integration.mjs` against a disposable `qdrant/qdrant:v1.20.2`: 7/7 groups (layout, UUID IDs through the batcher, combined search thresholds/fusion/dedupe, per-channel BM25 statistics, ordered and spread chat window, memory passive/explicit/scope rules including a stopword-only overlap, retention per tier).
- Local runs of the worker entry against disposable Qdrant, Mongo and Valkey: one JSON line per channel, run finished; a second start waits for 00:00 UTC; with the completed-day key removed it catches up at once.

## Cutover evidence (2026-11-23/24, UTC)

Old server before the move (read-only count, 23:20): `twitch_chat_logs` 1,112,445 points (dropped as decided), `twitch_channel_memories` 5,404 points; Mongo had 5,644 memories, 5,404 confirmed in 135 channels, 81 without `qdrantPointID`.

1. **Collections** created on the empty 10.10.0.22 at 23:46 with `create_qdrant_collections.script.ts` (key read from its file); `GET /collections/{name}` matched the definitions (turbo8 + cached vectors, `m` 0 / `payload_m` 16, no quantization, the listed indexes and parameters).
2. **Configuration** (same images, new `QDRANT_HOST`/`QDRANT_API_KEY`, or `QDRANT_URL`/`QDRANT_API_KEY` for analytics), each with `--check ops/checks/qdrant-server.mjs` passing: `cron-f91f1942c4ba` 23:47, `api-1e6486ad70a7`, `bot-ecc5d7a2f625`, `analytics-2e3b4490daf5` 23:49. `config-plan` showed only those variable names changed. The key file was shredded after the checks.
3. **Code releases** (built from the worktree, `a7c4ec74`):
   - `cron-ae3cf78670f9`: `chat-log-retention.mjs` 4/4 and `ai-chat.mjs` (cron) passed; deployed 00:01. 27 workers started. The first retention run (catch-up, 00:01) covered 4 channels: all free, 0 deleted, 0 skipped (Polar lookups by external ID and customer worked).
   - `api-4fde07d90a86`: `ai-chat.mjs` and `pet-runtime.mjs` passed; deployed 00:03. Startup: `created 0, skipped 2, failed 0` (existing indexes validated).
   - `bot-b2751b8b53c4`: `ai-chat.mjs` and `shared-chat-origin.mjs` passed; deployed 00:05.
   - Between the configuration switch and the code release the old bot wrote 207 chat points with numeric IDs (no `message_id`); they read fine and age out with retention. Every point after 00:05 has a UUID ID equal to its `message_id`.
4. **Memory resync** `docker exec dima-cron node dist/scripts/resync_ai_memories.script.js --execute`, 00:05:27–00:51:51: `synchronized=5645, failed=0`. Afterwards Qdrant held 5,405 memory points = 5,405 confirmed memories in Mongo (one was confirmed during the run); no memory lacks `qdrantPointID`. `lfm2.5-embeddings` memory: 2.266 GiB before, peak 2.289 GiB (1,377 samples, limit 7 GiB) while it served live chat at ~500% CPU.
5. **Verification**: `ops/checks/qdrant-live.mjs` in `dima-cron` (00:52): newest 50 chat points all UUID + `message_id`; chat window on the busiest channel 382 stored, 250 returned in order; combined chat search high pass, cosine 0.918 with a keyword match; memory recall found the queried memory in passive (via keyword match, cosine 0.632) and explicit mode, same channel only. `dima-analytics` stored `qdrant collector_up=1` every 30 s since 23:49:38. api, bot and cron logs from 00:05 to 00:53 had no Qdrant errors (console and Valkey error logs; the only new error entries were `ai_usage_backfill` "Usage history is too large", unrelated). A stream summary right after the switch built its context from 26 messages, since chat logs only start at 23:48.

The old `qdrant` 1.17 container was left running and untouched.

**Check fixtures and the dev user.** Since agents run as `dev` (2026-11-21), `saas-ops verify` copies fixtures into the candidate owned by uid 1000, and the capability-less container root cannot create files in `/tmp/saas-fixtures`. Checks that write there fail with `EACCES` (seen with `ai-chat.mjs`; `shared-chat-origin.mjs` and others write the same way). This release used staged copies writing their call log to `/tmp`; `chat-log-retention.mjs` writes to `/tmp/chat-log-retention`. The general fix (copy fixtures owned by root, e.g. a tar stream with owner 0) belongs in `ops/saas_ops.py` and is not part of this change. It landed on 2026-11-24 (branch `saas-ops-fixture-perms`): fixtures now arrive owned by the candidate's own user, so checks may write into `/tmp/saas-fixtures` again and staged copies are no longer needed.

**Going back.** The 1.20 code needs the 1.20 server. To return to 1.17: `scripts/saas-ops rollback` the three code runs above (old images, still on 10.10.0.22, which they read fine), then make a new configuration change pointing `QDRANT_HOST`/`QDRANT_URL` back at `qdrant`. The configuration runs' own rollback is refused once a newer release replaced their container. Memories created after the switch exist only on the new server.
