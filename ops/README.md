# Agent delivery commands

Use `scripts/saas-ops` from the repository root. Python 3, Docker Compose, Git, and Node/npm are already available on this host. There are no new Python dependencies.

**`scripts/dima-update` belongs to the human operator. Agents must not run or modify it.** Its manual workflow is separate from these commands.

## Select an explicit target

```bash
scripts/saas-ops list
scripts/saas-ops plan api
```

No arguments prints help. `list` and `plan` do not change containers or files. Only the targets printed by `list` are accepted: `analytics`, `growth`, `api`, `bot`, `cron`, `embeddings`, `dimafx-server`, `dimadb`, `hoststats`, `site`, `admin`, `docs`. There is no `all`, wildcard, free-form container name, automatic Git pull, stack shutdown, or prune command.

The script checks the container's Compose project, service, checkout, and configuration against the selected target. It talks only to the local Unix Docker socket, ignoring Docker/Compose environment overrides. It refuses configuration/environment drift rather than guessing which live configuration to replace. Code and asset releases use the workflow below. Container Compose and environment changes use the configuration-change workflow; nginx, networking, and database migrations need separately reviewed procedures.

For the planned move of `domdimabot` to remote MongoDB, start with the [MongoDB maintenance runbook](mongodb-migration.md). It covers rehearsal, event handling, the cutover decision and recovery.

## Configuration changes

For container targets (`analytics`, `growth`, `api`, `bot`, `cron`, `embeddings`, `dimafx-server`, `dimadb`, `hoststats`), begin before editing Compose or `.env` files:

```bash
scripts/saas-ops config-begin TARGET
# Edit the configuration, then use the printed run ID:
scripts/saas-ops config-plan TARGET-<run-id>
scripts/saas-ops config-apply TARGET-<run-id> --check <read-only-script>
scripts/saas-ops status TARGET-<run-id>
```

`config-begin` records the running configuration without changing it. The restore point must reproduce the running container: its environment values, networks and bind mounts are compared privately, and only the names of mismatching parts are printed. If files were already edited, it needs a verified saved configuration from an earlier build, deploy, or config run; otherwise revert the edit, begin, and edit again. `config-plan` changes nothing. It shows environment names and whether each was added, removed, or changed, never their values. It shows network names and old and new values of scalar fields that do not hold credentials (memory, CPU, restart, user, capabilities), marks every other field, including volumes, as changed without values, and lists `image`, `build`, and `pull_policy` changes as not applied. It refuses a change that Compose's configuration hash does not cover (later builds could not record it), a changed `container_name`, and a change of only `image`, `build` or `pull_policy` (that is a code release). It also lists changed services in the same Compose project; each needs its own run. Re-plan after further edits.

`config-apply` runs only from `/root/saas`. It refuses a changed baseline container or files changed since the plan, and validates both release files before touching anything. It saves the running image for rollback and recreates only the target with that exact image, without a build, dependencies, or pull, and labels the new configuration hash and the run ID. Like `deploy`, it passes `--remove-orphans=false`, so the project's other services stay even if `COMPOSE_REMOVE_ORPHANS` is set in its `.env`. It checks readiness and optionally pipes a read-only check into the container. On failure it restores the previous configuration with the same image; status is `config-restored`, or `rollback-failed` if restoration fails. The files still contain the new values: revert or fix them and begin a new run. `rollback RUN` restores the previous configuration while the target's container is still this run's: after an apply (also when that container has stopped or is crash-looping), after an interrupted apply, or after a failed restore. It refuses when the container is missing or belongs to a newer release. Revert the files too, or later builds refuse the drift. A code deploy built before the configuration change must be rebuilt afterward. Saved configurations and receipts are private and may contain credentials; never publish or paste them.

## Cache server (Valkey)

Production Valkey 9.2.0 runs at `10.10.0.23:6379` on private network `10.10.0.0/24`. DimaServer is `10.10.0.10` on `enp7s0`; the Valkey firewall permits port 6379 only from `10.10.0.10` and `10.10.0.11`. The `databases` and `web-proxy` Docker bridges are not internal; containers reach Valkey through host NAT as `10.10.0.10`.

The `default` user currently has no password and is denied `flushall`, `flushdb`, `shutdown`, `monitor`, `debug`, `replicaof`, `slaveof`, `failover`, `acl`, and `module`. A separate admin user is not for apps. Valkey has 5 GB maxmemory and `volatile-lru`: only keys with a TTL can be evicted, so new cache keys need a TTL. Dragonfly used `--cache_mode=true` and could evict any key. Persistence is AOF every second plus RDB snapshots. There are 16 numbered databases; apps use database 0. Before cutover Dragonfly 1.40.2 had 114,533 db0 keys (110,064 with TTL), used 57 MiB and had evicted none on 2026-11-23.

The interim cutover stops all five clients, snapshots and loads their data, and places `valkey-forward` from `/root/databases/valkey-forward` on `databases` with the Docker alias `dragonfly`. It forwards to Valkey, so apps keep `DRAGONFLY_HOST=dragonfly` for now. The operator HAProxy `database-private-access` at `/root/databases/private-access` uses `dragonfly:6379` and re-resolves Docker DNS every 10 seconds, so it follows the forwarder.

For direct connections, begin all five runs before editing shared files. Plan and apply each one at a time:

```bash
cd /root/saas
scripts/saas-ops config-begin cron
# Repeat for api, bot, analytics and dimadb; note each run ID.
# Set DRAGONFLY_HOST=10.10.0.23 and DRAGONFLY_PORT=6379 in dimabot/.env.
# Set REDIS_URL=redis://10.10.0.23:6379 in dima-analytics/.env.
# Create or update dimadb/.env (keep any existing variables) with DIMADB_REDIS_DRAGONFLY=redis://10.10.0.23:6379; chmod 600 dimadb/.env.
# Recommended in the same edit: blank DRAGONFLY_PASSWORD in dimabot/.env if it is set (Valkey has no password yet).
scripts/saas-ops config-plan cron-<run-id>
# The original cache cutover used Node. On Go cron check the process tree and confirm fresh queue probes in Admin.
scripts/saas-ops config-apply cron-<run-id> --check ops/checks/cron-go-health.py
# For api, bot, analytics and dimadb use their own run IDs and --check ops/checks/cache-valkey.mjs.
```

The plan should show `DRAGONFLY_HOST` changed for cron, api and bot, and `REDIS_URL` or `DIMADB_REDIS_DRAGONFLY` for the other targets. The Node cache check uses each Node service's settings, sends PING, INFO server and CLIENT INFO, prints only the host, port, ACL user and server version, and requires Valkey and the expected user (`DRAGONFLY_USERNAME`, the URL's user, or `default`). Confirm that it prints `10.10.0.23`. It fails on a dimabot image that predates credential support while `DRAGONFLY_USERNAME` is set (with only a password set it notes that such an image ignores it, as the app does), and scrubs credentials from error messages. It also works with `verify ... --dependency redis`. On failure apply restores the service automatically; `rollback RUN` restores an already applied run. After all five connect directly, separately review repointing `database-private-access` to `10.10.0.23:6379`, confirm no connections still use `valkey-forward`, and retire the forwarder and Dragonfly container in a separately reviewed step. Keep the forwarder until the switch runs no longer need `rollback`: rolling one back restores `DRAGONFLY_HOST=dragonfly`, which only works through the forwarder. After it is gone, undo a switch with a new configuration change instead.

Dimabot's shared `cacheConnectionOptions()` in `src/utils/databases/redis_connection.ts` supplies the main client, duplicates, telemetry and wakeups. It requires a host, defaults the port to 6379, keeps credentials out of URLs, and sends no AUTH when username and password are empty. A password without a username sends `AUTH default <password>`. While `default` has no password a leftover password is harmless, but becomes wrong when one is set. Set username and password together. Analytics and dimadb accept percent-encoded URL credentials (`redis://user:pass@host:6379`); `redis://:pass@host` also uses `default`. The analytics first-install bootstrap builds `REDIS_URL` from the API's `DRAGONFLY_*` settings including credentials.

To add a password later, first deploy the credential-aware api, bot, cron, analytics and dimadb images (this branch), then create an app ACL user while `default` still has no password. Begin all five configuration runs, set `DRAGONFLY_USERNAME` and `DRAGONFLY_PASSWORD` together in dimabot's `.env`, and set percent-encoded `redis://user:pass@10.10.0.23:6379` URLs in the analytics and dimadb `.env` files. Plan and apply each with the Valkey check; only then give `default` a password or disable it. Rolling back one of these runs afterwards restores access through `default`, so re-enable it first or make a new configuration change instead.

For read-only diagnostics, `docker exec dragonfly redis-cli` no longer reaches live data and the host has no redis-cli. Use the locally pinned image and commands such as `GET`, `HGETALL`, `SCAN`, `TTL`, or `INFO`; never write:

```bash
docker run --rm --pull=never --network host --entrypoint valkey-cli valkey/valkey:9.2.0@sha256:1c2b25b09f354c66fe994733acdf12fcfd4bdf6f3bd92b88a93a70378d884056 -h 10.10.0.23 INFO
```

Application debug logs in Valkey use `logger:<platform>:<channelId>:<level>:<logId>` with a seven-day TTL.

## Vector database (Qdrant)

Production Qdrant 1.20.2 runs on its own server at `10.10.0.22:6333` (HTTP on the private network, API key required). api, bot and cron read `QDRANT_HOST`, `QDRANT_PORT` and `QDRANT_API_KEY` from `dimabot/.env`; analytics scrapes `/metrics` with `QDRANT_URL` and `QDRANT_API_KEY` from `dima-analytics/.env`. Change them with the configuration workflow above (one run per target). The previous Qdrant 1.17 container `qdrant` on `databases` still holds the pre-move data and is left running untouched. To go back, roll the services' code releases back first (the 1.20 code's BM25 text queries and per-channel IDF fail on 1.17; the older code reads 1.20 fine), then make a new configuration change pointing them at `qdrant` (the switch runs' own rollback is refused once a newer release replaced their container). Steps and evidence: [migration-notes/qdrant-1.20-move.md](../migration-notes/qdrant-1.20-move.md).

There are two collections, defined in `dimabot/src/utils/qdrant/collections/twitch/`: `twitch_chat_logs` (point ID = Twitch EventSub `message_id`) and `twitch_channel_memories` (point ID stored on each Mongo memory). Both use `turbo8` vectors with `memory: cached`, `hnsw_config` `m: 0` and `payload_m: 16` (one graph per channel), a `channel_id` tenant index and BM25-scored text indexes. The API creates a missing collection at startup with this layout but never changes an existing one, so create both on a new server before any app connects to it:

```bash
cd dimabot   # in a checkout with node_modules
npx tsx src/scripts/create_qdrant_collections.script.ts --url http://<host>:6333 --key-file <mode-0600 key file>
```

It reads the key inside the process and prints each collection's configuration and payload indexes. A 1.17 snapshot cannot be restored into 1.20: chat logs started empty on 2026-11-23 and memories were rebuilt from Mongo with `docker exec dima-cron node dist/scripts/resync_ai_memories.script.js --execute` (watch `lfm2.5-embeddings` memory while it runs). The `chat-log-retention` cron worker deletes chat logs older than 15, 45 or 120 days (free, premium, pro) every day at 00:00 UTC (and finishes an interrupted run when it restarts) and logs one JSON line per channel (`docker logs dima-cron | grep chat_log_retention`).

For read-only diagnostics, write the key into a mode-`0600` header file (`api-key: <key>`) and use `curl -sS -H @<file> http://10.10.0.22:6333/collections/twitch_chat_logs`; never put the key on a command line. `saas-ops verify` has no Qdrant dependency: check Qdrant behavior with `ops/checks/qdrant-integration.mjs` against a throwaway `qdrant/qdrant:v1.20.2` container (usage in its header) and the cron worker with `ops/checks/chat-log-retention.mjs`.

## Edge proxy (NPM) notes

- NPM's default `/etc/nginx/nginx.conf` uses `real_ip_header X-Real-IP`; Cloudflare sends no such header, so logs and forwarded `X-Real-IP` previously contained its edge address.
- Since 2026-11-14, `/data/nginx/custom/server_proxy.conf` is included in each proxy host server block and uses `CF-Connecting-IP`, trusting private ranges and Cloudflare's 22 ranges only. It excludes the CloudFront ranges in `ip_ranges.conf`: another CDN could forge that header.
- Access logs now show the visitor and apps receive matching `X-Real-IP` and `CF-Connecting-IP`. Update this NPM file and `dimabot/src/utils/client_ip.ts` together when Cloudflare ranges change; the API limiter still handles mismatched headers.
- Custom configs must log to files under `/data/logs/`, never `/dev/stderr`. `http.conf` includes `sam-accounts-public.conf` for `sam.myhomelab.wtf`; its former `/dev/stderr` error log caused `nginx -t` to fail with `open() "/dev/stderr" failed (6: No such device or address)`, silently rolling back NPM UI saves from 2026-10-29 through 2026-11-14. It now uses `/data/logs/sam-accounts-public_error.log`.
- `mcp.domdimabot.com` is proxy host 8 to `dima-server:3000`, with the wildcard certificate, WebSockets off, and asset caching off. `/data/nginx/proxy_host/8.conf` was written from NPM's template while UI saves failed; save the host once in the UI to regenerate an identical file and refresh its status.
- For manual NPM configuration changes, back up first, then run `docker exec NPM nginx -t` and `docker exec NPM nginx -s reload` for a targeted reload, never a container restart.

## Analytics first install and releases

`dima-analytics` has a separate first-install procedure because it needs a dedicated PostgreSQL database/role and a read-only MongoDB monitoring account. Do not use `saas-ops deploy analytics` until the service has been installed once.

First, verify the project against disposable PostgreSQL and Valkey containers. The bootstrap builds the source and runs integration checks using only those disposable dependencies; verification does not read from or write to production services or data. It removes its temporary containers/network and records a private receipt:

```bash
python3 ops/bootstrap_analytics.py verify /root/saas/dima-analytics /path/to/analytics-receipt.json
```

After verification, install the exact image named in that receipt:

```bash
python3 ops/bootstrap_analytics.py install /path/to/analytics-receipt.json
```

The install command is intentionally first-install only. It refuses if a `dima-analytics` container already exists or if the analytics PostgreSQL role/database already exist during initial provisioning. It creates a mode-`0600` `dima-analytics/.env`, provisions only `observability_app` / `observability` in the existing PostgreSQL service, and creates the MongoDB `observability_monitor` account with `clusterMonitor` plus read access to the application database. It starts only the analytics Compose service with the verified image and applies the Compose configuration hash label expected by the standard `analytics` helper target. The script checks that `/root/databases/docker-compose.yaml` is unchanged before and after installation; it does not edit or redeploy the database Compose project. If a post-start readiness or image check fails, it removes only the new analytics container after confirming its image and Compose-project ownership; the generated `.env` and any database/MongoDB accounts remain for inspection. If provisioning stops partway through, inspect the receipt, `.env`, and created accounts before retrying; it deliberately does not roll back or rotate those credentials automatically.

For later analytics code releases, use the ordinary helper target and supply a behavior check that exercises the changed analytics behavior:

```bash
scripts/saas-ops list
scripts/saas-ops plan analytics
scripts/saas-ops build analytics
scripts/saas-ops verify analytics-<run-id> --check <analytics-behavior-check>
scripts/saas-ops deploy analytics-<run-id>
scripts/saas-ops cleanup analytics-<run-id>
```

The helper deploys the exact verified image and manages only the `analytics` service. Database/schema changes remain separately reviewed operations; use the configuration-change workflow for Compose and environment changes.

## Growth first install and releases

`growth` runs locally as a private service on the `databases` network and connects through `DATABASE_URL` to a dedicated UTF8 database on private PostgreSQL, with TLS required. Keep the former local database for rollback. Never publish credentials, connection strings or resolved configuration. The site sends acquisition to the API, and API and bot producers send enrollment and scoped activity to growth; the browser never calls growth directly. Collection starts from the migration with configured producers, without historical imports. The 4.3 producers persist best-effort events to MongoDB outboxes: cron drains runtime events and the API automatically retries product events. Collection can still lose events before persistence or after expiry or rejection. Commercial reporting is observational; billing remains authoritative and forecasts are separate. See the [collection scope and enrollment contract](../dima-growth/README.md#enrollment-and-collection-scope).

The candidate requires `GROWTH_PG_CERT_DER`: comma-separated base64 DER trust anchors for certificates valid for `postgres`. It verifies that DNS name, requires TLS 1.2 or newer, SCRAM and channel binding; for rotation configure both old and new anchors during overlap, then remove the old anchor after verifying the new connection. Only the disposable PostgreSQL test endpoint has a no-anchor exception. Keep anchors and credentials private.

Use distinct role keys for runtime ingest, read/provenance, product, business, preferences, signals and erasure; optional roles are unavailable without their keys. [Compose](../dimabot/docker-compose.yaml) references separate private API, bot and cron environment files. API and bot need the private growth URL, runtime ingest key and shared stable HMAC key; only API needs product, preferences and erase keys. Cron needs the URL, runtime key and HMAC key at the supervisor: it passes the runtime key to growth-delivery, the URL to growth-delivery and growth-commercial, and the HMAC key to other workers. Only the API server receives `GROWTH_ADMIN_READ_KEY` for owner reports. The cron supervisor receives `GROWTH_BUSINESS_KEY` only to pass it to `growth-commercial`; other workers and the bot receive neither key. No producer receives the signals key. Manage these files and Compose changes through the configuration-change workflow; never publish their contents. See the [policy contract](../dima-growth/README.md#policy-roles-and-provenance).

For a later external database or credential change, use the [configuration-change workflow](#configuration-changes). Run `config-begin growth` before editing the private configuration, update `DATABASE_URL`, trust anchors or role keys as needed without exposing values, then `config-plan` and `config-apply` with a suitable read-only check. Confirm readiness and the intended database connection privately. Database provisioning, migration and data movement require separately reviewed procedures. Preserve the old database and a viable rollback path.

After live collection begins, keep a rollback image that enforces preferences and erases product actions. The older v2 image can read the upgraded schema but lacks those controls. Once module metrics are collected, a rollback image must also erase `growth_module_metrics` and enforce its retention; older images cannot safely handle those rows. Restoring an old database can also resurrect erased data or lose newer events and tombstones; preserve and reconcile erasures before any restore.

The original `growth-init` and local PostgreSQL role/database provisioning were the historical first-install path only. Do not rerun them for the current external setup. If recovering that historical installation, inspect existing resources and the private install receipt before any action. Retain the database and credentials. Use the standard workflow for subsequent releases.

```bash
scripts/saas-ops list
scripts/saas-ops plan growth
scripts/saas-ops build growth
scripts/saas-ops verify growth-<run-id> --dependency postgres \
  --test-env ops/checks/growth-env.json --check ops/checks/growth.sh
scripts/saas-ops deploy growth-<run-id>
scripts/saas-ops cleanup growth-<run-id>
```

The check uses disposable PostgreSQL and test settings. For the optional annual PostgreSQL check, compile the fixture from `dima-growth/` with `CGO_ENABLED=0 go test -c -o ../tmp/growth-fixtures/growth.test` (create the fixture directory first), then add `--fixtures tmp/growth-fixtures` to the verify command from the repository root. See the [growth contract](../dima-growth/README.md) and host resource rules in [AGENTS.md](../AGENTS.md).

For the 4.3 release, verify each affected candidate (`growth`, `api`, `bot`, `cron`, and `site` if its files change) with checks for its changed behavior and failure paths before promotion. For the cron delivery candidate, use disposable Mongo and Redis with `--fixtures ops/checks/growth-delivery-fixtures --test-env ops/checks/growth-delivery-fixtures/test-env.json --check ops/checks/growth-delivery.mjs`. The fixture runs the real supervisor and worker against a simulated endpoint: it checks role isolation, retry across a 503 and worker restart, stable payload and rejected-row isolation. It is synthetic evidence, not proof of live producers or real engine delivery. Verify API product retry and each changed producer separately; this cron check does not cover them. After deployment check readiness, logs, worker health and a scoped production observation without sending test messages or writing live data. Monitor runtime backlog, dead rows and oldest due age, plus API delivery warnings. Follow the normal helper configuration workflow for role changes and clean up each run.

For 4.4, verify the affected growth, API, cron and admin candidates and the changed producer paths, including failure cases. Use `ops/checks/admin-growth-browser.mjs` for the owner reports and `ops/checks/growth-commercial.mjs` for commercial delivery with disposable Mongo, Redis and the matching `growth-commercial-fixtures` directory and test environment. Deploy the verified worker before giving it the business key; its first-run cutoff must start only when collection is enabled. Do not import or backfill history. After deployment inspect readiness, logs, worker health and a scoped read-only report. Report missing coverage and unknown costs rather than treating them as zero. Follow the configuration workflow for keys and clean up each run.

For Step 4.5, verify changed candidates and failure paths, including `ops/checks/admin-insights-browser.mjs` for the owner Insights tab. Check coverage, producer health, queues and commercial collection as read-only observations, accounting for partial collection and unknown values. `GROWTH_EXPERIMENTS_ENABLED` defaults off. `GROWTH_EXPERIMENT_ONBOARDING_CHECKLIST_V1_ROLLOUT` accepts an integer from 0 to 100 and defaults to 0. There are no live enrollments or enabled UI experiments. Future activation requires reviewed configuration and product integration through the configuration workflow. See [Insights and experiments](../dima-growth/README.md#insights-and-experiments-45).

For Step 4.6, verify the changed candidates and failure paths before promotion. Use `ops/checks/growth.sh` with disposable PostgreSQL for growth and `ops/checks/admin-engagement-browser.mjs` for the owner views, alongside the enrollment API and bot checks. Verify the cron image with `ops/checks/engagement-worker.mjs`, its `engagement-fixtures/test-env.json`, the `engagement-fixtures` directory and disposable MongoDB and Valkey, then check growth delivery. Roll out verified growth first, then cron, API and bot, then admin. No new credential or historical backfill is required. After release check readiness, logs, worker health and a scoped read-only report. Enabled observations are evidence of configured operation during a live observation, not socket uptime; the repository has no live Kick producer. See [engagement definitions](../dima-growth/README.md#engagement-step-46).

For Step 5, verify the exact growth, API and admin candidates and their failure paths with `ops/checks/growth.sh` (disposable PostgreSQL), `ops/checks/enrollment-api.mjs` and `ops/checks/admin-creator-health-browser.mjs`, respectively. Deploy verified growth → API → admin, then check readiness, logs and a scoped read-only owner report. No new collection or backfill is introduced. Check coverage, truncation and incomplete comparison or 14-day lookback windows before interpreting results; observed cancellation is not proof of current churn. See [Creator Health](../dima-growth/README.md#creator-health-step-5).

For named creators and opt-in replay, verify each affected candidate and failure path using `ops/checks/growth.sh` with disposable PostgreSQL, `ops/checks/enrollment-api.mjs`, `ops/checks/replay-site.mjs`, `ops/checks/admin-creators-browser.mjs` and `ops/checks/admin-replays-browser.mjs` as applicable. Verify preference conflicts, revocation/deletion, seven-day retention, safe-frame validation, identity isolation and owner-only reads. The existing preferences and read roles serve replay; the API alone joins creator identities. Keep recordings and credentials private, and use only disposable test data. Publish growth first, then the API, Admin and the site. Check private report counts and rejected anonymous requests without recording production test sessions.

For an optional end-to-end MongoDB outbox test, add `--dependency mongo` alongside `--dependency postgres` and pass the fixture directory with `--fixtures tmp/growth-fixtures`; both dependencies are disposable. Include the compiled `outbox.test.js` and MongoDB driver with its runtime dependencies under `client/node_modules/` for the outbox checks. When the driver is present the check runs the queue tests against disposable MongoDB and replays a queued event through the Go service. In the same fixture directory, put the compiled client JS files, an ESM `package.json` and [the driver](checks/lib/growth-client-integration.mjs) named `integration.mjs` under `client/`. Put a Linux x64 Node executable, its dynamic loader and libraries under `runtime/`. Keep the fixture out of the image and delete it after testing.

## Host stats sidecar

`dima-hoststats` was installed once with `docker compose up -d --no-build` from its directory after its exact image passed unit tests and a disposable runtime check (read-only socket, `--network none`). Later releases use target `hoststats`. The verify candidate has no Docker socket or host mounts, so use `--check ops/checks/hoststats.mjs` (runs `npm test` and confirms `/v1/snapshot` reports host fields with `docker.reachable=false`); after deploy, confirm from `dima-analytics` that `http://dima-hoststats:3211/v1/snapshot` lists the SaaS containers.

## Container workflow

<a id="rust-worker-binaries-in-the-cron-target"></a>
<a id="scope-behavior-checks-by-worker-impact"></a>
<a id="dual-cron-supervisors-accepted-release"></a>
<a id="follow-defense-baseline-rust-worker"></a>
<a id="roulette-completion-rust-worker"></a>
<a id="ai-usage-receipts-rust-worker"></a>
<a id="raid-sessions-rust-worker"></a>
<a id="current-raid-analytics-behavior-check-and-release"></a>

### Cron workers

The `cron` target builds [Go Trio](../cron-go-trio/README.md) under the existing `dimabot` Compose project. Use the prepared offline Go 1.25 toolchain and caches. Verification compiles the cases from the saved source and runs the supervisor, 32 workers and 15 domain consumers with disposable MongoDB and Valkey. Apply the workspace resource checks and caps before each heavy command.

```bash
export PATH="/root/saas/tmp/cron-go-lab/go/bin:$PATH"
export GOCACHE=/home/dev/.cache/go-build GOMODCACHE=/home/dev/go/pkg/mod
scripts/saas-ops plan cron
scripts/saas-ops build cron
scripts/saas-ops verify cron-<run-id> --check cron-go-trio/checks/verify.sh \
  --dependency mongo --dependency redis --test-env cron-go-trio/checks/test-env.json
scripts/saas-ops deploy cron-<run-id>
scripts/saas-ops cleanup cron-<run-id>
```

For the first switch only, capture `config-begin cron` while TypeScript is live, edit only the build and command, review `config-plan CONFIG_ID` and use `build cron --cron-plan CONFIG_ID`. This replaces the configuration and image together. The release automatically restores TypeScript on failed process checks. While that release is current, `scripts/saas-ops rollback RELEASE_ID` restores the saved Node image, command and configuration even after cleanup. Rollback needs no checkout edits. Before building a subsequent TypeScript hotfix, restore both the TypeScript Compose definition and its matching release helper from the pre-cutover revision. Never run both supervisors against live queues.

Add checks for the actual change. Fully verify each new or changed worker; retest existing workers when their code, relevant dependencies, or shared runtime behavior can affect them. A shared image alone does not establish impact. After deployment check startup and health for all workers, and perform scoped production checks. Historical release evidence is in [migration notes](../migration-notes/README.md).

```bash
scripts/saas-ops build embeddings
# Copy the exact run ID printed above into the following commands:
scripts/saas-ops verify embeddings-<run-id> --check <behavior-check>
scripts/saas-ops deploy embeddings-<run-id>
scripts/saas-ops status embeddings-<run-id>
scripts/saas-ops cleanup embeddings-<run-id>
```

`<run-id>` is a placeholder for the generated twelve hexadecimal characters; do not type it literally. Each build prints complete next-step commands with its actual ID. `build` snapshots the current Git-visible project files (including uncommitted changes) outside the served checkout, excluding `.env*`, data, dependencies, and generated output. Review the working tree first so unrelated changes are not included. It builds a uniquely tagged candidate without changing production image tags or containers. For `api`, `bot`, `cron` and `site`, `build` checks the shared overlay files before snapshotting and refuses stale generated copies. It runs this checkout's own copy of `scripts/sync-overlay-widget-contract.mjs` with the source as data (`--check --root`), so a worktree's scripts never run on the host. Edit the canonical dimabot files and run `node scripts/sync-overlay-widget-contract.mjs` before building.

For Go cron the isolated check starts and stops the real supervisor under an inert PID 1. For other containers `verify` starts the candidate with its runtime command. The helper runs readiness checks and the supplied behavior script, then removes its test containers/network even on failure. Test containers have generated names and ownership labels, CPU/memory/PID limits (2 CPUs; 3 GB memory per candidate by default), no Docker socket or host mounts, and no inherited production environment. They use `--network none` unless disposable dependencies are requested. Test images remain available for promotion until cleanup.

Checks are `.py`, `.mjs`, or `.sh` files. They are copied into the candidate and executed there with Python, Node, or sh respectively, so use a runtime installed in that image. `growth` and `dimafx-server` are Go images without Node: their checks are `.sh`, and `ops/checks/dimafx-server.sh` starts a compiled Go check passed with `--fixtures` (commands in its header). Checks must be self-contained or use modules available inside the image. Their working directory is the image's normal working directory. Container checks can call their service on loopback. The checked-in dimadb script establishes baseline behavior; **extend or replace them to verify the actual change**. A passing generic health check does not establish that a new feature works.

The Standard voice runs on the Kokoro server outside this host; API checks stub it (`ops/checks/fish-fixtures`, host `kokoro.test`).

For other fixtures, use `--fixtures /path/to/disposable-fixtures`; they are copied to `/tmp/saas-fixtures` inside the candidate, owned by the image's own user (root, or its `USER`) whoever runs the helper, so checks and provider mocks may create and change files there without added capabilities. Only plain files and folders are accepted: symlinks, sockets, FIFOs and devices are refused before any test container starts. In the copy the owner can always read and write, and setuid/setgid bits are dropped; host files are not changed. Use a materialized model directory for embedding tests rather than an HF cache containing symlinks, and configure the model/cache location with test settings.

Services needing databases or dummy configuration can use:

```bash
scripts/saas-ops verify api-<run-id> \
  --dependency mongo --dependency redis \
  --test-env /path/to/test-settings.json \
  --check /path/to/api-behavior.mjs
```

`--test-env` accepts a JSON object of uppercase environment names and string values. Use dummy credentials and URLs such as `mongodb://mongo:27017/saas_ops_test` and `redis://redis:6379`, with the variable names required by the service's source. No production `.env` is loaded. The three allowlisted dependency images—PostgreSQL, MongoDB, and Valkey—must already be present locally; each runs in disposable storage on a new internal network with `postgres`, `mongo`, or `redis` aliases. They are not attached to production networks. The Redis dependency is pinned to `valkey/valkey:9.2.0@sha256:1c2b25b09f354c66fe994733acdf12fcfd4bdf6f3bd92b88a93a70378d884056`, with `--maxmemory 768mb --maxmemory-policy volatile-lru` and no persistence; the analytics bootstrap uses 384mb. The tool never pulls it. If absent, pull it once on the host with `docker pull valkey/valkey:9.2.0@sha256:1c2b25b09f354c66fe994733acdf12fcfd4bdf6f3bd92b88a93a70378d884056` (already pulled on 2026-11-23). API/bot/worker tests may also need provider mocks or test-mode initialization; prepare those as part of the feature task. The tool fails verification instead of falling back to production dependencies. It does not supply a complete fixture environment for every backend feature.

`deploy` requires a passed verification receipt, cleaned-up tests, an unchanged candidate, unchanged production configuration, and the same baseline production container. It preserves the previous image, then uses a single-service Compose configuration with the **exact tested image ID**, `--no-build`, `--no-deps`, and `--pull never`. It never rebuilds the candidate during deployment. Startup/readiness failure triggers a targeted rollback. Perform any additional feature-specific, non-destructive production checks required by the task; an HTTP readiness check cannot establish all external integrations.

## Frontend workflow

```bash
scripts/saas-ops preview site --port 4201
# Inspect mobile/desktop layouts and changed flows, then Ctrl-C to stop.
scripts/saas-ops build site
scripts/saas-ops verify site-<run-id> --check ops/checks/web.py
scripts/saas-ops deploy site-<run-id>
scripts/saas-ops cleanup site-<run-id>
```

Use `admin` or `docs` for those sites. `preview` installs dependencies and starts `ng serve`/Astro in a temporary source copy bound to loopback. Ctrl-C stops the process group and removes that copy. Browser requests can still point at production APIs depending on the frontend environment: use mocks or controlled test data for mutating interactions.

`build` runs `npm ci` and the production build in an unserved snapshot. `verify` serves the exact built bundle on an ephemeral loopback port and runs the supplied check with `SAAS_PREVIEW_URL` and `SAAS_TARGET`. A custom browser check can use that URL to test the built feature. The supplied `web.py` checks HTML and referenced local scripts/styles; it does not replace visual and interaction checks.

`deploy` verifies the live nginx mount, backs up the complete current bundle, copies assets first, and atomically replaces each HTML file last. It preserves the mounted directory inode, so Docker continues serving the correct directory. Obsolete HTML pages are removed; previous non-HTML assets are retained for open browser tabs. This is **per-file replacement, not an atomic whole-site switch**. The operation avoids clearing the live directory during an Angular/Astro build. A future release-directory/mount migration can provide whole-site atomic switching.

`deploy SITE_RUN --retire-chunk chunk-XXXXXXXX.js` can withdraw an obsolete integration script from the site web root. Repeat the flag for each reviewed file. Each must be an existing hashed JS chunk absent from the candidate. The rollback backup retains the files. An older tab may need to reload.

The tool verifies the served entrypoints through the exact nginx container and restores the previous bundle on failure. It never restarts nginx for asset changes. `dimadb` ships its frontend inside its container; use the container workflow for its release. Directly served `dimafx` client files are not a supported publication target; follow its isolated-copy workflow in `dimafx/AGENTS.md`.

<a id="testing-tools"></a>
## Testing tools

Three tools take the routine work out of testing a change. None of them replaces `verify`: a release still needs a check that passed against the exact candidate.

**Find the check: `scripts/find-check.mjs`.** `ops/checks/` holds about 470 checks. Ask by feature words (`scripts/find-check.mjs kokoro voice`), by source file (`scripts/find-check.mjs dimabot/src/utils/tts_usage.ts`) or for your working changes (`--changed`). Each result gives what the check proves, its target and the full `saas-ops verify` command, and says where the command comes from: the options of the check's last verify, the check's header, or a guess from the code and the fixtures folder. Confirm a guess in the check before relying on it; measured on 2026-12-06 against the 46 commands written in headers, the guess had the same options in all 46; for the target, a guess from the name and the code agreed with 183 of the 188 checks whose target is known, and it names all of `api|bot|cron` when the name does not say which. It prints no command for a check that belongs to `config-apply` or that runs against a live container or a real provider: those are not release checks. `--target`, `--run <run-id>`, `--all` and `--json` are in `--help`. Nothing is stored: it reads the checks and the receipts each time. `verify` records the check, its options, its duration and the result in the run's receipt (`check`), so a check's real command for a target is known after it next passes there.

New checks start with one line saying what they prove and then the command:

```js
// Roulette import: CSV and pasted lists are stored atomically; a bad row rejects the whole import.
// verify: scripts/saas-ops verify api-<run> --dependency mongo --dependency redis --test-env ops/checks/roulette-fixtures/test-env.json --fixtures ops/checks/roulette-fixtures --check ops/checks/roulette-import-api.mjs
```

**Backend unit tests: `scripts/unit-tests.mjs`** (also `npm test` in `dimabot/`). It runs `dimabot/src/**/*.test.ts` from the working tree in a throwaway container made from the image the live API runs: no network, read-only source, no production environment (`dimabot/.env` is never mounted). `--changed` runs the tests beside the files you changed plus the tests that import them or read them by path, wherever the changed file is (`--deep` follows importers of importers); words, a source file, a test file or a folder select tests by name; no argument runs all 344 files in about four minutes, which is a heavy job. A new or upgraded dependency is not in that image: the tool warns, and `--image <id>` takes a candidate built with `saas-ops build api`. When backend files changed and no test covers them, it says so and exits 3: that is not a pass. A large run refuses to start beside another heavy job.

**Browser checks: `ops/checks/lib/browser-kit.mjs`.** New browser checks import it instead of repeating the setup: one isolated page per layout (`layouts()` gives phone and desktop in dark, then light), a stored session (`siteSession()`, `adminSession()`), the check's own API answers, every other outside request blocked and listed, websockets closed, page errors collected, and `noOverflow`, `axe` and `shot` helpers. The site under test must be on this machine, and a write the check does not answer gets a 501 and fails `assertClean`, so a forgotten save cannot look successful. `verify` copies the `lib` folder (plain files only) beside the saved check while it runs, so `import ... from './lib/browser-kit.mjs'` works there and when the check is run directly. `ops/checks/browser-kit.mjs` is the worked example and the kit's own check. Existing checks keep their own setup; move one to the kit only when you are changing it anyway. Note that `noOverflow` also measures the body: dimasite clips sideways overflow on `html` and `body`, so the older test `document.documentElement.scrollWidth > innerWidth` cannot fail there.

**Logged in as the owner: `scripts/owner-session.mjs`.** To look at a preview or candidate with the owner's real data, `node scripts/owner-session.mjs http://127.0.0.1:<port>` (add `--admin` for the admin site) writes a Playwright storage state under `tmp/owner-session/`; in a script, import `ownerStorageState` or `ownerStorage` from `ops/checks/lib/owner-session.mjs`. The session comes from inside the API container (`/auth/mock-login` answers only there), works only for a page served from this machine, and is the owner's live account: look, do not write, never print it, delete the file when done. `--check` tells whether the login works.

Playwright and axe are installed once at `/opt/saas-browser-tools` (on disk, outside the repository and RAM-backed `/tmp`), with versions pinned in `ops/browser-tools/`. Install or repair with `sh ops/browser-tools/install.sh`; to upgrade, change the versions there first. A check run directly reads the location from `SAAS_BROWSER_TOOLS`; `verify` does not pass that variable on, so there the default path is always used. To run a browser check outside `verify`, point `SAAS_PREVIEW_URL` at a `saas-ops preview` and cap the browser as in the host rules:

```bash
SAAS_PREVIEW_URL=http://127.0.0.1:4201 systemd-run --user --scope --quiet -p MemoryMax=2G -p CPUQuota=200% nice -n 10 node ops/checks/browser-kit.mjs
```

## Rollback, cleanup, and recovery

```bash
scripts/saas-ops rollback api-<run-id>
scripts/saas-ops cleanup api-<run-id>
```

Rollback is allowed only while the receipt still matches the current release; an old run cannot overwrite a newer deployment. Cleanup checks generated names plus repository/run ownership labels and removes containers by inspected immutable ID. It never removes unrelated containers, named production volumes, or networks with remaining attachments. Failed tests can be retried after cleanup; rebuilding is required if the candidate image was removed.

Receipts, resolved Compose configuration, test logs, and rollback artifacts live outside the checkout in `~/.local/state/saas-ops/<checkout-hash>/`, with directory permissions `0700` and private JSON files `0600`. Resolved Compose files contain credentials: do not publish or paste them. Cleanup removes temporary source/dependency installations and seeded fixtures, but retains release receipts and rollback artifacts. It intentionally does not perform broad image/cache/old-asset garbage collection.

After every successful deploy the helper trims older runs of that same target: the newest 10 releases keep their stored bundle and rollback copy, older releases keep only their receipt, and candidates that were never released are trimmed once their receipt is a week old. A run that is verifying, deploying, rolling back, or holding recovery state is never trimmed. A trimmed run cannot be verified, deployed, or rolled back; build a new one. A site release stores a full copy of the live folder (which also holds every older hashed chunk), so without this rule the state directory grows by more than 1 GB per site deploy. Docker images of old container runs are not trimmed by this rule.

The same window applies to the served folder of `site`, `admin` and `docs`. Publishing never deletes old content-hashed build files (`chunk-ABCD1234.js`), so open browser tabs keep working; after each deploy the helper removes the top-level hashed files that none of the newest 10 releases use and that were not written since the oldest of them. Other files and subfolders are never removed, and nothing is removed until 10 releases with stored file lists exist. A tab still open on an older release reloads to recover. `scripts/saas-ops prune TARGET` applies the window immediately; it requires the live folder to match the current release and keeps that release's rollback working.

Operations take an exclusive per-checkout lock. SIGINT/SIGTERM invoke normal cleanup/rollback paths. A host crash or SIGKILL can interrupt those paths: use `status RUN` and `cleanup RUN` for leftover tests. A receipt stuck in `deploying`, `rolling-back`, or `rollback-failed` needs inspection of that exact target and saved artifacts (for a configuration run stuck in `config-applying`, `config-failed` or `rollback-failed`, `rollback RUN` retries the restore once the container is confirmed to be that run's); do not bypass its state checks by editing the receipt or running a stack-wide command.

These scripts prevent common targeting and lifecycle mistakes. They are not a security boundary against an agent with root access or a substitute for meaningful tests.

## Verify changes to these scripts

```bash
python3 -m py_compile ops/saas_ops.py
python3 -m unittest discover -s ops/tests -v
python3 ops/tests/docker_smoke.py
python3 ops/tests/docker_config_smoke.py
```

The unit suite simulates deployment and failures without touching production. The opt-in Docker test builds a small fixture on the locally available dimadb image, checks passing/failing runtime verification and cleanup, and confirms existing container identities are unchanged. It never deploys a production service. The opt-in configuration smoke test uses a disposable Compose project and pinned Valkey image to exercise begin, plan, apply and checks, readiness failure restoration, saved restore points, stale rollback refusal, and manual rollback; production containers are untouched.

### Isolating unrelated working changes

`build TARGET --source-dir /path/to/worktree` and `preview TARGET --source-dir /path/to/worktree`
accept an isolated worktree of this same Git repository. Prepare only the intended feature there;
the snapshot includes its current tracked and untracked project files. Invoke the helper from the
production checkout. Production Compose ownership, configuration, release baselines, run receipts,
and publication destinations still belong to that checkout. A different repository or a project
subdirectory is rejected. This lets a verified feature ship without including another contributor's
unfinished changes or altering their files.
