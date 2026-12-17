package defense

import "dimacron/internal/raids"

const (
	QueueKey                 = raids.FollowDefenseQueueKey
	MaxEventAgeMs            = raids.FollowDefenseMaxEventAgeMs
	QueueDataPrefix          = raids.FollowDefenseQueueDataPrefix
	QueueEventTTLSeconds     = raids.FollowDefenseQueueEventTTL
	SummaryRetentionSeconds  = 48 * 60 * 60
	SummaryClaimLeaseSeconds = 120
	SummaryBackoffMs         = 30_000
	SummaryStaleMs           = 5 * 60_000
	SummaryBatchSize         = 25
)

func Keys(channelID string) raids.DefenseKeys {
	return raids.FollowDefenseKeys(channelID)
}

func QueueDataKey(eventID string) string {
	return raids.FollowDefenseQueueDataKey(eventID)
}
