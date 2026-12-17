# dimacron maintainer runbook

## Scope and baseline

`cron-go-deepseek` is an isolated native Go experiment porting `dima-cron` from baseline commit `bb6f4075` (`dimabot/src/workers/` and transitive helpers). It has no production Compose file, release target, deployment wiring or rollback path. Do not expect a `saas-ops` production target here.

## Module layout

The module is `dimacron` on Go 1.25.0. Dependencies are pinned to Mongo driver v2, go-redis v9 and transitive entries in `go.mod`. The host toolchain lives at `/root/saas/tmp/cron-go-lab/go/bin/`.

- `cmd/cron/` is the single binary entry and CLI. It runs as supervisor normally and re-executes itself with `--worker=<registry-name>` as a child after validating `CRON_SUPERVISOR=true` and `CRON_WORKER_NAME`.
- `internal/supervisor/` owns child launch, env filtering, restart delay, once/dry-run flags and 25 s shutdown grace.
- `internal/registry/registry.go` holds the authoritative 31-worker list in baseline order, including metric prefixes and exact `EnabledEnv` gates.
- `internal/jobs/<name>/` holds one package per worker with `worker.go`, configuration, bounded service decisions, store wiring and tests.
- `internal/platform/` holds shared contracts and helpers such as env parsing and clamps, lazy client boundaries, logging and metrics interfaces, HTTP `Doer`, integration interfaces, keys and the common loop/backoff policy.
- `internal/adapters/` implements Mongo, Redis, HTTP, log and telemetry boundaries. `internal/integrations/` implements shared Twitch, Polar, growth, email, object store and Qdrant behavior. Shared feature packages such as `internal/streams`, `internal/ast`, `internal/usage`, `internal/defense`, `internal/timers` and others keep reusable baseline logic out of job packages. Reuse them instead of duplicating clients or helpers.
- `internal/domain/` and `internal/jobs/domainevents/` implement the 15 domain-event consumers and the durable dispatcher, lease, checkpoint and wakeup lifecycle.
- `checks/lab/` is the black-box fixture framework; `checks/cases/` contains the static runner registering all 31 workers (plus supplemental in-process checks for a few configured paths); `checks/sourceaudit/` is the source-policy auditor. `checks/CASES.md` is the case contract and gap list.

## Text and encoding contract

Go strings are native UTF-8. Never emulate JavaScript UTF-16 or use UTF-16 length rules. Choose bytes or runes deliberately for each operation. Byte limits count UTF-8 bytes and reject invalid input where the source contract does. Rune limits count Unicode code points and must never split a valid multi-byte rune. Shared helpers live in `internal/doc/utf8.go` (`RuneLen`, `LimitRunes`, `LimitRunesTail`, `LimitBytes`). Test multibyte input including accents, CJK, combining marks and four-byte emoji. `checks/sourceaudit` reports hard errors for invalid UTF-8, `unicode/utf16` imports, UTF-16 emulation, JS/Node runtime or subprocess references, and parse failures; generic subprocess use and placeholder/TODO markers are review findings, not pass claims.

## Supervisor and loop behavior

`--dry-run` prints each spec's inert description before setup and performs no connections or writes. `--once` means one bounded pass or tick, not a daemon run. A worker exits zero only when the pass succeeds. A failed pass, setup error, watchdog stall, interrupted `--once` or failed domain drain exits nonzero. The supervisor with `--once` waits for all children, performs no restarts, and returns nonzero if any child failed. Long-running failed passes follow each worker's `OnFailure` policy. Do not treat `--once` or the static cases binary as proof of multi-tick scheduling, wall-clock cadence or long-running restart behavior; the required supervisor check covers only the lifecycle steps it actually exercises.

## Offline unit checks and host caps

Run these from `/root/saas/cron-go-deepseek` with the fixed local toolchain and offline module resolution:

```sh
export PATH=/root/saas/tmp/cron-go-lab/go/bin:$PATH
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOFLAGS=-mod=readonly
export GOENV=off GOWORK=off GOTELEMETRY=off
export GOCACHE=/home/dev/.cache/go-build GOMODCACHE=/home/dev/go/pkg/mod
go vet ./...
go test -race ./...
go run ./checks/sourceaudit
```

The mocked adapter unit test is also offline and requires no Docker: `python3 /root/saas/cron-go-deepseek/verify_candidate_test.py`.

Before any heavy command, check `uptime`, `free -m` and `ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head`. Start only when load is at most about 8 and available memory is at least the job cap plus 3 GiB (never below 8 GiB for an uncapped job). Run one heavy job at a time and serialize with other agents. Cap vet/test/sourceaudit compile jobs with `systemd-run --user --scope --quiet -p MemoryMax=4G -p CPUQuota=400% nice -n 10`. Stop leftover dev servers, previews and browsers before building. Never run watch mode or leave a background command running.

Unit tests inject fake `Vars`, `Clock`, `Log`, `Metrics`, stores and integration interfaces. They must use no real Mongo, Redis/Valkey, Twitch, Polar, OpenRouter, Qdrant, email, growth or S3 service, no production data or secrets, and no real sleeps. `go vet`, race tests and sourceaudit do not exercise a container image or real provider responses.

## Isolated candidate verification

`verify_candidate.py` is the no-argument wrapper for the only supported target, `cron-go-lab` (`python3 cron-go-deepseek/verify_candidate.py` from the repository root; any argument is rejected). It imports `ops.saas_ops`, takes the normal shared checkout lock plus its lab lock, stores private state under ignored `tmp/cron-go-lab/ops-state`, and disables production, Compose, deploy, rollback, config, preview, publish and prune paths. It always runs build, source-snapshot fixture compile, verify with disposable `mongo` and `redis` dependencies, and cleanup. There is no manual fixture executable to build or maintain.

### Fixture compile, digests and diagnostics

- Existing `tmp/cron-go-lab/fixtures` must be absent, empty, or contain only a plain executable file named `cases`; symlinks, extra files, wrong names or non-executables are refused before build. Any existing `cases` is cleared and never trusted.
- `ops.build` snapshots the source. `verify_candidate.py` validates `tmp/cron-go-lab/ops-state/<run>/source` (no symlinks or special files; non-empty `go.mod`, `go.sum`, `cmd/cron/main.go`, `checks/cases/main.go`, `checks/lab/lab.go`, `internal/widgets/dbd.json`) and requires its tree hash to match the run receipt's `source_digest`.
- The cases runner `./checks/cases` is compiled offline from that exact saved snapshot with the fixed host toolchain `/root/saas/tmp/cron-go-lab/go/bin/go` and fixed cache directories `/home/dev/.cache/go-build` and `/home/dev/go/pkg/mod`: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOENV=off GOWORK=off GOTELEMETRY=off GOCACHE=... GOMODCACHE=... GOTMPDIR=<tmp/cron-go-lab/gotmp> GOMAXPROCS=2`, command `go build -mod=readonly -trimpath -buildvcs=false -p 2 -o <staging>/cases ./checks/cases`, timeout 900 s. The toolchain and cache paths must exist without symlinks.
- The staged binary is validated as a non-empty regular 64-bit little-endian Linux amd64 static ELF with no `PT_INTERP` interpreter, then installed atomically from a private `0700` staging directory into `tmp/cron-go-lab/fixtures` (`0700` directory, `0700` `cases`); the staging directory is removed even on failure.
- Fixed inputs `checks/verify.sh` and `checks/test-env.json` must be plain regular UTF-8 files with no symlinks in their paths; the test environment must be a JSON object of uppercase names with string values. The run receipt records `source_digest`, `fixture_digest`, `test_env_digest` and `check_digest`. Source, check, test-env and fixture digests are rechecked after compile, before verify, and after verify; any mid-run change aborts and cleans up.
- Compile/check subprocess output is bounded to a 64 KiB tail, error messages include at most the last 4 KiB, and timeouts kill the process group (SIGTERM, then SIGKILL). The check runs as `sh /tmp/saas-check.sh` via the guarded docker exec for the active run (sha256 container ID, exact env and interpreter only); its bounded output is echoed to stdout and its tail is saved privately as `0600` `<run>/check.log` (test logs are saved privately as `test.log` by `saas-ops`).

### Test limits, isolation and cleanup

- The test container uses `test_memory=3g`, `--cpus 2`, `--pids-limit 512`, `--security-opt no-new-privileges`, `--cap-drop ALL`, and an internal private network when dependencies exist; the lab target's PID 1 command is the inert non-root `sleep 86400`, while the production image CMD remains `/app/cron`. The image runs as uid 10001, sets `GOMAXPROCS=1`, and includes `python3` (for the check's loopback Qdrant fixture), `ffmpeg`, `yt-dlp` and the clip font.
- Disposable dependencies `mongo` and `redis` use local images only, each with `--memory 1g --cpus 1 --pids-limit 256 --security-opt no-new-privileges` on the private internal network. A scoped guard adds exactly `--ulimit nofile=65536:65536` to the owned disposable `mongo` container (`mongod --bind_ip_all`) and rejects altered flags, labels, network, limits or image.
- `checks/verify.sh` starts the candidate supervisor itself under `checks/test-env.json` (synthetic credentials only, loopback provider URLs at `127.0.0.1:1`, loopback Qdrant fake on `127.0.0.1:16333` started before the supervisor). Disposable `mongo`/`redis` are the only non-loopback destinations. `checks/test-env.json` also contains loopback `S3_ENDPOINT`, `S3_ENDPOINT_URL` and `S3_PUBLIC_URL` for the supervisor/container env; the media-optimize child cases deliberately omit `S3_ENDPOINT` and `S3_PUBLIC_URL` and use path-style `S3_ENDPOINT_URL` like the baseline, so explicit `S3_PUBLIC_URL` handling is unit-covered rather than binary-exercised (the Go fallback `https://<bucket>.<region>.undefined` is not fetched by media-optimize).
- Fixture children never inherit the runner environment: the lab builds env from scratch per invocation, rejects proxy variables case-insensitively, and requires loopback-only URL/host values with no credentials, numeric ports, allowed schemes, and no reserved env overrides. No test may point at a live `.env`, production queues, databases, Twitch, Polar, OpenRouter, Resend, growth or S3.
- `checks/verify.sh` has a 270 s internal deadline and a 300 s total cap; docker exec checks time out at 300 s. The check verifies the non-root inert PID 1 placeholder, starts the supervisor, requires all 31 workers and all 15 domain-event consumer children stable (non-root, `GOMAXPROCS=1`, bounded cgroup tasks with no pids-limit failures), kills and restarts `timer` while preserving every other process, verifies graceful SIGTERM shutdown with no zombies or survivors, runs supervisor `--dry-run`, empty-state supervisor `--once` (8 gated workers disabled), and a `--once` failure aggregation case, runs all 31 worker dry-runs with no connection env, checks no Node executable or process exists, runs the compiled cases and requires exactly one `ok` line per worker plus `<31 passed, 0 failed>`, then checks final supervisor readiness and shutdown. These are required checks, not proof of parity until actually run successfully.
- Before a candidate run, require at least 8 GiB available memory (3 GiB test container + 1 GiB Mongo + 1 GiB Redis + 3 GiB host headroom) and serialize under `systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10`.
- Cleanup is unconditional: the run's finally path calls `ops.cleanup(run_id)` on success or failure (removing disposable containers, network and run resources); a cleanup error is reported separately without masking the original failure. Staging directories are always removed. SIGINT/SIGTERM exits 130; any retained lab state stays under ignored `tmp/cron-go-lab` for inspection.

## Limits and reporting

Fake providers cover only configured loopback and synthetic paths. Twitch Helix, OpenRouter and Resend production hosts are hardcoded or restricted, and configured growth requires its private exact URL, so live provider interoperability, real rate limits and external payload behavior remain unverified outside local mocks and unit fakes. Supplemental in-process checks (currently in the `timer`, `temporary-roles`, `growth-commercial` and `growth-delivery` case files) call real Go job entry points over the disposable fixture with fake clocks/transports and are not `/app/cron` binary coverage; see `checks/CASES.md`.

Telemetry keeps the version-1 bounded envelope and Redis script, but the Node-only `event_loop_p99_ms` runtime metric is omitted. Go samples `rss_bytes`, `heap_bytes`, `cpu_cores` and `telemetry_dropped` with Go runtime and process definitions, so these gauges are not Node-equivalent measurements. All other documented metric names, outcomes, phases, health fields and log keys still require contract inspection.

Unit coverage proves isolated decisions, pure helpers, fakes and source policy. It does not prove image parity. The lab candidate check exercises the exact `/app/cron` image for the covered supervisor, dry-run, once/shutdown and fixture cases, but still does not prove every path in `PARITY.md`, `CASES.md`, long-running multi-tick schedules/cadence/lock renewal or real provider integration. Report test results only after actually running the named check, and state gaps explicitly rather than inferring confidence. This runbook itself makes no claim that any check passed.
