package lab

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// ErrTimeout is wrapped by Exec when the per-invocation timeout kills the worker.
var ErrTimeout = errors.New("worker timed out")

// Suite is the per-worker isolated fixture environment passed to a test.
type Suite struct {
	// Worker is the registered worker name for this test.
	Worker string
	// DB is the per-test disposable Mongo database. Its name always starts with
	// TestDBPrefix and is reset before and after the test.
	DB *mongo.Database
	// Redis is the go-redis/v9 client for the validated disposable redis:6379
	// fixture. Redis DB 0 is flushed before and after the test.
	Redis *redis.Client

	mongoURI      string
	dragonflyHost string
}

// Result is the bounded outcome of one /app/cron worker invocation.
type Result struct {
	Worker          string
	Args            []string
	ExitCode        int
	Stdout          string
	Stderr          string
	Duration        time.Duration
	TimedOut        bool
	TruncatedStdout bool
	TruncatedStderr bool
}

// OK reports a normal zero exit code without timeout. Nonzero exit codes are
// returned in Result with a nil error; tests assert Result.ExitCode/OK.
func (r Result) OK() bool {
	return r.ExitCode == 0 && !r.TimedOut
}

// RunOptions configures one black-box invocation.
type RunOptions struct {
	// Worker defaults to Suite.Worker when empty.
	Worker string
	// Env is the explicit per-invocation environment over the sanitized base.
	// It is copied and never retained across invocations.
	Env map[string]string
	// Timeout defaults to DefaultTimeout and must be at least MinTimeout (10s).
	Timeout time.Duration
	// DryRun appends --dry-run (before --once, matching supervisor arg order).
	DryRun bool
	// MaxOutputBytes bounds each captured stream; 0 means DefaultMaxOutputBytes.
	MaxOutputBytes int
}

type execPlan struct {
	worker    string
	args      []string
	env       map[string]string
	timeout   time.Duration
	maxOutput int
}

// BaseEnv returns a copy of the sanitized base environment for this Suite's
// worker. Per-run env passed to Exec/RunOnce is merged only for that run.
func (s *Suite) BaseEnv() map[string]string {
	out := s.baseEnvFor(s.Worker)
	return out
}

// Exec validates options/environment and runs the exact candidate binary:
//
//	/app/cron --worker <name> --once
//
// or, with DryRun, /app/cron --worker <name> --dry-run --once.
func (s *Suite) Exec(ctx context.Context, opts RunOptions) (Result, error) {
	if ctx == nil {
		return Result{}, fmt.Errorf("nil context")
	}
	if s == nil || s.DB == nil || s.Redis == nil {
		return Result{}, fmt.Errorf("nil suite or fixture clients")
	}
	plan, err := s.buildExecPlan(opts)
	if err != nil {
		worker := opts.Worker
		if worker == "" && s != nil {
			worker = s.Worker
		}
		return Result{Worker: worker, ExitCode: -1}, err
	}
	return runProcess(ctx, BinaryPath, plan.worker, plan.args, plan.env, plan.timeout, plan.maxOutput)
}

func (s *Suite) buildExecPlan(opts RunOptions) (execPlan, error) {
	var plan execPlan
	if s == nil {
		return plan, fmt.Errorf("nil suite")
	}
	worker := opts.Worker
	if worker == "" {
		worker = s.Worker
	}
	if !isKnownWorker(worker) {
		return plan, fmt.Errorf("unknown worker %q", worker)
	}
	env, err := s.mergeEnv(worker, opts.Env)
	if err != nil {
		return plan, err
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	if timeout < MinTimeout {
		return plan, fmt.Errorf("timeout %s is below the %s minimum", timeout, MinTimeout)
	}
	maxOutput := opts.MaxOutputBytes
	if maxOutput < 0 {
		return plan, fmt.Errorf("MaxOutputBytes must not be negative")
	}
	if maxOutput == 0 {
		maxOutput = DefaultMaxOutputBytes
	}
	args := []string{"--worker", worker}
	if opts.DryRun {
		args = append(args, "--dry-run")
	}
	args = append(args, "--once")
	return execPlan{worker: worker, args: args, env: env, timeout: timeout, maxOutput: maxOutput}, nil
}

// RunOnce executes the Suite's registered worker with --worker <name> --once.
func (s *Suite) RunOnce(ctx context.Context, env map[string]string) (Result, error) {
	return s.Exec(ctx, RunOptions{Worker: suiteWorker(s), Env: env})
}

// Run is an alias for RunOnce.
func (s *Suite) Run(ctx context.Context, env map[string]string) (Result, error) {
	return s.RunOnce(ctx, env)
}

// RunWithTimeout is an alias for RunOnceWithTimeout.
func (s *Suite) RunWithTimeout(ctx context.Context, env map[string]string, timeout time.Duration) (Result, error) {
	return s.RunOnceWithTimeout(ctx, env, timeout)
}

// RunOnceWithTimeout executes the Suite's worker once with a configurable
// timeout (must be at least 10s).
func (s *Suite) RunOnceWithTimeout(ctx context.Context, env map[string]string, timeout time.Duration) (Result, error) {
	return s.Exec(ctx, RunOptions{Worker: suiteWorker(s), Env: env, Timeout: timeout})
}

func suiteWorker(s *Suite) string {
	if s == nil {
		return ""
	}
	return s.Worker
}

// RunWorker executes another expected worker against the same Suite database
// and Redis fixture, with fresh sanitized env.
func (s *Suite) RunWorker(ctx context.Context, worker string, env map[string]string) (Result, error) {
	return s.Exec(ctx, RunOptions{Worker: worker, Env: env})
}

// RunWorkerWithTimeout executes another expected worker with a custom timeout.
func (s *Suite) RunWorkerWithTimeout(ctx context.Context, worker string, env map[string]string, timeout time.Duration) (Result, error) {
	return s.Exec(ctx, RunOptions{Worker: worker, Env: env, Timeout: timeout})
}

// RunDryRun executes the Suite's worker with --dry-run --once.
func (s *Suite) RunDryRun(ctx context.Context, env map[string]string) (Result, error) {
	return s.Exec(ctx, RunOptions{Worker: suiteWorker(s), Env: env, DryRun: true})
}
