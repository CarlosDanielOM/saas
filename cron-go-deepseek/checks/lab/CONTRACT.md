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
  names, nil tests and duplicate registrations are recorded and make `Run` fail.
- `Run` validates the complete registration set, connects and pings disposable
  MongoDB and Redis, then runs tests sequentially in canonical worker order.
- Per-worker report lines: `ok <worker> (<duration>)`, `FAIL <worker>
  (<duration>): <error>`, and a final passed/failed summary. Returned error is
  `errors.Join` of `*lab.WorkerFailure` (and close errors).
- A test panic is recovered as that worker's failure; remaining workers still run.

## Per-test isolation

1. Each worker test gets its own deterministic Mongo database
   `cron_go_lab_<worker_with_underscores>` (`Suite.DB`), and the child
   `MONGO_URI` is rewritten to that database (never the base URI database).
2. Before and after every test (also after failure/panic/cancellation), that
   prefixed database is dropped and Redis `FLUSHDB` runs on the validated
   disposable `redis:6379` endpoint. There is no `FLUSHALL`, no other database
   reset, and no destructive reset of anything that fails validation.
3. Child env is built from scratch for every invocation: fixed `PATH`, `HOME`,
   `LANG`/`LC_ALL`, `TZ=UTC`, `NODE_ENV=production`, `SAAS_TARGET=cron-go-lab`,
   per-test `MONGO_URI`, `DRAGONFLY_HOST=redis`, `DRAGONFLY_PORT=6379`,
   `CRON_SUPERVISOR=true`, `CRON_WORKER_NAME=<worker>`, plus the explicit test
   `Env` map. No runner process env leaks into the child.
4. Test env keys must match `^[A-Z][A-Z0-9_]*$`, values must be valid UTF-8
   without NUL/CR/LF. Reserved infrastructure names (`MONGO_URI`, `DRAGONFLY_*`,
   `SAAS_TARGET`, `CRON_SUPERVISOR`, `CRON_WORKER_NAME`, `PATH`, `HOME`, `LANG`,
   `LC_ALL`, `TZ`, `NODE_ENV`) cannot be overridden.
5. Every URL-like value and every `*_HOST`/`*_HOSTNAME`/`S3_ENDPOINT` value in
   the child env must target loopback only (`localhost`, `127.0.0.0/8`, `::1`),
   with no URL credentials and only `http`/`https`/`ws`/`wss`/`redis`/`rediss`
   schemes. Disposable Mongo/Redis are the only non-loopback hosts permitted.

Tests should call `s.RunOnce` with their needed worker env (actual TS names, e.g.
`TIMER_WORKER_INTERVAL_MS`, `AI_USAGE_RECEIPTS_BATCH_SIZE`,
`POLARSH_API_BASE_URL=http://127.0.0.1:<mock-port>`), seed `s.DB`/`s.Redis`
directly, assert Mongo/Redis/process results, and use loopback mock HTTP servers
(`net/http/httptest` or equivalent) where the worker supports an endpoint env.

## Framework checks

`lab_test.go` contains framework unit tests only (pure validation/planning,
bounded buffer, registry errors, panic recovery, start error). It has no worker
tests and no external service use. Workers and cases are tracked in
`../CASES.md`.
