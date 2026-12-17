package supervisor

import (
	"slices"
	"strings"

	"dimacron/internal/core"
)

// Command is one child launch: the cron binary re-executed in worker mode.
type Command struct {
	Path string
	Args []string // without argv[0]
	Env  []string
}

// workerFlag selects child mode: /app/cron --worker=<name> [--dry-run] [--once].
const workerFlag = "--worker="

// consumerWorker is the only worker that accepts the private --consumer=<id>.
const consumerWorker = "domain-events"

// Secrets that only some roles may receive. Every other variable reaches
// every child unchanged, like the TS supervisor's inherited environment.
var roleSecrets = []struct {
	key     string
	allowed func(worker string) bool
}{
	{"GROWTH_BUSINESS_KEY", func(w string) bool { return w == "growth-commercial" }},
	{"GROWTH_HMAC_KEY", func(w string) bool { return w != "growth-delivery" }},
	{"GROWTH_INGEST_KEY", func(w string) bool { return w == "growth-delivery" }},
	{"GROWTH_URL", func(w string) bool { return w == "growth-delivery" || w == "growth-commercial" }},
}

func buildCommand(executable string, base []string, w core.Worker, cfg Config) Command {
	args := []string{workerFlag + w.Name}
	if cfg.DryRun {
		args = append(args, "--dry-run")
	}
	if cfg.Once {
		args = append(args, "--once")
	}
	return Command{Path: executable, Args: args, Env: childEnv(base, w.Name)}
}

// childEnv copies base without the secrets this worker may not hold and with
// CRON_SUPERVISOR and CRON_WORKER_NAME set exactly once. base is not modified.
func childEnv(base []string, worker string) []string {
	drop := []string{"CRON_SUPERVISOR", "CRON_WORKER_NAME"}
	for _, secret := range roleSecrets {
		if !secret.allowed(worker) {
			drop = append(drop, secret.key)
		}
	}
	out := make([]string, 0, len(base)+2)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(drop, key) {
			out = append(out, entry)
		}
	}
	return append(out, "CRON_SUPERVISOR=true", "CRON_WORKER_NAME="+worker)
}

// workerArg returns the child-mode worker name. A bare or repeated --worker,
// or --consumer outside a domain-events child (whose dispatcher owns it), is
// refused so a typo never starts a second full supervisor.
func workerArg(args []string) (name string, child bool, err error) {
	consumer := false
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, workerFlag):
			if child {
				return "", false, errorf("--worker given more than once")
			}
			name, child = arg[len(workerFlag):], true
		case arg == "--worker":
			return "", false, errorf("--worker needs a name: --worker=<name>")
		case arg == "--consumer" || strings.HasPrefix(arg, "--consumer="):
			consumer = true
		}
	}
	if child && name == "" {
		return "", false, errorf("--worker needs a name: --worker=<name>")
	}
	if consumer && name != consumerWorker {
		return "", false, errorf("--consumer is only valid with --worker=%s", consumerWorker)
	}
	return name, child, nil
}
