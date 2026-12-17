package main

import (
	"fmt"
	"strings"
)

// commandLine is the parsed command line. Worker is empty when the process is
// the supervisor. Args keeps every argument except the --worker selection so
// the supervisor and worker loops see the flags they expect (--once,
// --dry-run, and worker-specific flags).
type commandLine struct {
	Worker string
	Args   []string
}

// parseCommandLine extracts --worker=<name> or --worker <name>. The worker
// flag may appear anywhere before a terminating --; other arguments are
// preserved in order.
func parseCommandLine(args []string) (commandLine, error) {
	var parsed commandLine
	parsed.Args = make([]string, 0, len(args))
	seenWorker := false
	workerName := ""

	for i := 0; i < len(args); i++ {
		arg := args[i]

		if arg == "--" {
			parsed.Args = append(parsed.Args, args[i:]...)
			break
		}

		if arg == "--worker" {
			if seenWorker {
				return commandLine{}, fmt.Errorf("duplicate --worker flag")
			}
			if i+1 >= len(args) {
				return commandLine{}, fmt.Errorf("--worker requires a worker name")
			}
			name := args[i+1]
			if name == "" || strings.HasPrefix(name, "-") {
				return commandLine{}, fmt.Errorf("--worker requires a worker name")
			}
			seenWorker = true
			workerName = name
			i++
			continue
		}

		if strings.HasPrefix(arg, "--worker=") {
			if seenWorker {
				return commandLine{}, fmt.Errorf("duplicate --worker flag")
			}
			name := strings.TrimPrefix(arg, "--worker=")
			if name == "" {
				return commandLine{}, fmt.Errorf("--worker requires a worker name")
			}
			seenWorker = true
			workerName = name
			continue
		}

		parsed.Args = append(parsed.Args, arg)
	}

	if seenWorker {
		parsed.Worker = workerName
	}
	return parsed, nil
}
