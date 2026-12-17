package temporaryroles

import (
	"cmp"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

type config struct {
	once, start          bool
	interval, ttl, retry time.Duration
	key                  string
	batch                int
	environment          core.Fields
}

func configure(env *core.Env) config {
	get := env.Vars.Get
	values := core.Fields{"NODE_ENV": cmp.Or(get("NODE_ENV"), "undefined"), "DRAGONFLY_HOST": "(unset)"}
	if get("DRAGONFLY_HOST") != "" {
		values["DRAGONFLY_HOST"] = "(set)"
	}
	read := func(key, def string) string {
		key = "TEMPORARY_ROLES_" + key
		raw := get(key)
		values[key] = cmp.Or(raw, def+" (default)")
		return cmp.Or(raw, def)
	}
	number := func(key, def string, minimum int) int {
		n := doc.StringToNumber(read(key, def))
		if !doc.IsFinite(n) {
			n = doc.StringToNumber(def)
		}
		return max(minimum, int(n))
	}
	return config{
		once: env.HasArg("--once"), start: read("RUN_ON_START", "true") != "false",
		interval: time.Duration(number("INTERVAL_MS", "60000", 30000)) * time.Millisecond,
		ttl:      time.Duration(number("WORKER_LOCK_TTL_SECONDS", "900", 120)) * time.Second,
		retry:    time.Duration(number("WORKER_LOCK_RETRY_MS", "10000", 2000)) * time.Millisecond,
		key:      read("WORKER_LOCK_KEY", "worker:temporary-roles:lock"),
		batch:    number("BATCH_SIZE", "100", 1), environment: values,
	}
}

func (c config) dryRun(env *core.Env) error {
	mode := "scheduler"
	if c.once {
		mode = "once"
	}
	out, err := doc.MarshalIndent(core.Fields{
		"worker": worker, "mode": mode, "dryRun": true,
		"flags":     core.Fields{"RUN_ONCE": c.once, "RUN_ON_START": c.start, "DRY_RUN": true},
		"intervals": core.Fields{"INTERVAL_MS": c.interval.Milliseconds(), "BATCH_SIZE": c.batch, "LOCK_TTL_SECONDS": c.ttl.Seconds(), "LOCK_RETRY_MS": c.retry.Milliseconds()},
		"keys":      core.Fields{"LOCK_KEY": c.key}, "environment": c.environment,
	}, "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(env.Stdout, string(out))
	return err
}
