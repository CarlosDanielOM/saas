package main

import (
	httpx "dimacron/internal/adapters/http"
	logadapter "dimacron/internal/adapters/log"
	metricsadapter "dimacron/internal/adapters/metrics"
	mongoadapter "dimacron/internal/adapters/mongo"
	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/integrations/polar"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const (
	supervisorName   = "cron_supervisor"
	supervisorPrefix = "cron_supervisor"
)

// baseEnv builds the wiring target before any clients are attached. Arguments
// are copied so callers cannot mutate the environment's view later.
func baseEnv(name, prefix string, args []string) *platform.Env {
	return &platform.Env{
		Name:   name,
		Prefix: prefix,
		Args:   append([]string(nil), args...),
		Vars:   platform.OSVars{},
		Clock:  platform.RealClock{},
	}
}

// newEnvironment constructs every adapter and integration through its lazy
// New(env) constructor. Construction performs no I/O; connections are opened
// on first use. Cleanup joins the environment's restore loop before closing
// telemetry, Mongo and the cache so background work stops first and pending
// events can still flush through Redis.
func newEnvironment(name, prefix string, args []string) (*platform.Env, *cleanupStack) {
	env := baseEnv(name, prefix, args)
	cleanup := &cleanupStack{}

	// Attach the cache and Mongo clients before the structured logger and
	// telemetry adapters so their lazy sinks resolve the configured process-wide
	// connections exactly like the TypeScript modules.
	env.Cache = redisadapter.New(env)
	env.Mongo = mongoadapter.New(env)
	env.Log = logadapter.New(env)
	env.Metrics = metricsadapter.New(env)
	env.HTTP = httpx.New(env)
	env.Twitch = twitch.New(env)
	env.Polar = polar.New(env)
	env.Growth = growth.New(env)

	cleanup.add(env.Cache)
	cleanup.add(env.Mongo)
	cleanup.add(env.Metrics)
	cleanup.add(env)

	return env, cleanup
}
