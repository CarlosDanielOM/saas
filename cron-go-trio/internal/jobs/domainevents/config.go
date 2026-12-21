package domainevents

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/core"
)

type config struct {
	poll, lease, execution, operation, safety, grace, restart time.Duration
	batch, attempts                                           int
	once, wakeups, dry                                        bool
	consumer                                                  string
}

func parse(env *core.Env) (config, error) {
	var c config
	var bad error
	setting := func(key string, fallback, minVal, maxVal int) int {
		key = "DOMAIN_EVENTS_" + key
		raw, ok := env.Vars.Lookup(key)
		if !ok {
			raw = strconv.Itoa(fallback)
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil || n < float64(minVal) || n > float64(maxVal) || math.Trunc(n) != n {
			if bad == nil {
				bad = fmt.Errorf("invalid %s", key)
			}
			return fallback
		}
		return int(n)
	}
	ms := func(key string, defaultMs, minMs int) time.Duration {
		return time.Duration(setting(key+"_MS", defaultMs, minMs, math.MaxInt32)) * time.Millisecond
	}
	c.poll = ms("POLL_INTERVAL", 1000, 250)
	c.batch = setting("BATCH_SIZE", 100, 1, 500)
	c.attempts = setting("MAX_ATTEMPTS", 5, 1, math.MaxInt32)
	c.lease = ms("LEASE", 60000, 5000)
	c.execution = ms("EXECUTION_TIMEOUT", 120000, 1000)
	c.operation = ms("OPERATION_TIMEOUT", 60000, int(c.poll.Milliseconds())+1000)
	c.safety = time.Duration(max(int64(500), c.lease.Milliseconds()/6)) * time.Millisecond
	c.grace = ms("SHUTDOWN_GRACE", 5000, 100)
	c.restart = ms("RESTART_DELAY", 1000, 100)
	if bad != nil {
		return c, bad
	}
	c.once = env.HasArg("--once")
	c.dry = env.HasArg("--dry-run")
	c.wakeups = !strings.EqualFold(env.Vars.Get("DOMAIN_EVENTS_WAKEUPS_ENABLED"), "false")
	for _, arg := range env.Args {
		if strings.HasPrefix(arg, "--consumer") {
			id, ok := strings.CutPrefix(arg, "--consumer=")
			if !ok || c.consumer != "" || lookup(id) == nil {
				return c, errors.New("invalid internal --consumer ID")
			}
			c.consumer = id
		}
	}
	return c, nil
}

func (c config) describe(w io.Writer) error {
	var consumer any
	if c.consumer != "" {
		consumer = c.consumer
	}
	mode := "polling-only"
	if c.wakeups {
		mode = "valkey-hints-with-polling"
	}
	var consumers []core.Fields
	for _, d := range definitions {
		consumers = append(consumers, core.Fields{"consumer": d.ID, "topics": []string{d.Topic}, "schemaVersions": []int{1}})
	}
	return json.NewEncoder(w).Encode(core.Fields{"worker": "domain_events", "message": "Dry run mode - resolved configuration",
		"config": core.Fields{"queueBackend": "valkey", "pollIntervalMs": c.poll.Milliseconds(), "batchSize": c.batch, "maxAttempts": c.attempts, "leaseMs": c.lease.Milliseconds(),
			"executionTimeoutMs": c.execution.Milliseconds(), "operationTimeoutMs": c.operation.Milliseconds(), "leaseSafetyMs": c.safety.Milliseconds(),
			"shutdownGraceMs": c.grace.Milliseconds(), "restartDelayMs": c.restart.Milliseconds(), "isolation": "persistent-child-per-consumer",
			"maxChildren": len(consumers), "wakeups": mode, "consumer": consumer, "runOnce": c.once, "consumers": consumers}})
}
