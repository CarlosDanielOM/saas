package platform

import (
	"context"
	"time"
)

// VarsOf returns env.Vars when configured, otherwise the process environment.
func VarsOf(env *Env) Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return OSVars{}
}

// HasArg reports whether args contains flag as an exact element.
func HasArg(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

// ClockOf returns env.Clock when configured, otherwise the wall clock.
func ClockOf(env *Env) Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return RealClock{}
}

// Now returns env.Clock's current time when configured, otherwise wall time.
func Now(env *Env) time.Time {
	return ClockOf(env).Now()
}

// LogConnection logs a connection success or failure on the console
// destination under the env worker name, preserving the configured caller.
func LogConnection(env *Env, ctx context.Context, level, message, caller string) {
	if env == nil || env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	worker := env.Name
	if worker == "" {
		worker = "cron"
	}
	_ = env.Log.Log(ctx, level, worker, message, map[string]any{"caller": caller}, LogOptions{
		Destination: LogDestinationConsole,
	})
}
