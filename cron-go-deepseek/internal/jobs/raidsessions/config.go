package raidsessions

import "time"

const (
	workerName  = "raid-sessions"
	prefix      = "raid_sessions"
	batchMetric = "batch_items"
	mongoCaller = "raid-sessions"
	dryRunText  = `{"worker":"raid-sessions","batchSize":200}`
	watchdog    = 20 * time.Second
	readyLog    = "Raid session worker ready"
)
