# Mongo maintenance launcher

**Planning tool, not released.** A static Go binary (standard library only, offline build) mounted as a
*temporary* Compose entrypoint on the existing `api`, `bot`, `cron`, `dimadb` and `analytics` images. It needs
no application code. Its job: a replaced container stays closed (it runs no app code at all) until the
writer pause is `open` **and** the container's Mongo URI matches the recorded authority. Then it replaces
itself with the image's own command through `syscall.Exec`: same PID 1, argv, environment and working
directory. `cron` therefore runs `/app/cron` as PID 1 again.

This is a controlled replacement after the existing services drain. It does not quiesce apps that are
already running. After exec the pause file no longer controls that process. To close again, replace the
container: the launcher holds the new one closed.

## Behavior

- **Fail closed.** No app starts if a setting is missing or invalid, if a control file is missing,
  malformed, a symlink, larger than 64 KiB, writable by group or others, or not on a read-only mount, if
  the checksum is bad, if an epoch goes backwards, if the authority differs from
  `DIMA_LAUNCHER_EXPECT_AUTHORITY`, if the URI does not match an authority target, or if the `open` epoch is
  not newer than the authority epoch (a stale `open` never starts clients). It also stays closed when the
  command is not found or the acknowledgement cannot be removed. Configuration errors keep the process
  alive and closed. Readiness then answers 503. Only SIGTERM, SIGINT or SIGQUIT end it, with exit 0.
- **Readiness** listens only on `127.0.0.1` (tcp4), and only for `api` `:3000/config/site/analytics`,
  `analytics` `:3210/health` and `dimadb` `:80/api/health`. `bot` and `cron` have no listener. That path
  answers 200 with a JSON state body when the configuration is valid. Every other path answers 503.
  `saas-ops` readiness and the analytics Docker health check run inside the container, so they pass while
  the container is closed. Other containers cannot reach the listener. The listener is closed before exec.
- **Acknowledgements** are compatible with `ops/mongo-maintenance/src/writer-pause.mjs`. Every second the
  launcher writes `ACK_DIR/<instance>.json` `{instance, epoch, state, inflight: 0, at}` for the epoch it just
  read: `paused` or `draining` as read, and `unknown` (epoch 0 if unreadable) when the file is invalid or
  is `open` but blocked. It never writes `open`. It removes its acknowledgement before exec. It never forks,
  so `pause status` reports `no acknowledgement` for a started command. It never reports a drained child.
- **Pause format** is read with the reference decoder rules: exact fields, `dima-writer-pause/1`, safe integer
  epoch ≥ 1, SHA-256 of the canonical JSON. It is stricter on one point: text fields must be JSON strings.
  Keep reasons in ASCII (a surrogate pair split by the controller's 200-character cut fails closed).
- **URIs** are compared by normalized hosts (lower case, default port 27017, sorted), database (default
  `test`), `replicaSet` and `tls`/`ssl`. Credentials are ignored and never logged. Unknown and duplicate options are rejected.
  `mongodb+srv`, sockets, duplicate hosts and disabled TLS checks are refused.
- **Transport.** The remote authority is `10.10.0.21:27017/domdimabot`, `rs0`, with `tls=true` by default.
  The owner deferred TLS for this migration only, so the unencrypted private-network endpoint is available
  **only when selected on both sides**: `authority write --private-network` on the host and
  `DIMA_MONGO_PRIVATE_NETWORK=1` in the container (exactly `1`, and only with `DIMA_LAUNCHER_EXPECT_AUTHORITY=remote`).
  In that mode the container's URI must name exactly one `authSource=admin` and carry no TLS option at all
  (`tls`, `ssl`, `tlsCAFile`, `tlsInsecure`, ...). A private record read by a TLS container, a TLS record read by
  a private container, or a URI of the other transport is a transport mismatch and stays closed. Nothing falls
  back from one transport to the other. Local records are not affected by the selection.
- **dimadb** checks `DIMADB_MONGO_DIMABOT`. Today it is empty and there are no saved connections, so use
  `DIMA_LAUNCHER_DIMADB_MONGO=unconfigured` (gate only). The launcher then refuses to start if that
  variable, or any other `DIMADB_MONGO_*`, is set. A new or unreadable `connections.json` blocks release until the console configuration is reviewed.

## Files and mounts (`<state>` = private on-disk directory, not `/tmp`, not the repo)

| Host path | Container path | Mode |
|---|---|---|
| `<state>/launcher-bin/launcher` (from `build.sh`, record its SHA-256) | `/opt/dima-launcher/launcher` | dir 755, file 755, mounted **read-only** |
| `<state>/control/writer-pause.json` (`maintenance-ctl pause …` only) | `/run/dima-maint/writer-pause.json` | dir 755, files 644, mounted **read-only** |
| `<state>/control/mongo-authority.json` (`launcher authority write` only) | `/run/dima-maint/mongo-authority.json` | same mount |
| `<state>/acks/` | `/run/dima-acks` | dir **1777** (cron runs as 10001, analytics as `node`, the others as root), read-write |

Authority file (no credentials): `{format: "dima-mongo-authority/1", authority: local|remote, epoch,
changedAt, reason, targets: [{hosts, database, replicaSet, tls}], checksum}`. The checksum covers the
canonical JSON of the other fields. The operator writes and reads it on the host:

```sh
tmp/mongo-launcher/launcher authority write --file <state>/control/mongo-authority.json \
  --authority local --target 'mongodb:27017/domdimabot' --reason 'pre-window'
tmp/mongo-launcher/launcher authority write --file <state>/control/mongo-authority.json \
  --authority remote --target '10.10.0.21:27017/domdimabot?replicaSet=rs0&tls=true' --reason 'cutover decided'
tmp/mongo-launcher/launcher authority show --file <state>/control/mongo-authority.json
# Private network instead of TLS (owner-approved for this migration only): the flag on every remote write
# and on show; the target says tls=false and never carries authSource or credentials.
tmp/mongo-launcher/launcher authority write --file <state>/control/mongo-authority.json \
  --authority remote --private-network --target '10.10.0.21:27017/domdimabot?replicaSet=rs0&tls=false' --reason 'cutover decided'
tmp/mongo-launcher/launcher authority show --file <state>/control/mongo-authority.json --private-network
```

`--private-network` is refused with `--authority local`. A pre-decision abort writes local without it; the
previous record of either transport only bounds the epoch. `show` refuses a record of the other transport.

Use exactly one target as shown for each authority. The four live Mongo clients used the
same local host and explicit database at inventory time. Recheck before any changes.

## Compose override per service (config workflow, one `config-begin` per target first)

Common additions. Values are not secret, so they go in Compose `environment`, never in `.env`:

```yaml
    volumes:
      - {type: bind, source: <state>/launcher-bin, target: /opt/dima-launcher, read_only: true, bind: {create_host_path: false}}
      - {type: bind, source: <state>/control, target: /run/dima-maint, read_only: true, bind: {create_host_path: false}}
      - {type: bind, source: <state>/acks, target: /run/dima-acks, bind: {create_host_path: false}}
    environment:
      DIMA_LAUNCHER_INSTANCE: api            # bot | cron | analytics | dimadb
      DIMA_WRITER_PAUSE_FILE: /run/dima-maint/writer-pause.json
      DIMA_WRITER_PAUSE_ACK_DIR: /run/dima-acks
      DIMA_LAUNCHER_AUTHORITY_FILE: /run/dima-maint/mongo-authority.json
      DIMA_LAUNCHER_EXPECT_AUTHORITY: local  # change to remote in the same edit as the remote URI
      # Private network only: add in that same edit, on all five services (dimadb included), never with local.
      # DIMA_MONGO_PRIVATE_NETWORK: "1"
```

Private-network URIs: `mongodb://USER:PASS@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0`,
with no TLS option.

| Target | `entrypoint` | `command` (unchanged) | Mongo variable checked |
|---|---|---|---|
| `api` | `["/opt/dima-launcher/launcher", "--", "docker-entrypoint.sh"]` | `node dist/server/index.js` | `MONGO_URI` |
| `bot` | same | `node dist/bot/index.js` | `MONGO_URI` |
| `cron` | `["/opt/dima-launcher/launcher", "--"]` | `["/app/cron"]` (the helper requires it unchanged) | `MONGO_URI` |
| `analytics` | same as `api` | `node src/index.mjs` | `MONGO_METRICS_URI` |
| `dimadb` | same as `api` | add `["node", "server/index.mjs"]` (it relies on the image CMD, and a Compose `entrypoint` drops it) + `DIMA_LAUNCHER_DIMADB_MONGO: unconfigured` | `DIMADB_MONGO_DIMABOT` |

Node images keep their own `docker-entrypoint.sh` in the chain. It execs `node`, so PID 1 ends as `node …`.
`rehearse.py` asserts these image entrypoints and commands before it runs.

## Operator order (fits `ops/mongo-maintenance/README.md`)

This is a startup guard only. Follow the migration guide for the full sequence. Before any
replacement, close checkout, route protected traffic to the independent receiver, drain
existing writers and verify shutdown behavior. An acknowledgement from a replacement
cannot establish that its predecessor drained.

1. Prepare the local authority record and install the pause control before the window.
   Establish and verify a guarded local baseline before freezing data. An automatic
   restore to an unguarded app can immediately restart local writes. Never begin a
   switch whose rollback would bypass the guard. Use an empty acknowledgement
   directory without pre-created files owned by another user.
2. After drain, close the pause control. Run `config-begin` for **every** affected target before
   editing shared settings. Apply reviewed overrides with `config-plan` and serial
   `config-apply RUN --check launcher-closed.sh`. Abort on any automatic restore.
   The first restore can bring back the plain app. Recheck writers before continuing.
3. Check PID 1 and fresh paused acknowledgements on all five containers independently.
4. After the verified copy, repeat the configuration workflow for the remote URIs and
   expected authority while closed. Keep dimadb unconfigured. Verify each client separately.
   For the private network, the same edit adds `DIMA_MONGO_PRIVATE_NETWORK: "1"` to all five.
5. Only after recording the remote decision, write the remote authority (`--private-network`
   when that transport was chosen) and run
   `/opt/dima-launcher/launcher status --expect match` inside each paused container.
   Complete expiry activation and controlled replay per the guide before releasing ordinary
   writers. This guard alone cannot stage payment consumers separately.
6. On a pre-decision abort, restore the local settings and authority, verify them and
   reconcile protected deliveries locally before release. Never reopen local after remote writes.
7. A release must have a newer epoch than the authority decision. After release each
   container execs its command once. Removing the override later restarts the app directly.

[`launcher-closed.sh`](launcher-closed.sh) verifies the target, PID 1, a valid authority record,
the intended Mongo endpoint and a fresh acknowledgement for this pause epoch. The separate `match` check is required before release because remote
clients are staged while authority still belongs to the local database.

`status --expect closed|paused|match|start` is read-only. Exit 0 means the expectation holds, 3 means it does
not, 2 means a usage error. It prints the evaluation as JSON with no URI or credentials.

## Build and tests

```sh
ops/mongo-launcher/build.sh                     # offline, static, prints SHA-256 → tmp/mongo-launcher/launcher
(cd ops/mongo-launcher && GOTOOLCHAIN=local GOPROXY=off ../../tmp/cron-go-lab/go/bin/go test -count=1 ./...)
python3 ops/mongo-launcher/rehearse.py          # Docker: disposable containers from the current images
python3 ops/mongo-launcher/rehearse.py --private-network   # same, for the private-network transport
```

The Go tests use Node with the real `writer-pause.mjs`. They cover encodeState vectors (escapes, emoji,
U+2028), acknowledgements accepted by `drainStatus`, URI parsing, every closed case, the private-network selection and
its transport mismatches, and an exec that keeps the PID and removes the acknowledgement. `rehearse.py` reads production only through `docker inspect`. It runs
nine containers with `--network none`, a read-only root, fake URIs and no env files. They release into
`sleep` or an idle `node -e`, never an app. The test covers: missing and malformed files; drained
acknowledgements; open with the wrong authority; stale open; release with PID 1 and argv kept, no
acknowledgement left and listener closed; a stale local URI, a set dimadb URI, a writable control mount and
a missing setting, all staying closed; and SIGTERM exiting 0.
