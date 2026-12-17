package main

import (
	"strings"

	"dimacron/internal/core"
)

// Normalize the split spelling for both supervisor.Run and the process metrics
// label. Reject typos here: a missing worker or dry-run flag could otherwise
// start a live supervisor. The registry and domain-events validate the IDs.
func normalizeArgs(env *core.Env) bool {
	args := make([]string, 0, len(env.Args))
	var worker string
	var consumer bool
	for i := 0; i < len(env.Args); i++ {
		arg := env.Args[i]
		switch {
		case arg == "--worker", strings.HasPrefix(arg, "--worker="):
			if worker != "" {
				return false
			}
			if arg == "--worker" {
				i++
				if i == len(env.Args) {
					return false
				}
				arg = "--worker=" + env.Args[i]
			}
			worker = strings.TrimPrefix(arg, "--worker=")
			if worker == "" || strings.HasPrefix(worker, "-") {
				return false
			}
		case strings.HasPrefix(arg, "--consumer="):
			if consumer || arg == "--consumer=" {
				return false
			}
			consumer = true
		case arg == "--dry-run", arg == "--once":
		default:
			return false
		}
		args = append(args, arg)
	}
	if consumer && worker != "domain-events" {
		return false
	}
	// A supervisor child must run the role its credentials were scoped for.
	// Standalone invocations (including cold dry runs) need no child markers.
	name := env.Vars.Get("CRON_WORKER_NAME")
	if (name != "" || env.Vars.Get("CRON_SUPERVISOR") == "true") && (worker == "" || worker != name) {
		return false
	}
	env.Args = args
	return true
}
