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

## Text and encoding contract

Go strings are native UTF-8. Never emulate JavaScript UTF-16 or use UTF-16 length rules. Choose bytes or runes deliberately for each operation. Byte limits count UTF-8 bytes and reject invalid input where the source contract does. Rune limits count Unicode code points and must never split a valid multi-byte rune. Shared helpers live in `internal/doc/utf8.go` (`RuneLen`, `LimitRunes`, `LimitRunesTail`, `LimitBytes`). Test multibyte input including accents, CJK, combining marks and four-byte emoji. `checks/sourceaudit` rejects invalid UTF-8, UTF-16 imports or emulation, JS/Node subprocess references, and placeholder code.

## Supervisor and loop behavior

`--dry-run` prints each spec's inert description before setup and performs no connections or writes. `--once` means one bounded pass or tick, not a daemon run. A worker exits zero only when the pass succeeds. A failed pass, setup error, watchdog stall, interrupted `--once` or failed domain drain exits nonzero. The supervisor with `--once` waits for all children, performs no restarts, and returns nonzero if any child failed. Long-running failed passes follow each worker's `OnFailure` policy. Do not treat `--once` as proof of multi-tick scheduling or restart behavior.

## Unit checks on the host

Run these from `/root/saas/cron-go-deepseek` with the local toolchain and offline module resolution.

```sh
export PATH=/root/saas/tmp/cron-go-lab/go/bin:$PATH
export GOPROXY=off GOTOOLCHAIN=local GOFLAGS=-mod=readonly
go vet ./...
go test -race ./...
go run ./checks/sourceaudit
```

Before any heavy command, check `uptime`, `free -m` and `ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head`. Start only when load is at most about 8 and at least 8 GB of memory is available. Run one heavy job at a time and serialize with other agents. Wrap compile or test jobs in `systemd-run --user --scope --quiet -p MemoryMax=4G -p CPUQuota=400% nice -n 10` (or a larger cap allowed by the host rules, with cap plus 3 GB available). Stop leftover dev servers, previews and browsers before building. Never run watch mode or leave a background command running.

Unit tests inject fake `Vars`, `Clock`, `Log`, `Metrics`, stores and integration interfaces. They must use no real Mongo, Redis/Valkey, Twitch, Polar, OpenRouter, Qdrant, email, growth or S3 service, no production data or secrets, and no real sleeps. `go vet`, race tests and sourceaudit do not exercise a container image or real provider responses.

## Fixture and candidate verification

Build the black-box fixture runner as a static Linux binary into the fixed fixture directory, which must contain only one plain executable named `cases` (no symlink or extra file).

```sh
mkdir -p /root/saas/tmp/cron-go-lab/fixtures
CGO_ENABLED=0 GOOS=linux go build -mod=readonly -trimpath \
  -o /root/saas/tmp/cron-go-lab/fixtures/cases ./checks/cases
```

The fixed test-only adapter `verify_candidate.py` takes no arguments and supports only target `cron-go-lab`. It imports the existing `ops.saas_ops` library, uses its lock, snapshot, verify and cleanup safeguards, stores private state under ignored `tmp/cron-go-lab`, and runs build, verify and cleanup under the shared checkout lock. It suppresses production, Compose, deploy, rollback and config paths. Its own `verify_candidate_test.py` uses mocked operations only.

`verify_candidate.py` invokes `checks/verify.sh` with disposable Mongo and Redis dependencies and `checks/test-env.json`. The check verifies the non-root inert PID 1 placeholder, starts the candidate supervisor itself, checks 31 stable children, a single-child restart, graceful shutdown with no survivors, all 31 dry-runs without connection env, absence of Node, and the compiled cases. The Dockerfile builds a static `CGO_ENABLED=0` binary and runs as non-root uid 10001 with ffmpeg, yt-dlp and the clip font. Under the adapter workload require at least 8 GB available (3 GB test container, 1 GB per dependency and 3 GB host headroom), and serialize the run under `systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10`.

Never point tests at a live `.env`, production queues, databases, Twitch, Polar, OpenRouter, Resend, growth or S3. Fixtures use only synthetic credentials, loopback provider mocks and disposable MongoDB on `mongo` port 27017 plus Redis on `redis` port 6379. No check may weaken the loopback-only provider policy.

## Limits and reporting

Fake providers cover only configured loopback and synthetic paths. Twitch Helix, OpenRouter and Resend production hosts are hardcoded or restricted, and configured growth requires its private exact URL, so live provider interoperability, real rate limits and external payload behavior remain unverified outside local mocks and unit fakes.

Telemetry keeps the version-1 bounded envelope and Redis script, but the Node-only `event_loop_p99_ms` runtime metric is omitted. Go samples `rss_bytes`, `heap_bytes`, `cpu_cores` and `telemetry_dropped` with Go runtime and process definitions, so these gauges are not Node-equivalent measurements. All other documented metric names, outcomes, phases, health fields and log keys still require contract inspection.

Unit coverage proves isolated decisions, pure helpers, fakes and source policy. It does not prove image parity. The lab candidate check exercises the exact `/app/cron` image for the covered supervisor, dry-run, shutdown and fixture cases, but still does not prove every path in `PARITY.md`, `CASES.md` or real provider integration. Report test results only after actually running the named check, and state gaps explicitly rather than inferring confidence. This runbook itself makes no claim that any check passed.
