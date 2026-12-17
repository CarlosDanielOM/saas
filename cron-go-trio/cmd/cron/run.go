package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/supervisor"
)

// supervisor.Run owns worker lookup, restart policy and the in-flight drain.
// It passes --consumer through to domain-events, which alone owns fd 3.
func run(ctx context.Context, env *core.Env, stderr io.Writer,
	dispatch func(context.Context, *core.Env) error, closeEnv func(context.Context) error) int {
	code := 0
	var deadline time.Time
	var failure error
	if !normalizeArgs(env) {
		fmt.Fprintln(stderr, "cron: invalid arguments or child identity")
		code = 2
	} else {
		deadline, failure = dispatchProcess(ctx, env, dispatch)
	}
	if failure != nil {
		// Never print raw arguments, provider errors or panic values.
		fmt.Fprintln(stderr, "cron: execution failed")
		code = 1
	}

	// Give an in-flight pass the entire grace period. Only spend the
	// remaining time on cleanup, never close stores under a hung dispatch.
	cleanup := context.WithoutCancel(ctx)
	if !deadline.IsZero() {
		if !time.Now().Before(deadline) {
			return 1
		}
		var cancel context.CancelFunc
		cleanup, cancel = context.WithDeadline(cleanup, deadline)
		defer cancel()
	}
	// The watchdog has already spent its flush budget in core.Run. Other
	// entry points may still have both a pending send and a final batch.
	if !errors.Is(failure, core.ErrWatchdog) {
		if err := closeWithin(cleanup, core.FlushTimeout, env.DrainTelemetry); err != nil {
			fmt.Fprintln(stderr, "cron: telemetry drain failed")
		}
	}
	budget := 2 * time.Second
	if code != 0 {
		budget = core.FailedCloseTimeout
	}
	if closeWithin(cleanup, budget, closeEnv) != nil {
		fmt.Fprintln(stderr, "cron: shutdown failed")
		if code == 0 {
			code = 1
		}
	}
	return code
}

// Workers also run standalone, with no parent to enforce the SIGTERM
// deadline. The supervisor itself needs time to reap children after the
// grace period, so only return a shutdown deadline for workers.
func dispatchProcess(ctx context.Context, env *core.Env, dispatch func(context.Context, *core.Env) error) (time.Time, error) {
	call := func() error {
		env.StartTelemetry()
		return dispatch(ctx, env)
	}
	for _, arg := range env.Args {
		if !strings.HasPrefix(arg, "--worker=") || env.HasArg("--dry-run") {
			continue
		}
		done := make(chan error, 1)
		go func() { done <- guarded(call) }()
		select {
		case err := <-done:
			return time.Time{}, err
		case <-ctx.Done():
		}
		deadline := time.Now().Add(supervisor.ShutdownGrace)
		select {
		case err := <-done:
			return deadline, err
		case <-time.After(time.Until(deadline)):
			return deadline, context.DeadlineExceeded
		}
	}
	return time.Time{}, guarded(call)
}

// A driver may block even after its context expires. Only the process exit
// path can abandon that goroutine safely.
func closeWithin(parent context.Context, budget time.Duration, closeEnv func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- guarded(func() error { return closeEnv(ctx) }) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func guarded(fn func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("cron process panic")
		}
	}()
	return fn()
}
