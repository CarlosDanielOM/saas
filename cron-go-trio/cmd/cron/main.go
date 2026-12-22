// Command cron starts the supervisor, a worker, or a domain-events IPC child.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"

	"dimacron/internal/core"
	"dimacron/internal/supervisor"
)

func main() {
	os.Exit(entry())
}

func entry() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1 supervisor + 32 workers + 15 consumers share 512 tasks. Cap runnable
	// Go threads and per-P caches, including during child initialization. This
	// leaves room for runtime threads, blocked syscalls and media subprocesses.
	// GOMAXPROCS is not an OS thread limit. The 3 GiB verification budget is
	// shared too (~65 MiB per process on average), so keep providers lazy and
	// leave GOMEMLIMIT to the operator for jobs with different working sets.
	procs := min(runtime.GOMAXPROCS(0), 2)
	runtime.GOMAXPROCS(procs)
	if err := os.Setenv("GOMAXPROCS", strconv.Itoa(procs)); err != nil {
		fmt.Fprintln(os.Stderr, "cron: cannot set child CPU limit")
		return 1
	}

	env := core.NewEnv(os.Args[1:])
	return run(ctx, env, os.Stderr, supervisor.Run, env.Close)
}
