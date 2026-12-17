package rouletteactions

import "time"

const (
	workerName  = "roulette-actions"
	prefix      = "roulette-actions"
	batchMetric = "batch_channels"

	dryRunText  = "roulette-actions: durable, single-claim winner AST execution"
	mongoCaller = "roulette-actions"
	idleDelay   = time.Second
)
