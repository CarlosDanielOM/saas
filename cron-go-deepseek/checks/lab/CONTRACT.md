# cron-go black-box lab fixture contract

Package `dimacron/checks/lab` (`cron-go-deepseek/checks/lab/`) is the shared
fixture/runner API for the 31 native Go cron workers. It runs the **exact**
`/app/cron` candidate binary as a black box; it never imports or replaces worker
code. The compiled runner under `/tmp/saas-fixtures/` registers one test per
worker and calls `lab.Run`.

## Required fixture environment

Set these in the check runner process (and in the candidate's `--test-env` when
needed): no other process environment is inherited by worker children.

| Name | Required value |
|---|---|
| `SAAS_TARGET` | exactly `cron-go-lab` |
| `MONGO_URI` | `mongodb://mongo:27017/<db>`; host `mongo`, port `27017`, no credentials, DB matches `^cron_go_lab(_[a-z0-9_]+)?$` |
| `DRAGONFLY_HOST` | exactly `redis` |
| `DRAGONFLY_PORT` | `6379` or unset (defaults to `6379`) |
| `DRAGONFLY_USERNAME`, `DRAGONFLY_PASSWORD` | unset/empty (no credentials) |

`saas-ops verify cron-<run> --dependency mongo --dependency redis --fixtures ... --test-env ... --check ...`
provides the disposable `mongo`/`redis` aliases. A `.sh` check that launches the
compiled Go runner must export `SAAS_TARGET=cron-go-lab` inside the candidate
container because `saas-ops` itself execs checks with `SAAS_TARGET=cron`.

Proxy variables are forbidden in the fixture runner environment as well:
`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY`, any `*_PROXY`/`PROXY`
name, and all lowercase/mixed-case variants are rejected case-insensitively.
Worker children never inherit runner environment variables (including proxies,
secrets or unrelated values); their environment is built from scratch for every
invocation.

## API

```go
package lab

const (
    Target                = "cron-go-lab"
    BinaryPath            = "/app/cron"
    TestDBPrefix          = "cron_go_lab"
    DefaultTimeout        = 15 * time.Second
    MinTimeout            = 10 * time.Second
    DefaultMaxOutputBytes = 64 * 1024
)

func Workers() []string // canonical 31 names, registry order
func Register(worker string, test func(context.Context, *lab.Suite) error)
func Run(ctx context.Context) error
func RunWithOutput(ctx context.Context, w io.Writer) error // Run writes per-worker lines to os.Stdout

type Suite struct {
    Worker string              // registered worker name
    DB     *mongo.Database     // v2 driver; per-test DB, name starts with cron_go_lab
    Redis  *redis.Client       // go-redis/v9; validated disposable redis:6379, DB 0
}

type RunOptions struct {
    Worker         string            // defaults to Suite.Worker; must be one of the 31 names
    Env            map[string]string // explicit per-invocation env over sanitized base
    Timeout        time.Duration     // 0 => 15s; explicit values must be >= 10s
    DryRun         bool              // appends --dry-run before --once
    MaxOutputBytes int               // 0 => 64 KiB per stream; negative rejected
}

type Result struct {
    Worker, Args, Stdout, Stderr string
    ExitCode, Duration           // plus TimedOut, TruncatedStdout, TruncatedStderr
}
func (r Result) OK() bool

func (s *Suite) RunOnce(ctx context.Context, env map[string]string) (Result, error)
func (s *Suite) RunOnceWithTimeout(ctx context.Context, env map[string]string, timeout time.Duration) (Result, error)
func (s *Suite) Run(ctx context.Context, env map[string]string) (Result, error) // alias for RunOnce
func (s *Suite) RunWithTimeout(ctx context.Context, env map[string]string, timeout time.Duration) (Result, error)
func (s *Suite) RunDryRun(ctx context.Context, env map[string]string) (Result, error)
func (s *Suite) RunWorker(ctx context.Context, worker string, env map[string]string) (Result, error)
func (s *Suite) RunWorkerWithTimeout(ctx context.Context, worker string, env map[string]string, timeout time.Duration) (Result, error)
func (s *Suite) Exec(ctx context.Context, opts RunOptions) (Result, error)
func (s *Suite) BaseEnv() map[string]string // defensive copy of the sanitized base
func (s *Suite) RememberEnvSecrets(env map[string]string) // redaction only; no binary coverage
func (s *Suite) RememberSecretValues(values ...string)    // redaction only; no binary coverage
```

`RunOnce`/`RunWorker` execute exactly:

```
/app/cron --worker <name> --once
```

with `Stdin=/dev/null`, a fresh process group, a configurable timeout (default
15s, minimum 10s), and a bounded 64 KiB prefix per output stream (extra bytes
are drained and flagged, never buffered). `DryRun` runs
`/app/cron --worker <name> --dry-run --once`. Nonzero exit codes are returned in
`Result` with a nil error; framework/validation/start/timeout errors are
non-nil (`ErrTimeout` wraps timeouts). A killed/timed-out child leaves no
process-group descendants.

## Registration and execution

- `Register` must be called once for every one of the 31 expected names. Unknown
  names, nil tests and duplicate registrations are recorded and make `Run` fail;
  all 31 names must be present exactly once before any connection or test starts.
- `Run` validates the complete registration set, proxy-free fixture environment,
  connects and pings disposable MongoDB and Redis, then runs tests sequentially
  in canonical worker order.
- **Real binary execution is mandatory for every registered worker.** A worker
  test must attempt at least one actual non-dry-run child launch of
  `/app/cron --worker <name> --once` through `Suite.RunOnce`/`RunWorker`/`Exec`
  for its own registered worker. Process launch attempts count only after
  `cmd.Start` succeeds, even when the expected outcome is a nonzero exit or a
  timeout (failure-path cases); a failed process launch, environment validation
  rejection before process launch, dry-run-only case, or supplemental
  in-process/direct job invocation never counts. If a test returns success
  without such an attempt, `Run` marks that worker failed with an explicit
  missing-binary-coverage error.
- Per-worker report lines are exactly `ok <worker> (<duration>)` or `FAIL
  <worker> (<duration>): <sanitized error>`, followed by the final line
  `<passed> passed, <failed> failed`. Returned error is `errors.Join` of
  `*lab.WorkerFailure` (and close errors). Failure errors are sanitized to one
  valid UTF-8 line: CR/LF/controls are replaced with spaces, values of
  sensitive child env keys (secrets/tokens/passwords/API keys/JWT/OAT/etc.) are
  redacted as `[REDACTED]`, and overlong lines are bounded with `[truncated]`.
  This keeps the strict `checks/verify.sh` result parser compatible and avoids
  leaking credentials from child output or framework errors.
- Validation errors for infrastructure/provider env name the variable and rule
  but never echo raw values, URL credentials, query strings or secret tokens.
- A test panic is recovered as that worker's failure; remaining workers still run.

## Per-test isolation

1. Each worker test gets its own deterministic Mongo database
   `cron_go_lab_<worker_with_underscores>` (`Suite.DB`), and the child
   `MONGO_URI` is rewritten to that database (never the base URI database).
2. Before and after every test (also after setup/cleanup failure,
   failure/panic/cancellation), that prefixed database is dropped and Redis
   `FLUSHDB` runs on the validated disposable `redis:6379` endpoint. There is no
   `FLUSHALL`, no other database reset, and no destructive reset of anything
   that fails validation.
3. Child env is built from scratch for every invocation: fixed `PATH`, `HOME`,
   `GOMAXPROCS=1`, `LANG`/`LC_ALL`, `TZ=UTC`, `NODE_ENV=production`,
   `SAAS_TARGET=cron-go-lab`, per-test `MONGO_URI`, `DRAGONFLY_HOST=redis`,
   `DRAGONFLY_PORT=6379`, `CRON_SUPERVISOR=true`, `CRON_WORKER_NAME=<worker>`,
   plus the explicit test `Env` map. `GOMAXPROCS=1` is inherited by every real
   worker process and its nested consumers. No runner process env (including
   proxies, secrets or arbitrary variables) leaks into the child.
4. Test env keys must match `^[A-Z][A-Z0-9_]*$`, values must be valid UTF-8
   without NUL/CR/LF. Reserved infrastructure names (`MONGO_URI`, `DRAGONFLY_*`,
   `SAAS_TARGET`, `CRON_SUPERVISOR`, `CRON_WORKER_NAME`, `GOMAXPROCS`, `PATH`,
   `HOME`, `LANG`, `LC_ALL`, `TZ`, `NODE_ENV`) cannot be overridden. Proxy variables and proxy
   overrides (`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY`, any
   `*_PROXY`/`PROXY` name, including lowercase or mixed case) are rejected
   case-insensitively.
5. Every URL-like value and every `*_HOST`/`*_HOSTNAME`/`S3_ENDPOINT` value in
   the child env must target loopback only (`localhost`, `127.0.0.0/8`, `::1`),
   with no URL credentials, valid numeric ports, and only
   `http`/`https`/`ws`/`wss`/`redis`/`rediss` schemes. Disposable Mongo/Redis
   are the only non-loopback hosts permitted; the fixture rejects any attempt
   to add external destinations before launching a process.

Tests should call `s.RunOnce` with their needed worker env (actual TS names, e.g.
`TIMER_WORKER_INTERVAL_MS`, `AI_USAGE_RECEIPTS_BATCH_SIZE`,
`POLARSH_API_BASE_URL=http://127.0.0.1:<mock-port>`), seed `s.DB`/`s.Redis`
directly, assert Mongo/Redis/process results, and use loopback mock HTTP servers
(`net/http/httptest` or equivalent) where the worker supports an endpoint env.

## Supplemental injected checks and binary coverage

The scheduled (`scheduled-*`) and growth (`stream_growth_*`) case files may
include supplemental in-process integration checks after their black-box CLI
checks. Those checks call the real Go job entry points directly with a
`platform.Env` over the shared disposable `Suite.DB`/`Suite.Redis` and strictly
fake clocks/transports/ports (for example a fake HTTP `Doer`, fake Twitch, fake
clock), so they can cover configured paths that the child-process lab policy
keeps loopback-only.

These supplemental checks are deliberately separate from `/app/cron` binary
coverage:

- They do not call `lab.Register`, are not worker registrations and never
  satisfy the mandatory real `/app/cron --worker <name> --once` launch attempt
  for the worker case that contains them.
- They must always carry real assertions against state, output, calls or
  errors; no dummy success, `t.Skip`, unconditional pass, or stand-in may be
  reported as coverage. They must not make real network/external calls and use
  only the disposable fixture and fakes.
- Synthetic in-process provider secret values and their Authorization headers
  must be registered through `RememberEnvSecrets`/`RememberSecretValues` before
  any fallible setup so early failures are redacted. Those helpers never count
  as real-binary execution coverage and preserve CLI/in-process separation.
- Their extra stdout lines are non-result lines and must not emulate `ok
  <worker> ...`, `FAIL <worker> ...` or a passed/failed summary line, so the
  `checks/verify.sh` parser still sees exactly one result line per worker plus
  one summary line from `lab.Run`.

## Framework checks

`lab_test.go` contains offline framework unit tests only (pure
validation/planning, bounded buffer, registry errors, panic recovery, start
error, proxy rejection case-insensitively, inherited-env sanitization and local
provider/loopback rules, validation error secret redaction, failure-line
sanitization and `verify.sh`-compatible output formatting, and the per-worker
real-binary execution requirement). It has no worker tests and no external
service use. Workers and cases are tracked in `../CASES.md`.
