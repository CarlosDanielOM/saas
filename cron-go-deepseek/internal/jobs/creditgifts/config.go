package creditgifts

import "time"

const (
	workerName  = "credit-gifts"
	prefix      = "credit_gifts"
	batchMetric = "batch_gifts"
	dryRunText  = `{"worker":"credit-gifts"}`

	mongoCaller = "credit-gifts"
	interval    = time.Second
	watchdog    = 90 * time.Second
)

// Config holds the worker's fixed pacing. credit_gifts.worker.ts has no
// environment switches beyond the shared --once/--dry-run flags: each tick
// processes at most one gift and sleeps 1 second between ticks, with a 90 s
// per-pass watchdog shorter than the 120 s durable Mongo lease.
type Config struct {
	Interval time.Duration
	Watchdog time.Duration
}

func loadConfig() Config {
	return Config{Interval: interval, Watchdog: watchdog}
}
