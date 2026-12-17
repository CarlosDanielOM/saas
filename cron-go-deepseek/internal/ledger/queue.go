package ledger

import (
	"context"
	"errors"
	"math"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

// EnqueueFollowLedgerSyncJobResult mirrors EnqueueFollowLedgerSyncJobResult.
type EnqueueFollowLedgerSyncJobResult struct {
	Enqueued  bool       `json:"enqueued"`
	Message   string     `json:"message"`
	DedupeKey string     `json:"dedupeKey"`
	Job       *queue.Job `json:"job,omitempty"`
}

// FollowLedgerDedupeKey mirrors getFollowLedgerDedupeKey(channelID).
func FollowLedgerDedupeKey(channelID string) string {
	return queue.CronJobDedupeKey(QueueDedupePrefix + ":" + NormalizeValue(channelID))
}

// FollowLedgerDedupeSeconds reads FOLLOW_LEDGER_QUEUE_DEDUPE_SECONDS with the
// Math.max(60, ...) floor and 900 default.
func FollowLedgerDedupeSeconds(vars platform.Vars) (int, error) {
	env := &platform.Env{Vars: vars}
	maxSeconds := int64(math.MaxInt64 / int64(time.Second))
	seconds, err := env.Int("FOLLOW_LEDGER_QUEUE_DEDUPE_SECONDS", DefaultQueueDedupeSeconds, MinQueueDedupeSeconds, maxSeconds)
	if err != nil {
		return 0, err
	}
	return int(seconds), nil
}

// BuildFollowLedgerEnqueueInput mirrors the input object passed to
// enqueueCronJob by enqueueFollowLedgerSyncJob. The boolean is false when the
// channel ID is blank.
func BuildFollowLedgerEnqueueInput(
	vars platform.Vars,
	channelID, reason, requestedBy string,
) (queue.EnqueueInput, string, bool, error) {
	normalizedChannelID := NormalizeValue(channelID)
	normalizedReason := NormalizeValue(reason)
	if normalizedReason == "" {
		normalizedReason = "manual_request"
	}
	baseDedupeKey := FollowLedgerDedupeKey(normalizedChannelID)
	if normalizedChannelID == "" {
		return queue.EnqueueInput{}, "", false, nil
	}
	dedupeSeconds, err := FollowLedgerDedupeSeconds(vars)
	if err != nil {
		return queue.EnqueueInput{}, "", false, err
	}
	input := queue.EnqueueInput{
		Job:           JobName,
		ChannelID:     normalizedChannelID,
		AccountID:     normalizedChannelID,
		RequestedBy:   requestedBy,
		DedupeSeconds: dedupeSeconds,
		DedupeToken:   QueueDedupePrefix + ":" + normalizedChannelID,
		Data: map[string]any{
			"reason": normalizedReason,
			"type":   JobName,
		},
	}
	return input, baseDedupeKey, true, nil
}

// EnqueueFollowLedgerSyncJob mirrors enqueueFollowLedgerSyncJob through the
// shared queue.Client.
func EnqueueFollowLedgerSyncJob(
	ctx context.Context,
	client *queue.Client,
	vars platform.Vars,
	channelID, reason, requestedBy string,
) (EnqueueFollowLedgerSyncJobResult, error) {
	input, baseDedupeKey, valid, err := BuildFollowLedgerEnqueueInput(vars, channelID, reason, requestedBy)
	if err != nil {
		return EnqueueFollowLedgerSyncJobResult{}, err
	}
	if !valid {
		return EnqueueFollowLedgerSyncJobResult{
			Enqueued:  false,
			Message:   "Invalid channel ID",
			DedupeKey: "",
		}, nil
	}
	if client == nil {
		return EnqueueFollowLedgerSyncJobResult{}, errors.New("follow-ledger queue client is not configured")
	}
	result, err := client.Enqueue(ctx, input)
	if err != nil {
		return EnqueueFollowLedgerSyncJobResult{}, err
	}
	dedupeKey := result.Job.DedupeKey
	if dedupeKey == "" {
		dedupeKey = baseDedupeKey
	}
	job := result.Job
	return EnqueueFollowLedgerSyncJobResult{
		Enqueued:  result.Enqueued,
		Message:   result.Message,
		DedupeKey: dedupeKey,
		Job:       &job,
	}, nil
}
