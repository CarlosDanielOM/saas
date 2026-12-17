# Worker fixture API

In `checks/cases/<worker>.go` use `package main`, import `"dimacron/checks/lab"` and register exactly once in an init function. Give helpers worker-specific names. Use the exact hyphenated supervisor name from `dimabot/src/workers/cron.index.ts` at bb6f4075.

```go
func init() { lab.Register("goals", checkGoals) }

func checkGoals(ctx context.Context, s *lab.Suite) error {
    // Seed with s.DB.Collection(...).InsertOne(ctx, bson.M{...}) or s.Redis.
    if err := s.Once(ctx); err != nil {
        return err
    }
    // Read back and assert specific effects, replay and failure behavior.
    return nil
}
```

The runner validates all 31 registrations before connecting. It runs each worker sequentially with a fresh `s.DB` (`*mongo.Database`, go.mongodb.org/mongo-driver/v2) and `s.Redis` (`*redis.Client`, github.com/redis/go-redis/v9). Use the supplied context throughout. `s.Name` is the worker name. All cases share 180 seconds of the verification budget. Each case gets at most 90 seconds and each worker invocation at most 30 seconds. Return descriptive errors. Never print credentials or raw payloads.

## Candidate binary

The runner checks a real `/app/cron --worker=<name> --dry-run` with nonempty output before your case. **Each case must also invoke the real binary at least once** using one of these methods. For jobs with hardcoded providers, exercise a safe empty or local path first, then seed provider work for injected checks.

- `s.Once(ctx)` or `s.Once(ctx, map[string]string{...})` returns error from one real `--once` pass.
- For `stream-memory` and `follow-ledger`, also use `s.RunUntil(ctx, vars, ready) error` to exercise normal queue consumption. Set the worker's `*_QUEUE_BLOCK_TIMEOUT_SECONDS` to `"1"`. The lab calls `ready func(context.Context) (bool, error)` every 25 ms for up to 3 seconds. Use that context for all reads and return true when the seeded work has reached the expected state. The lab sends SIGTERM and allows 2 seconds for a clean exit before escalation. This call leaves the separate `--once` requirement in place.
- `s.Exec(ctx, vars, args...)` returns `(string, error)` with bounded combined output. Defaults to `--once`. Optional flags are `--once`, `--dry-run` and, for domain-events only, `--consumer=<id>`. Pass nil for no additional variables. For expected nonzero status use `errors.As` with `*exec.ExitError` and check its exit code. Timeouts and launch errors are infrastructure failures.
- `s.Server(handler http.Handler) *httptest.Server` starts a loopback-only fake HTTP provider, closed automatically after the case. Use its URL as a provider override when the worker supports it.
- `s.Reset(ctx) error` clears the current worker's database and disposable Redis DB 0 between scenarios. Do not drop or flush anything directly.

## Injected provider checks

`s.Injected(ctx, vars, handler)` returns error from a separate **in-process** call to the registered Go worker with `--once`, the same stores and an `http.Handler` serving all HTTP requests in memory. It never dials the requested provider. The handler sees the original request URL, host, headers and body. Pass nil to reject HTTP. For clock or argument customization pass an optional fourth argument `func(e *core.Env) { ... }` from `"dimacron/internal/core"`. Keep database, HTTP and variable isolation intact. Synchronize handler state if workers issue concurrent requests. Assert provider calls and persisted effects explicitly. This check is reported separately and never counts as a binary invocation.

Use only explicit fake variables (`map[string]string` or nil), no ambient environment, external calls or production data. Store, supervisor and runtime settings are fixed by the lab. Use only disposable resources on the private verify network after smoke shutdown.

Endpoint overrides require literal IPv4 loopback HTTP URLs with a port. Only injected `growth-delivery` and `growth-commercial` checks may set `GROWTH_URL=http://dima-growth:3212` for their in-memory HTTP transport. They retain deliberately conflicting credential overrides for rejection tests. CLI invocations always filter growth credentials by role. Use only CLI calls for `domain-events`, since the dispatcher re-executes its own binary. The standalone case runner rejects any arguments.

The optional configuration hook receives only a clock and a copy of the arguments. Keep the original worker and `--once` exactly once. Run one invocation at a time. Diagnostics report the last operation and case source locations, omitting raw error text.

## Parent verification sequence

Finish all edits and offline module preparation before taking the snapshot. From the repository root, run each step separately under the host resource rules. Export absolute `GOMODCACHE` and `GOCACHE` paths for the prepared offline Go 1.25 cache before the fixture step. Set `RUN` to the identifier printed by build.

```sh
python3 -B cron-go-trio/verify_candidate.py build
python3 -B cron-go-trio/verify_candidate.py fixture "$RUN" --go /root/saas/tmp/cron-go-lab/go/bin/go
python3 -B cron-go-trio/verify_candidate.py verify "$RUN"
python3 -B cron-go-trio/verify_candidate.py cleanup "$RUN"
```

The fixture action compiles the case runner offline from the saved image source and records its SHA-256 digest in the run receipt. Verification checks the staged executable against that digest and compares both saved and current project snapshots with the build receipt before and after the behavior check. Any project edit requires a fresh build. Clean up the old run even on failure. No manual fixture copies are needed.

The 300-second behavior command reserves 80 seconds for preflight, smoke and dry runs, 205 seconds for stores, cases and shutdown, and 15 seconds for exceptional cleanup. Record the smoke line with sampled cgroup tasks, kernel peak when available, and PID limit hits. The 512-task budget includes every OS thread in all 47 Go processes. The runtime and checks use `GOMAXPROCS=1`.
