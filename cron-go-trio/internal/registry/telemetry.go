package registry

import (
	"dimacron/internal/core"
	"dimacron/internal/defense"
	"dimacron/internal/queue"
	"dimacron/internal/usage"
)

// QueueFor describes the physical transport, not scheduled Mongo intents.
// Usage producers append. Cron job producers prepend.
func QueueFor(name string) core.WorkerQueue {
	switch name {
	case "follow-defense":
		return core.WorkerQueue{DueSets: defense.MaintenanceDueQueues()}
	case "ai-usage-receipts", "ai-usage-backfill":
		q := usage.ReceiptsQueue
		if name == "ai-usage-backfill" {
			q = usage.BackfillsQueue
		}
		return core.WorkerQueue{Pending: q.Queue, Processing: q.Processing, Dead: q.Dead}
	case "stream-memory":
		return core.WorkerQueue{Pending: queue.StreamMemoryQueueKey, Processing: queue.StreamMemoryProcessingKey, Dead: queue.StreamMemoryDeadLetterKey, Tail: true}
	case "vod-clip-recommender":
		return core.WorkerQueue{Pending: queue.ClipQueueKey, Processing: queue.ClipProcessingKey, Dead: queue.ClipDeadLetterKey, Tail: true}
	case "follow-ledger":
		return core.WorkerQueue{Pending: queue.JobsQueueKey, Dead: queue.JobsDeadLetterKey, Tail: true}
	}
	return core.WorkerQueue{Documents: documentQueues(name)}
}
