package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"dimacron/internal/platform"
	"dimacron/internal/registry"
	"dimacron/internal/supervisor"
)

const (
	envSupervisorTrue = "CRON_SUPERVISOR"
	envWorkerName     = "CRON_WORKER_NAME"
)

type entryDeps struct {
	getenv        func(string) string
	lookup        func(string) (registry.Worker, bool)
	runSupervisor func(context.Context, *platform.Env) error
	buildEnv      func(name, prefix string, args []string) (*platform.Env, *cleanupStack)
}

func defaultEntryDeps() entryDeps {
	return entryDeps{
		getenv:        os.Getenv,
		lookup:        registry.Lookup,
		runSupervisor: supervisor.Run,
		buildEnv:      newEnvironment,
	}
}

func resolveDirectChild(name string, deps entryDeps) (registry.Worker, error) {
	if deps.getenv(envSupervisorTrue) != "true" {
		return registry.Worker{}, fmt.Errorf("direct worker %q requires %s=true", name, envSupervisorTrue)
	}
	if identity := deps.getenv(envWorkerName); identity == "" || identity != name {
		return registry.Worker{}, fmt.Errorf("direct worker %q requires %s=%q", name, envWorkerName, name)
	}

	worker, ok := deps.lookup(name)
	if !ok {
		return registry.Worker{}, fmt.Errorf("unknown cron worker %q", name)
	}
	if worker.Name != name {
		return registry.Worker{}, fmt.Errorf("worker registry returned %q for %q", worker.Name, name)
	}
	if worker.Run == nil {
		return registry.Worker{}, fmt.Errorf("cron worker %q has no run function", name)
	}
	return worker, nil
}

func runCLI(ctx context.Context, args []string, deps entryDeps) (int, error) {
	command, err := parseCommandLine(args)
	if err != nil {
		return 1, err
	}

	if command.Worker != "" {
		worker, err := resolveDirectChild(command.Worker, deps)
		if err != nil {
			return 1, err
		}
		env, cleanup := deps.buildEnv(worker.Name, worker.Prefix, command.Args)
		runErr := worker.Run(ctx, env)
		closeCleanupAfterRun(cleanup, runErr)
		if runErr != nil {
			return 1, fmt.Errorf("worker %s: %w", worker.Name, runErr)
		}
		return 0, nil
	}

	env, cleanup := deps.buildEnv(supervisorName, supervisorPrefix, command.Args)
	runErr := deps.runSupervisor(ctx, env)
	closeCleanupAfterRun(cleanup, runErr)
	if runErr != nil {
		return 1, fmt.Errorf("supervisor: %w", runErr)
	}
	return 0, nil
}

func isWatchdogFailure(err error) bool {
	if err == nil {
		return false
	}
	var watchdogErr *platform.WatchdogError
	return errors.As(err, &watchdogErr)
}

// closeCleanupAfterRun closes process-wide clients after ordinary runs,
// including graceful cancellation and normal errors. A watchdog return already
// spent its bounded telemetry flush inside the loop and exists so the process
// can exit immediately; running the full 10 s cleanup there would keep a hung
// pass alive beyond the watchdog budget.
func closeCleanupAfterRun(cleanup *cleanupStack, runErr error) {
	if cleanup == nil || isWatchdogFailure(runErr) {
		return
	}
	cleanup.close()
}
