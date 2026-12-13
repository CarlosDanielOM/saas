# dima-growth

Private first-party product analytics in Go and PostgreSQL. It receives pseudonymous metadata and exposes summaries on the private `databases` network. It has no public port. The TypeScript event library is not connected to producers yet. Enrollment, experiments and a user-facing UI are future work. The app runs locally and connects to a dedicated UTF8 database on private PostgreSQL through `DATABASE_URL` with TLS required. The former local database is retained for rollback.

## Contract

- `GET /health` checks database readiness. `POST /v1/events` requires the ingest bearer key and JSON `{"events":[...]}`. `GET /v1/summary?days=N` and `GET /v1/wrap?year=YYYY` require the separate read bearer key. Wrap also requires one `X-Creator-Ref` header. `DELETE /v1/creator` takes one `X-Creator-Ref` header, no query or body, and a separate `GROWTH_ERASE_KEY` bearer key. Without that key erasure is unavailable. Keys must be distinct printable ASCII strings of 32–512 bytes without spaces. Summary defaults to 30 days and accepts 1–1,827, clipped to the retained UTC dates. Wrap is bounded by the configured retained dates.
- Each event has a 32-character lowercase hex `event_id`, RFC 3339 `occurred_at` and `type`. Times are normalized to UTC microseconds. Timestamps outside the five-year window or over five minutes ahead are rejected. Batches contain 1–100 events and at most 64 KiB, and are atomic. Retrying the same ID and normalized content deduplicates. Changed content or an anonymous ref linked to a different creator conflicts.
- `visit` requires `anon_ref` and `source`, optionally `campaign`. `signup` requires `creator_ref`, optionally `anon_ref`. `link` requires both refs. `module_used` requires `platform`, `channel_ref`, `scope` and `module`, optionally `creator_ref`, `stream_ref` and integer `count` (default 1, maximum 1,000,000). `stream_ended` requires `platform`, `channel_ref`, `stream_ref`, `scope` and `stream_seconds`, optionally `creator_ref`. Record one end per platform, channel and stream. Its `occurred_at` is the end timestamp, so its duration belongs to the UTC year in which the stream ends. The server rejects unknown fields and values. See [event.go](event.go) for the closed lists and campaign slug rules.

### Typed activity

Each optional field belongs to one module. Quantities are positive JSON integers for the whole event. The engine adds each quantity once even if `count` exceeds one.

| Module | Fields |
|---|---|
| Commands | `command_kind` is `custom` or `built_in`. |
| Speech | `tts_characters` counts 1–1,000,000 Unicode code points. `voice_tier` is `standard` or `ai`. |
| Overlays | `overlay_seconds` is 1–86,400. |
| Moderation | Supply `action`, `reason`, `initiator` and `outcome` together with a count of one. |

Moderation actions are `ban`, `timeout`, `message_deleted` and `attack_mitigated`. See [measurements.go](measurements.go) for the allowed reasons and initiators. Only send `outcome=applied` when the action took effect. Exclude already-banned, failed and unknown outcomes. Counts describe actions. They cannot establish unique accounts or confirm whether an account is a bot.

`stream_seconds` is 1–604,800. Stream ends contribute to stream time and identified streams without increasing module activity. Command and voice tier totals sum `count`. Global summaries include unlinked ecosystem activity. Creator recaps include only attributed events. Both use a consistent snapshot. Existing v1 events keep their original retry fingerprints.

### Shared client

The [TypeScript library](../dimabot/src/utils/growth/index.ts) has no live callers yet. Pass `GROWTH_URL`, `GROWTH_INGEST_KEY` and a separate, stable `GROWTH_HMAC_KEY` to `growthConfigFromEnv`. Give only the deletion caller `GROWTH_ERASE_KEY`. Never use the read key in a producer. Use `ids.streamEndedEventId` for stream ends and a distinct logical receipt for every other event, including different effects from a single command.

`submit` validates synchronously and queues a snapshot in memory. Batches respect both server limits. Transient errors have bounded retries, and conflicts are isolated by splitting the batch. Monitor `stats()` for drops. A process crash can lose queued events. Use `close` to flush before exit and use a durable source for events that must survive a restart. Await `eraseCreator` directly and handle errors before treating account deletion as complete.

## Identity, privacy and measurements

All refs are 64 lowercase hex characters and must be stable pseudonyms, never raw IDs. Producers should use a secret keyed hash with separate domains for anonymous visitors, creators, platform-qualified channels and platform-qualified streams, and use the same convention wherever a ref is joined. Keep the key outside events and logs. A signup or link containing both refs associates one anonymous ref with one creator. A creator may have multiple anonymous refs. This format is validated, but the service cannot verify how a producer derived a pseudonym.

Send no usernames, IP addresses, URLs, referrers, chat, viewer data, secrets or other free text. Sources and modules are allowlisted. Campaigns are bounded slugs and must not encode personal information. Summary returns aggregate counts, without refs or campaign text. Wrap returns activity for the supplied creator ref, so read-key access must remain private.

Summary uses a rolling UTC window. Adoption counts distinct active creators and platform-qualified channels. Module counts are distinct channels per module, and `creators_3plus` counts creators using at least three distinct modules in the window. Authorized and ecosystem channel counts can overlap. Wrap returns the retained window bounds, 12 monthly totals in January–December order, busiest day, longest streak of active dates, top module and platform counts. The window bounds describe retention, without guaranteeing collection coverage. Wrap groups creator-attributed activity by UTC date, module and channel. Identified streams are counted once per creator, platform, channel and UTC year.

The funnel is ordered visit → signup → activity and starts with distinct anonymous visitors. The signup step counts creators whose earliest stored signup falls in the window and has a linked in-window visit at or before signup. The final step counts those creators with activity at or after signup in the window. Attribution uses the earliest qualifying visit (first touch). Signups without a qualifying visit are reported separately. The visitor step counts anonymous IDs and the other steps count creators. Several anonymous IDs can belong to one creator. Source visitor counts can overlap across sources.

Erasure deletes the creator’s events, wrap data and identity links, plus visits from linked anonymous visitors. It stores hashes of the creator and linked visitor refs to suppress replay. Ingestion involving those refs conflicts while the hashes are retained. The hashes expire after five years, so replay suppression is not permanent.

Internal events, identity links, daily activity and identified stream records share a rolling five-year window of UTC dates from first deployment. Stream records expire by last active date. Cleanup runs at startup and hourly. The future 90-day Pro display limit belongs in the user-facing API. Never expose the private read key to a browser. Cleanup runs in bounded batches, so deletion can lag.

## Tests and release

Run `go test ./...` from this directory. The annual PostgreSQL test requires the disposable release environment and otherwise skips. For the optional annual check, create `../tmp/growth-fixtures/` and run `CGO_ENABLED=0 go test -c -o ../tmp/growth-fixtures/growth.test` here, then pass `--fixtures tmp/growth-fixtures` to the growth verify command from the repository root.

See the [growth first-install and release workflow](../ops/README.md#growth-first-install-and-releases) and [host resource and delivery rules](../AGENTS.md#production-host--delivery-workflow).
