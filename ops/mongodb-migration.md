# Offline MongoDB migration handoff

**Completed 21 December 2026 at 12:48 UTC.** Remote MongoDB is authoritative for the API, bot, cron and analytics. The private execution sheet records the verified copy, restored routes and monitoring checks. Keep the old application database isolated and the immutable backup for at least seven days. The local server still hosts other databases. Recover on the remote server and reconcile all subsequent writes before considering a switch back. The steps below document the completed move. Reading this file grants no production permissions.

**Proposed window · 05:00–05:30 America/Phoenix (12:00–12:30 UTC).** Budget 30 minutes including recovery. Under 15 minutes is an unmeasured goal. This slot looked quiet over six days of bot telemetry. Recheck recent half-hour EventSub counts alongside bot uptime, active channels, scheduled jobs and payments. Missing telemetry is unknown activity. Defer if busy.

**Owner decision · 21 December 2026.** For this move the owner authorized direct, unencrypted MongoDB traffic over the Hetzner private network from `10.10.0.10` to `10.10.0.21:27017`. SSH access is unnecessary for this path. Use the explicit `--private-network` option for the destination check. Verify the private route, authenticated single primary, advertised address, `authSource=admin` and `replicaSet=rs0`. Omit TLS options in private-mode URIs. The network carries readable application traffic and provides no certificate-based server identity. Never fall back automatically from TLS. Keep backups encrypted. Enable verified TLS and test all clients when the laptop agent is available. All other readiness and recovery requirements remain in effect.

## Copyable prompts

**Preparation**

> Astra, read /root/saas/AGENTS.md and /root/saas/ops/mongodb-migration.md. Prepare the migration with Opus and Neon in parallel. Build and rehearse the tooling in isolation. Return measured timings, the execution sheet, recovery steps and blockers. No production changes, copying live data, scheduling or cutover.

**Execution**

> Astra, execute the rehearsed plan in /root/saas/ops/mongodb-migration.md for [YYYY-MM-DD, Phoenix] using [reviewed execution sheet and revision]. Recheck prerequisites before maintenance. Run the clock, control production, coordinate Opus and Neon, and recover according to whether remote writes have begun. Report results. Do not expand scope.

## Who does what

Read [AGENTS.md](../AGENTS.md) and each affected project guide. Check `node scripts/agent-limits.mjs`, host load, memory and the live T3 model catalog. Use the named models and settings from the guide. Start separate tasks with these briefs and the shared scope below. Point Neon explicitly to Polar Usage Events, UI rules and Cron Workers in the guide. Include “Do not end your turn while a command is still running.” No nested agents.

| Owner | Before downtime | During maintenance |
|---|---|---|
| GPT-6.3 Astra | Own the data tools, inventory, timing, integration and rehearsal. Resolve review findings and record the recovery deadline. | Sole production operator. Run one step at a time. Watch time, resource use, logs, backup progress and every writer. Announce each decision. |
| Claude Opus 5.5 | Prepare the maintenance page, independent webhook handling and writer pause/resume behavior. Hand back patches, test evidence and the exact enable/disable sequence. | Watch ingress, signatures, drop counts and protected receipts read-only. Report anomalies immediately. |
| Gemini 4 Neon | Review the plan before implementation. In a separate fresh task review the actual diff, tests and rollback. Challenge data consistency, failure cases and timing. | Independently compare redacted evidence and remaining time with the execution sheet. Flag any reason to abort. |

Use separate worktrees for overlapping edits. Only Astra deploys, commits or changes production. After Neon's plan review, Astra and Opus can implement in parallel. Then run the diff review and, for non-trivial UI, the GPT-6.1 Terra accessibility review on priority. During downtime the observers report in parallel without blocking Astra. Astra sends the owner a brief update at each decision and immediately on any failed check. Serialize heavy jobs, transfer, restore, verification and helper operations. Keep at least 3 GB available and follow the host stop rules. Never spend the recovery margin waiting for an agent.

## Scope and baseline

Use the existing hosts for one offline copy. Skip dual writes, change streams, local replica conversion and new paid infrastructure. Recheck these observations before rehearsal and again before maintenance.

| Item | Observed on 20 December 2026 |
|---|---|
| Source | Standalone MongoDB 8.2.6, container `mongodb`, Compose owner `/root/databases/docker-compose.yaml`, bind `/root/databases/mongo_data` → `/data/db` |
| Destination | `10.10.0.21:27017`, MongoDB Community 9.0.8, one primary in `rs0`, no failover. Authentication enabled, TLS unset, application database absent |
| Move only `domdimabot` | About 1.18 GB logical, 2.43 million documents, 131 collections and 477 indexes, including 46 automatic expiry (TTL) and 53 unique secondary indexes |
| Exclude | `openclaw`, `sam`, `sam_trading`, system databases, source users and roles. Keep the local server available for its other databases. Leave PostgreSQL, HAProxy and Valkey configuration alone. |

## Preparation checklist · isolated work only

Use read-only production inventory. Build and test against disposable resources. Design the live changes below without applying them. When handing off, distinguish rehearsal results from production evidence.

### Establish the maintenance behavior first

These are requirements for future work. The current [bot startup](../dimabot/src/bot/index.ts) connects to MongoDB before serving Twitch. Stopping the bot alone would also stop its webhook.

- [ ] Prepare an independent receiver that survives bot and API replacements. Rehearse routing and restoration for the site, API, MCP, Twitch and Polar. Cover direct internal calls too. If NPM changes are needed, follow the [edge proxy procedure](README.md#edge-proxy-npm-notes). Show the maintenance page, return a retryable maintenance response on ordinary APIs, block new checkouts and drain existing requests, WebSockets, handlers and jobs.
- [ ] **Twitch** · Preserve the [EventSub handler's](../dimabot/src/bot/eventsub.twitch.ts) raw-body signature, timestamp and replay checks on `POST /eventsub` (bot port 3333). Reject invalid requests. Return HTTP 200 with the exact raw challenge for verification. The owner accepts returning 200 and discarding ordinary notifications only during maintenance. Count drops by type without logging bodies. Preserve revocations for reconciliation. Route Bits, cheers, subscriptions and any possible paid events to protected handling. See [Twitch webhook handling](https://dev.twitch.tv/docs/eventsub/handling-webhook-events/).
- [ ] **Money** · Keep signature checks for [Polar](../dimabot/src/server/routes/webhooks/polarsh.webhook.ts) at `POST /polar/webhook`. Acknowledge protected deliveries only after durable storage independent of the migrating database. Verify bounded, encrypted storage, restart survival and idempotent replay by provider ID to the chosen database. On storage failure return 503 and abort the migration. Reconcile [Polar delivery history](https://polar.sh/docs/integrate/webhooks/delivery) by `webhook-id`.
- [ ] **DimaFX** · Close the store before draining, including already-open panels. Test [both the internal API and public fallback](../dimafx/server/src/services/dimabot-client.ts). Preserve in-flight [Bits receipts](../dimafx/server/src/routes/extension.routes.ts) by transaction ID and verify [fulfillment](../dimabot/src/server/routes/dimafx.route.ts). Return retryable 503 JSON for temporarily unavailable fulfillment. Test recovery even when the buyer closes Twitch before retrying. No cutover without a proven recovery path.
- [ ] **Writers** · Prepare a restart-safe pause that defaults to closed on uncertainty, including startup side effects, timers, queues and automatic index creation. Drain the [API](../dimabot/src/server/index.ts), bot and [Go supervisor and workers](../cron-go-trio/internal/registry/registry.go). Account for async handlers that already sent 204, jobs holding leases, pending AI/TTS usage, credit grants and external sends. Drain shutdown writes, including growth outbox flushes. Inventory console connections, scripts and other clients. Never flush queues or start duplicate consumers.

### Prepare the transfer

- [ ] Read `~/.local/state/db-admin.README.md` privately. Verify the authorized transport and the address advertised by `rs0` before sending data. Outside the private-network exception above, require verified TLS. Plan a scoped app account and a separate monitor with `clusterMonitor` on `admin` and `read` on `domdimabot`. Test Node/Mongoose and Go driver compatibility, permissions, transaction behavior, reconnects and latency. Reject wrong server identity. Keep secrets, receipts, dumps and customer data out of Git, logs, command arguments and chat.
- [ ] Pin the same [compatible Database Tools](https://www.mongodb.com/docs/database-tools/mongorestore/mongorestore-compatibility-and-installation/) release for dump and restore. Use individual BSON files for the 8.2 → 9.0 transfer. Exclude automatic metadata/index restore, cross-version archives, oplog replay and raw database files. Recreate reviewed collection options, validators and indexes separately, including empty collections. See [MongoDB restore rules](https://www.mongodb.com/docs/database-tools/mongorestore/mongorestore-behavior-access-usage/).
- [ ] Test how to prevent [TTL deletion](https://www.mongodb.com/docs/manual/core/index-ttl/) throughout the snapshot and comparison. A source-wide write lock or TTL change affects other databases. Review its scope, privileges, maximum duration, emergency release and restoration before use. Wait for any active expiry pass to finish and recheck after any restart. Defer destination TTL activation until the cutover decision. Verify the planned definitions even if their creation is deferred. Record original settings. Abort on unaccounted writes, deletes or schema drift.

### Map the clients

| Helper target | Setting and verification |
|---|---|
| `api`, `bot`, `cron` | [Shared environment](../dimabot/docker-compose.yaml) with `MONGO_URI` in `dimabot/.env`. Keep the API's internal `/config/site/analytics` probe available. Block startup jobs and [Go index creation](../cron-go-trio/internal/core/mongo_indexes.go) until released. |
| `analytics` | Prepare a reviewed automated change to generated `MONGO_METRICS_URI` within the authorized migration. [Its guide](../dima-analytics/AGENTS.md) forbids hand edits and rerunning bootstrap. Verify Mongo collector samples and channel lookups separately from PostgreSQL health. |
| `dimadb` | Inspect [saved connections](../dimadb/server/connections.mjs) and `DIMADB_MONGO_DIMABOT`. Change only if configured. Prevent console writes throughout. |

The [helper](saas_ops.py) requires running baseline containers. Keep the pause active through replacement, restart and automatic rollback. Prepare read-only checks for actual DB, authorized transport, role, replica set and paused state. Cron needs a check that works in its Go image. Its [normal worker check](checks/cron-go-health.py) expects active consumers and belongs after resumption if the registry still matches.

### Rehearse and hand back the execution sheet

Use disposable services with representative synthetic volume, both exact server versions and production-equivalent indexes. The helper's existing Mongo dependency is 8.2.6. Test 9.0 separately. Exercise [follow transactions](../dimabot/src/utils/follow_ledger.ts) on `rs0` and verify index parity with Mongoose and [Go](../cron-go-trio/internal/indexes/). Keep real queues, secrets, payments and messages out of tests. Simulate invalid signatures, replay, full storage, worker restarts, interrupted restore, failed comparison, helper auto-restore and rollback. Validate all changes under the repository workflow before any authorized production use.

Give the next session the private path to a completed execution sheet. Record the reviewed commit, tool versions, command lines without secrets, pause and release controls, service order, verification checks, emergency recovery and any missing access. Fill live-only fields as they become available. An empty field required for the next step blocks that step.

```text
Phoenix date / UTC window / authorization / revision
Rehearsed phase / worst time / latest start / recovery minutes / abort time
Target / baseline container / config run / previous files / check / rollback
Backup path / permissions / checksum / manifest / restore proof
UTC time / decision / active database / writes allowed / TTL state / evidence
Dropped notifications / protected pending / replayed / unresolved
```

**Decision clock.** Subtract the slowest rehearsed return to local service plus a safety margin from 05:30 Phoenix. For example, seven minutes to recover plus three spare means a 05:20 cutoff. Use measured values. Before each step check that remaining work and recovery fit. If timings or access are unknown, defer. Before committing, start recovery immediately if the projected completion misses the cutoff. After committing, use the remote recovery plan.

## Authorized production setup · before the date

Only proceed within the owner's authorization for the rehearsed plan. Verify transport, scoped users and monitoring. Test each real client’s read-only handshake, topology and, when TLS is enabled, certificate identity without exposing secrets. Release and verify the inactive maintenance controls via the normal repository workflow. Verify backup recovery and a secure staging location. Record the resulting live baselines. Leave production URIs unchanged until the window. If Astra first opens this file at 05:00 and preparation is incomplete, defer the cutover.

## Authorized window · Phoenix time

1. **Before 05:00** · Confirm the date, reviewed sheet, unchanged HEAD and live baselines, healthy services, disk space, protected backup with restore proof, absent or verified empty target database, required database privileges, quiet traffic and no competing releases. Baseline webhook errors, queues, worker health, receipt backlog and database activity.
2. **05:00** · Start the clock. Close DimaFX checkout first and verify maintenance receivers before blocking normal traffic. Drain in-flight callbacks, then pause all writers. Confirm no writes from old sessions, restarts or internal calls. Stop expiry as rehearsed and verify quiescence. Take the final consistent, encrypted, scoped backup in a private disk directory outside the repo. Avoid RAM-backed `/tmp`. Verify checksums before and after transfer.
3. **Copy and verify** · Load the empty target with applications blocked. Stop on any import error. Compare the frozen manifest, per-collection counts, deterministic full BSON content ordered by document ID, index keys and options including unique, partial and planned TTL definitions. Verify balances, [credit receipts](../dimabot/src/utils/paid_order_reward.ts), subscriptions, pending charges, wallets and undelivered jobs. Abort on discrepancies, unexpected writers or loss of the protected receiver. Preserve any partial import for diagnosis and never merge it into a retry.
4. **Switch while paused** · Follow the [configuration workflow](README.md#configuration-changes). With deployments frozen, run `scripts/saas-ops config-begin TARGET` for **every affected target before editing shared settings**. Save previous files and run IDs privately. Make the reviewed edits and inspect each `scripts/saas-ops config-plan RUN`. Apply serially with `scripts/saas-ops config-apply RUN --check FILE`. Check each result before continuing. An automatic restore aborts the switch.
5. **Decide before cutoff** · Confirm every client points to the correct server, old app access stays blocked, the protected queue is intact and the remaining time covers recovery. Record the decision to make the remote database authoritative before enabling expiry, writes or replay. Restore source settings and release temporary locks while keeping old application access blocked. Activate and check destination TTL and all index definitions.
6. **Reopen by 05:30** · Allow only the remote replay path and required payment consumers to write first. Reconcile protected receipts through a recorded queue position, deduplicate concurrent arrivals and confirm no outstanding gaps. Resume other workers once each, then normal traffic. Verify the last handoff from the maintenance receiver before retiring it. Reopen checkout last. Report actual downtime, database checks, drops, protected receipts and any remaining risk. Never trade data integrity for a deadline.

## If anything fails

- **Before commitment and before any destination expiry, application writes or replay** · Keep maintenance active. Stop transfer, confirm the authority of the local copy, inspect `scripts/saas-ops status RUN` for each target, and roll back applied runs in reverse order with `scripts/saas-ops rollback RUN`. Account for automatic restores. Restore the matching private configuration files too. Release temporary locks, restore original settings on both hosts, verify every client points locally and reconcile protected deliveries there before general resumption. Restore the original routes and check service health.
- **After commitment, destination writes, expiry or replay, or if unsure** · Block writers again. Preserve both copies and delivery records. Recover on the remote server first. Switch back only after a rehearsed reconciliation accounts for every new write and external effect. Never reopen a stale local copy. Notify the owner immediately if safe recovery may exceed the window.

Check all workers, fresh API/bot/cron activity, Mongo errors and latency, webhook delivery, payments, backlog and expiry after reopening and through the next scheduled jobs. Keep the old application database isolated and a verified immutable backup for at least seven days. The local TTL monitor may change the live copy. No database or container deletion is part of this run.
