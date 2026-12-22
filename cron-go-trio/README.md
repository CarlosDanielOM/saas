# Go cron workers

This Go 1.25 module (`dimacron`) runs the production cron service via [saas-ops](../ops/README.md#cron-workers). The reference is [the supervisor](../dimabot/src/workers/cron.index.ts), its 31 jobs plus the Go-only `billing-emails` and [15 consumer definitions](../dimabot/src/domain_events/domain_event_consumers.ts) at that revision. Use [PARITY.md](PARITY.md) for what to compare and where the evidence stops.

**Tests are isolated.** The standalone lab cannot deploy. Never start the binary on the host, use Compose, load a real environment file, mount live data or point tests at existing services. Even a single pass can remove roles, send chat or mail, record charges and delete data. Use synthetic records, fake credentials and local provider doubles throughout. Leave the live service running during tests.

## How work runs

- [cmd/cron](cmd/cron) creates one `core.NewEnv(args)` per process, handles signals and closes the environment on exit. [The supervisor](internal/supervisor) reexecutes the binary with `--worker=<name>` in [registry order](internal/registry/registry.go). Only literal `false` disables a gated entry. A failed child gets its own restart timer. Normal shutdown allows 25 seconds across children.
- `--dry-run` describes a worker without setup. `--once` requests its bounded one-shot path. Both suppress automatic relaunch. The domain dispatcher alone starts children with `--consumer=<id>` and IPC on fd 3. In steady state the full tree has 47 Go processes. In once mode dispatch precedes the consumer passes.
- Each job exports `Run(context.Context, *core.Env) error`. For [shared loop](internal/core/loop.go) jobs, `core.Run` takes a `core.Spec` whose setup returns a `Runtime`. A pass returns an `Outcome` and an error. A partial failure sets `Failed`. An aborted pass supplies a nil outcome to the delay function and invokes the failure policy. Either fails once mode. Drain ready work promptly and keep source-specific limits, leases and retries. Custom loops can report item failures in storage even on exit zero.
- [Core services](internal/core/types.go) expose a clock, variables, HTTP transport, structured logs, metrics and lazy MongoDB and Redis clients. Pass the request context and deadline. Inject `core.MapVars`, a clock or a transport before first use. Close dedicated clients in the job. Keep raw payloads, identifiers and secrets out of diagnostics and metric labels.
- [Domain handlers](DOMAIN.md) receive a validated event. Return `domain.Missing` for a recoverable prerequisite and propagate required effect errors. [Commands](internal/commands) compose the [AST engine](AST.md) with authorization, state and Twitch delivery. Render once and process references in order. Use `twitch.New(env)` for shared credentials and Helix. Bot moderation pairs the bot token with the bot moderator ID.
- [Billing](internal/billing/README.md) and [growth](internal/growth/README.md) share the process environment. Keep usage IDs stable across retries. Drain producer work with `growth.New(env).Close(ctx)`. The supervisor separates commercial and ingest credentials. Ingest workers receive no producer HMAC key.
- Strings are native UTF-8. Use bytes for hashes, wire lengths and byte-priced inputs, runes for character limits. Exercise emoji, combining marks, non-Latin text and exact cutoffs. The port has no JavaScript runtime or UTF-16 emulation.

See [CONTRACT.md](CONTRACT.md) for package boundaries and hook signatures.

## Isolated verification

The parent operator owns all heavy work. Finish edits and prepare the offline Go 1.25 module and build caches before taking a snapshot. From the repository root export `GOMODCACHE` and `GOCACHE` as absolute paths to those prepared caches. Keep scratch files under `tmp/cron-trio-lab/`. Fixture compilation uses the local toolchain with module downloads disabled. The [image build](Dockerfile) has separate base image, Go module, Alpine package and yt-dlp dependencies. Do not assume a cold image build works offline.

Before **each** heavy step check the host as directed by the [workspace guide](../AGENTS.md).

```sh
uptime
free -m
ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head
```

Run only one heavy job across the host. Wait if load exceeds about 8 or another build, preview or browser is active. Keep 3 GB available for the SaaS. Allow at least 9 GB available before a 6 GB capped build and 8 GB before verification with its 3 GB test container and two 1 GB dependencies. Stop your own heavy work and report if load exceeds 16, available memory falls below 3 GB or a live cron worker exits.

For a standalone lab run use [the adapter](verify_candidate.py). It shares the checkout lock with `saas-ops`, stores private state under `tmp/cron-trio-lab/ops-state` and has no Compose or release target. Run each command separately, rechecking resources between steps. Set `RUN` to the exact `cron-trio-lab-…` ID printed by build.

```sh
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 python3 -B cron-go-trio/verify_candidate.py build
```

```sh
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 python3 -B cron-go-trio/verify_candidate.py fixture "$RUN" --go /root/saas/tmp/cron-go-lab/go/bin/go
```

```sh
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 python3 -B cron-go-trio/verify_candidate.py verify "$RUN"
```

Save the run ID, source and fixture digests, image identity, smoke line, case output and any failures. Clean up the same run even after failure or interruption.

```sh
python3 -B cron-go-trio/verify_candidate.py cleanup "$RUN"
```

The adapter builds a static Linux amd64 case runner from the saved source and checks its SHA-256 digest before staging. It checks the current and saved project against the receipt around verification. Any project edit requires a fresh build. Never copy in a replacement fixture or bypass a refusal.

## Reading the evidence

[The check](checks/verify.sh) starts under an inert PID 1 on an internal network with disposable MongoDB and Redis. It checks the nonroot image, media tools and font, then watches the full tree, kills only the lab dashboard worker, checks its replacement, probes a loopback Qdrant double and requests clean shutdown. Record sampled task count, kernel peak if available and limit hits. The 512-task limit includes runtime threads and subprocesses. `GOMAXPROCS=1` per lab process does not cap total threads.

Dry runs precede the sequential [cases](checks/cases). The 300-second budget reserves 80 seconds for preflight, smoke and dry runs, 205 for stores, cases and shutdown, and 15 for cleanup. The [fixture API](checks/lab/README.md) limits all cases to 180 seconds, each case to 90 and each invocation to 30. Check the per-worker output and final count. Report binary passes, injected calls and simulated failures separately. Offline package tests and [source audit](checks/sourceaudit) are separate evidence. Neither runs as part of these four commands.
