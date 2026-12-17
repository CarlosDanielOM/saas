package lab

import "time"

const (
	// Target is the only SAAS_TARGET value accepted by this isolated black-box lab.
	Target = "cron-go-lab"

	// BinaryPath is the exact candidate cron binary path in a saas-ops cron candidate.
	BinaryPath = "/app/cron"

	// TestDBPrefix is the required Mongo database name prefix for the base fixture
	// URI and every per-test database. Base names match ^cron_go_lab(_[a-z0-9_]+)?$.
	TestDBPrefix = "cron_go_lab"

	// DefaultTimeout bounds one worker invocation when RunOptions.Timeout is zero.
	DefaultTimeout = 15 * time.Second
	// MinTimeout is the smallest explicit worker timeout accepted (10s+ contract).
	MinTimeout = 10 * time.Second
	// DefaultMaxOutputBytes bounds stdout and stderr independently.
	DefaultMaxOutputBytes = 64 * 1024
)

// expectedWorkers is the exact registry order from the TypeScript supervisor
// (dimabot/src/workers/cron.index.ts) and CONTRACT.md.
var expectedWorkers = [...]string{
	"dashboard-activity",
	"raid-analytics",
	"stream-activity",
	"goals",
	"duel",
	"widgets",
	"credit-gifts",
	"semantic-moderation",
	"roulette-actions",
	"roulette-completion",
	"follow-defense-baseline",
	"raid-sessions",
	"follow-defense-actions",
	"follow-defense",
	"follow-ledger",
	"stream-analytics",
	"domain-events",
	"eventsub-reconciliation",
	"free-credit-reset",
	"ai-usage-receipts",
	"ai-usage-backfill",
	"tts-usage",
	"stream-memory",
	"temporary-roles",
	"timer",
	"activation-reminder",
	"vod-clip-recommender",
	"chat-log-retention",
	"media-optimize",
	"growth-commercial",
	"growth-delivery",
}

// WorkerCount is the exact number of workers required by lab.Run.
const WorkerCount = 31

// Workers returns a copy of the expected worker names in canonical order.
func Workers() []string {
	out := make([]string, len(expectedWorkers))
	copy(out, expectedWorkers[:])
	return out
}

func isKnownWorker(worker string) bool {
	for _, name := range expectedWorkers {
		if name == worker {
			return true
		}
	}
	return false
}
