// Package supervisor runs every enabled cron worker as its own child process
// (the cron binary re-executed with --worker=<name>), restarts each one on its
// own after it ends, and drains them all on shutdown.
package supervisor

import (
	"context"
	"fmt"
	"os"

	"dimacron/internal/core"
	"dimacron/internal/registry"
)

// Run is the process entry point. With --worker=<name> it runs that worker in
// this process (child mode); otherwise it supervises every enabled worker
// until ctx ends. In --once or --dry-run mode it returns once every child has
// ended, with an error when any enabled worker did not finish with code 0.
func Run(ctx context.Context, env *core.Env) error {
	name, child, err := workerArg(env.Args)
	if err != nil {
		return err
	}
	if child {
		return runChild(ctx, env, name, registry.Lookup)
	}
	executable, err := os.Executable()
	if err != nil {
		return errorf("cannot locate the cron binary: %w", err)
	}
	return supervise(ctx, resolveConfig(env.Vars, env.Args), deps{
		workers: registry.All(), vars: env.Vars, launch: startExec, executable: executable, environ: os.Environ(),
		clock: env.Clock, log: env.Log, metrics: env.Metrics, grace: ShutdownGrace, killWait: KillWait,
	})
}

func runChild(ctx context.Context, env *core.Env, name string, lookup func(string) (core.Worker, bool)) error {
	w, ok := lookup(name)
	if !ok || w.Run == nil {
		return errorf("unknown worker %q", name)
	}
	env.StartTelemetry()
	env.BindWorker(w.Name, registry.QueueFor(w.Name))
	return w.Run(ctx, env)
}

func errorf(format string, args ...any) error {
	return fmt.Errorf("cron supervisor: "+format, args...)
}
