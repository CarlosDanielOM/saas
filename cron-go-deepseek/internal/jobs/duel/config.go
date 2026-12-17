package duel

import "time"

const (
	workerName  = "duel"
	prefix      = "duel"
	batchMetric = "batch_events"
	mongoCaller = "duel-completion"
	dryRunText  = "duel: durable battle deadlines, winner announcements and moderator restoration"

	idleDelay = 500 * time.Millisecond
)

func hasArg(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}
