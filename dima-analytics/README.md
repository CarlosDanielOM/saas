# Dima Analytics

`dima-analytics` is the private service that stores and serves application observability and infrastructure resource data. The API server forwards the analytics UI's requests to it on the internal `databases` network. The service authenticates Twitch sessions against the shared Valkey session cache (and Twitch validation when needed), applies channel/service grants, and stores data in its dedicated PostgreSQL database.

For streamer-facing analytics coverage and planned work, see the [tracking checklist](TRACKING_CHECKLIST.md). This service's metrics describe application and infrastructure health; they are separate from per-channel stream analytics.

The runtime is `node src/index.mjs` on port `3210`. `/health` checks PostgreSQL and reports whether the Redis buffer is ready and when the last batch was ingested. The Compose service has no published host port; its database/network access comes from the external `databases` network.

## Configuration

The first-install script writes `dima-analytics/.env` with mode `0600`. It generates the PostgreSQL application password and the MongoDB metrics-monitor password, then writes the service connection settings. Do not commit or copy this file into tickets or logs.

| Variable | Purpose |
| --- | --- |
| `DATABASE_URL` | Required PostgreSQL URL for the dedicated `observability` database. |
| `OWNER_TWITCH_ID` | Required Twitch user ID with implicit owner access. |
| `REDIS_URL` | Valkey URL used for sessions, identity cache, and telemetry buffer. Set `redis://10.10.0.23:6379` explicitly for the direct production connection; `redis://dragonfly:6379` is only a fallback. Credentials in URLs must be percent-encoded. |
| `MONGO_METRICS_URI` | Optional read-only MongoDB monitoring connection used by the resource collector. |
| `QDRANT_URL` | Optional Qdrant metrics endpoint. |
| `QDRANT_API_KEY` | Optional key for the Qdrant metrics endpoint. |
| `HOSTSTATS_URL` | Optional host/container stats sidecar; defaults to `http://dima-hoststats:3211`, `off` disables it. |
| `COLLECTORS_DISABLED` | Set to `true` to disable periodic infrastructure collectors. |
| `PORT` | HTTP port; defaults to `3210`. |

## Data flow and collection

The API, bot, and cron processes aggregate bounded metric labels in memory and flush every 10 seconds into the Redis list `observability:v1:inbox`. PostgreSQL stores 10-second, 60-second, hourly, and daily metric aggregates. API and bot runtime metrics use 30-second buckets in the 10-second tier; cron runtime, idle worker and queue-run, and successful database and cache metrics start at the 60-second tier. Each process limits pending metric series, spans, logs, batch sizes, and the Redis inbox; when a buffer is full or Redis is unavailable, telemetry is dropped rather than blocking application requests. The Redis inbox expires after one hour, and the analytics consumer keeps an in-progress batch so it can resume after a restart.

Metrics are aggregated without sampling. Traces are sampled at 1%; spans lasting at least one second and error spans are also retained when not sampled and marked partial. Only warning, error, and fatal log records are sent, and their fields come from a fixed metadata allowlist. Telemetry excludes chat text, command arguments, HTTP bodies and query strings, database statements, headers, and credentials.

The resource collector runs every 30 seconds. It records selected PostgreSQL, Valkey (service id `dragonfly`), Qdrant, and MongoDB resource statistics when configured, plus analytics process memory and bounded queue depth/age observations. Queue discovery uses incremental, limited Redis scans rather than `KEYS` or an unbounded scan. Collector failures are reported as `collector_up=0` for the affected dependency and through `collectorError` in resource responses; they do not stop the API. `/health` reports PostgreSQL readiness, Redis buffer readiness, and the last ingestion time.

## Host and container stats

The collector also fetches the read-only [`dima-hoststats`](../dima-hoststats/README.md) snapshot (`HOSTSTATS_URL`, default `http://dima-hoststats:3211`; `off` disables it). `src/infrastructure.mjs` rebuilds it from known fields only, stores host trends as service `host` every 30 seconds and per-container trends as `container:<name>` every 60 seconds in `analytics_resources`, and keeps the latest snapshot in Redis (`observability:v1:infra:latest`, 5-minute TTL). Sidecar failures record `host/collector_up=0`. Once an hour the collector writes hourly average/max rollups (`<metric>.h_avg` / `.h_max`) stamped exactly on the hour, so ranges over 24 hours read about 720 timestamps through the primary key instead of aggregating every raw row; they expire with the same 30-day partitions. The PostgreSQL collector also records `server_bytes`, the size of every database the analytics role may connect to.

`GET /api/resources` keeps returning only database/analytics samples. `include=snapshot` adds `infrastructure.snapshot`; `include=infra` also adds downsampled `[epochMs, average, max]` series (host: 120 slots, containers: 60 slots) and, with `container=<name>`, every series of that container. Only grants without channel or service restrictions receive the block.

## Access and query limits

The service accepts analytics requests only after resolving the bearer token to a Twitch identity. Browser-supplied user IDs are not trusted. The configured owner receives system-wide access. The owner can grant other users `viewer` or `investigator` access, optionally restricted to channel IDs, service names, and an expiry. Grant changes are recorded in the audit table.

Viewers can query metric overviews and resources when their grant has no channel restrictions; channel-scoped grants are denied access to resources. Investigators can also query traces and logs. Channel and service grant filters are always applied in addition to query filters. Overview ranges are limited to supported presets from 15 minutes through 365 days. PostgreSQL aggregates the selected buckets: 15-minute and 1-hour ranges use the 10-second tier and the 60-second tier for minute-only series; 6- and 24-hour ranges use 60-second buckets; 7- and 30-day ranges use hourly buckets; and the 365-day range uses daily buckets, except that legacy leaf days use hourly buckets until conversion. The latest value per series is taken from the aggregate's latest sample, with a finer-bucket lookup for legacy rollups. Resource responses keep the newest sample per series in about 360 time slots per range. Trace lists, trace detail, and log lists are capped, so those responses may be partial.

The API reports latency percentiles as histogram upper bounds. Missing buckets mean no data was observed, not zero activity. Unsampled long/error traces are partial, and no trace view guarantees a complete request path. Data is aggregated and bounded; this service is not a raw request archive.

## Retention

The hourly retention task keeps metric aggregates in the fine tier for at least 6 hours, 60-second aggregates for at least 7 days, hourly aggregates for at least 90 days, and daily aggregates for at least 365 days. Fine partitions expire by hour; the other metric tiers expire by UTC day, so data can remain until the end of its partition. Trace spans are retained for at least 3 days, logs for at least 7 days, and resource samples for at least 30 days, with daily partition expiry. Ingestion batch receipts expire after 2 days, and grant audit records after 365 days. Retention drops expired partitions and deletes expired receipts and audit records.

Legacy metric leaf days are converted to partitioned tiers one closed day per retention pass, after the one-hour ingestion window. To run the one-off conversion oldest first on an existing service, use:

```bash
docker exec dima-analytics node src/compact-history.mjs
```

Append a UTC date in `YYYYMMDD` format to select one closed day. Each eligible day is converted in its own transaction; retained rows and rebuilt daily aggregates are checked before the legacy partition is replaced. The active day and the preceding ingestion window are left for a later pass.

## First install and later releases

Production uses the remote `observability` database. Compose maps `postgres` to the private server for TLS hostname verification and mounts the trust certificate read-only. When rotating the server certificate, update the trust anchors for both analytics and growth and recreate the clients. The local database stopped receiving writes on 2026-12-20. Reconcile subsequent writes before switching back.

The following bootstrap commands describe the original local installation. They create local credentials and cannot provision the current remote deployment.

```bash
python3 ops/bootstrap_analytics.py verify /root/saas/dima-analytics /path/to/analytics-receipt.json
python3 ops/bootstrap_analytics.py install /path/to/analytics-receipt.json
```

`verify` builds and exercises the candidate with disposable PostgreSQL and Valkey dependencies, then removes its containers and network. `install` accepts only that verified image and starts only the analytics service. It refuses a pre-existing analytics container or pre-existing analytics role/database on initial provisioning, saves credentials in `.env`, and verifies that `/root/databases/docker-compose.yaml` is unchanged. Inspect any interrupted provisioning before retrying; credentials and partially created accounts are not rotated automatically.

After the first install, use `scripts/saas-ops` target `analytics` for code releases. See [`../ops/README.md`](../ops/README.md) for the full delivery and verification sequence. Database/schema changes require their separately reviewed workflow; Compose and `.env` changes use the [configuration-change workflow](../ops/README.md#configuration-changes).
