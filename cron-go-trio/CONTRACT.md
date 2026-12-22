# Cron port contract

Module `dimacron`, Go 1.25. Read [core types](internal/core/types.go) for the exact injected API. Use durations and contexts. All services are process local. No connections in init, registration, configuration or dry runs.

| Owner | Paths and entry points |
| --- | --- |
| Architect | go.mod, AGENTS.md, CONTRACT.md and internal/core except loop*.go and backoff*.go. Parent does offline tidy including go.sum. |
| Loop | internal/core/loop*.go and backoff*.go. Run(ctx context.Context, env *Env, spec Spec) error, IdleBackoff() func(bool) time.Duration, BurstBackoff(burst int) func(*Outcome) time.Duration. |
| Process | cmd/cron and internal/supervisor.Run(ctx context.Context, env *core.Env) error. Construct core.NewEnv(os.Args[1:]), call env.Close(ctx) on exit. |
| Registry | internal/registry.All() []core.Worker and Lookup(name string) (core.Worker, bool). |
| Job owners | internal/jobs/<workernamewithoutdashes>.Run(ctx context.Context, env *core.Env) error for each supervisor entry. |
| Domain | internal/domain shared event contracts and persistence. Job domainevents owns dispatcher and per-consumer isolation. |
| Shared feature owners | internal/twitch, internal/billing, internal/growth, internal/ast. Feature packages never import jobs, registry or supervisor. |

Use `core.Run(ctx, env, core.Spec{...})` for runWorker ports. Setup captures env and receives the stopping context. Check stopping between items. Loop provides a pass context for work in flight. Delay receives nil on an aborted pass. Capture extra job-specific pacing state in setup. Use env.Stdout for dry runs. env.HasArg("--once") and env.HasArg("--dry-run") check exact flags. env.Metrics.Observe takes an empty outcome for the default. env.Log.Info/Warn/Error accept message and core.Fields (nil allowed).

## Package boundaries

Use the feature owner's package reference for method signatures. Pass the same process Env into each client. Put shared operations there so jobs and consumers can call the same code. Keep the dependency direction from process to registry to jobs to feature packages to core. Inject callbacks at composition time for dependencies that would point back up.

- `internal/twitch` owns `twitch.New(env) *Client`, account and token refresh, Helix and chat send. Moderation uses the bot token and bot moderator ID together. Only retry as allowed for each operation.
- [internal/billing](internal/billing/README.md) owns `billing.New(env) *Client`, Polar, entitlement and balance access, cache fencing, local debits and durable usage enqueue. Preserve native USD in cost, cents in _cost.amount, and separate billed credits. No repeat debit when resolving pending speech.
- [internal/growth](internal/growth/README.md) owns `growth.New(env) *Client`, producer attribution, pseudonyms, deduplication and outbox writes. Call its Close(ctx) before process shutdown when producing events. Ingest and commercial delivery run in separate job processes with separate credentials. Producers never import those jobs.
- `internal/domain` owns validated Event, Handler, Missing and delivery operations. [DOMAIN.md](DOMAIN.md) specifies all 15 bindings. The dispatcher owns leases, checkpoint advancement, clocks and retry budgets. Feature handlers own idempotency of their effects.
- `internal/ast` owns command parsing, authorization, rendering and delivery, including ordered references. Render once, drain references once. Job and event callers supply origin and verified actor context. Use shared Twitch delivery.

## Runtime invariants

Keep the 31 original definitions in the order of dimabot/src/workers/cron.index.ts at bb6f4075. Prefix is the exact source basename without .worker.ts, including the two hyphenated exceptions. Only literal false disables an enabledEnv worker. Re-exec /app/cron with --worker=<name> and preserve --once and --dry-run. --consumer=<id> is private to domain-events. No dotenv reads. Remove growth credentials per resolveWorkerLaunch before spawning.

One pass has a finite bound. Do not sleep with ready work unless the specific source requires a burst limit, provider delay, lease or retry wait. Keep the source's queue names, key types, BSON types, TTLs, ordering and per-item retry/failure semantics. Use atomic claims and conditional acknowledgements. Redis hints never replace durable polling. No global automatic request retries on ambiguous writes.

For the shared loop, only an aborted pass applies OnFailure. Partial failures report a failed batch. In once mode either failure returns an error. Probe before the first pass and at most every 30 s, bounded by 2 s. A probe failure never invents a zero backlog. A successful nonempty pass updates last success. Watchdog applies to startup and pass. On normal stop, finish in-flight work, close job resources and flush before the supervisor's 25 s deadline. Core providers close at process exit.

Use env.Vars.Get or Lookup for credentials. env.HTTP.Do returns redirect responses for the feature to handle explicitly. Attach context and the source-specific request deadline. Never log tokens, request bodies, raw provider errors or credential-bearing URLs. Metric labels must be bounded and free of identifiers.

## Core services

`core.NewEnv(args []string) *core.Env` copies the flags and creates lazy providers. In offline tests replace Vars with core.MapVars and inject transports or clocks before first use. Production uses MONGO_URI and DRAGONFLY_HOST, PORT, USERNAME and PASSWORD with the DRAGONFLY_ prefix on each. Reuse env.Mongo.Database(ctx, caller) and env.Redis.Client(ctx, caller) throughout a process. For dedicated cache connections use core.RedisOptions(env.Vars) and close the dedicated client yourself. Dry runs skip setup entirely.

The default logger writes structured console records. The telemetry sender batches metrics, sampled spans and allowlisted warnings and errors in the v1 observability inbox. It uses its own bounded connection and counts dropped records. OBSERVABILITY_DISABLED=true or a missing cache host disables export. Existing dashboards receive Go heap object bytes under heap_bytes and the interval's Go scheduler latency p99 under event_loop_p99_ms. Interpret those values as Go runtime measurements when comparing the ports.
