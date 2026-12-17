package roulettecompletion

import "time"

const (
	workerName  = "roulette-completion"
	prefix      = "roulette_completion"
	batchMetric = "batch_channels"

	dryRunText  = "roulette-completion: durable Mongo deadlines, no external providers"
	mongoCaller = "roulette-worker"
	watchdog    = 20 * time.Second
	idleDelay   = time.Second
)
