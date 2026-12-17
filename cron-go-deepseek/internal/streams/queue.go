package streams

import (
	"context"
	"errors"
	"math"

	"dimacron/internal/platform"
	"dimacron/internal/queue"
	"dimacron/internal/wire"
)

func dedupeSecondsFromEnv(env *platform.Env, key string, fallback int64) (int, error) {
	raw := ""
	if env != nil && env.Vars != nil {
		raw = env.Vars.Get(key)
	}
	if raw == "" {
		return int(fallback), nil
	}
	parsed, ok := toNumberJS(raw)
	if !ok || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, errors.New("Invalid dedupe duration")
	}
	if parsed < 60 {
		parsed = 60
	}
	return int(parsed), nil
}

// EnqueueStreamMemorySummary mirrors enqueueStreamMemorySummaryJob on the
// durable stream-memory queue.
func (b *Backend) EnqueueStreamMemorySummary(ctx context.Context, input SummaryEnqueueInput) (QueueResult, error) {
	channelID := wire.TrimSpace(input.ChannelID)
	sessionID := wire.TrimSpace(input.SessionID)
	streamID := wire.TrimSpace(input.StreamID)
	reason := wire.TrimSpace(input.Reason)
	if reason == "" {
		reason = "stream_offline"
	}
	source := input.Source
	if source == "" {
		source = "stream_offline"
	}
	if channelID == "" {
		return QueueResult{Enqueued: false, Message: "Invalid channel ID", DedupeKey: ""}, nil
	}
	if b == nil || b.jobs == nil {
		return QueueResult{}, errors.New("stream queue unavailable")
	}
	dedupeSeconds, err := dedupeSecondsFromEnv(b.env, "STREAM_MEMORY_SUMMARY_DEDUPE_SECONDS", 12*3600)
	if err != nil {
		return QueueResult{}, err
	}
	dedupeToken := joinNonEmpty(":", "stream-memory-summary", channelID, sessionID, streamID)
	result, err := b.jobs.Enqueue(ctx, queue.EnqueueInput{
		Job:           "stream-memory-summary",
		QueueKey:      queue.StreamMemoryQueueKey,
		RequestedBy:   wire.TrimSpace(input.RequestedBy),
		ChannelID:     channelID,
		AccountID:     channelID,
		DedupeToken:   dedupeToken,
		DedupeSeconds: dedupeSeconds,
		Data: map[string]any{
			"reason":        reason,
			"source":        source,
			"sessionID":     sessionID,
			"streamID":      streamID,
			"notBeforeUnix": input.NotBeforeUnix,
		},
	})
	if err != nil {
		return QueueResult{}, err
	}
	dedupeKey := result.Job.DedupeKey
	if dedupeKey == "" {
		dedupeKey = platform.CronJobsDedupeKey(dedupeToken)
	}
	return QueueResult{Enqueued: result.Enqueued, Message: result.Message, DedupeKey: dedupeKey}, nil
}

// EnqueueClipRecommendation mirrors enqueueClipRecommendationJob for automatic
// post-stream analysis on the durable clip-recommendations queue.
func (b *Backend) EnqueueClipRecommendation(ctx context.Context, input ClipEnqueueInput) (QueueResult, error) {
	channelID := wire.TrimSpace(input.ChannelID)
	sessionID := wire.TrimSpace(input.SessionID)
	streamID := wire.TrimSpace(input.StreamID)
	vodURL := "twitch-latest:" + channelID
	if channelID == "" {
		return QueueResult{Enqueued: false, Message: "Invalid channel ID", DedupeKey: ""}, nil
	}
	if b == nil || b.jobs == nil {
		return QueueResult{}, errors.New("stream queue unavailable")
	}
	dedupeSeconds, err := dedupeSecondsFromEnv(b.env, "CLIP_RECOMMENDATIONS_DEDUPE_SECONDS", 6*3600)
	if err != nil {
		return QueueResult{}, err
	}
	source := input.Source
	if source == "" {
		source = "stream_offline"
	}
	dedupeToken := joinNonEmpty(":", "clip-recommendation-analysis", channelID, sessionID, firstNonEmpty(streamID, vodURL))
	result, err := b.jobs.Enqueue(ctx, queue.EnqueueInput{
		Job:           "clip-recommendation-analysis",
		QueueKey:      queue.ClipRecommendationsQueueKey,
		RequestedBy:   wire.TrimSpace(input.RequestedBy),
		ChannelID:     channelID,
		AccountID:     channelID,
		DedupeToken:   dedupeToken,
		DedupeSeconds: dedupeSeconds,
		Data: map[string]any{
			"channel":            wire.TrimSpace(input.Channel),
			"sessionID":          sessionID,
			"streamID":           streamID,
			"vodID":              "",
			"vodUrl":             vodURL,
			"source":             source,
			"vodDurationMinutes": input.DurationMinutes,
			"notBeforeUnix":      input.NotBeforeUnix,
		},
	})
	if err != nil {
		return QueueResult{}, err
	}
	dedupeKey := result.Job.DedupeKey
	if dedupeKey == "" {
		dedupeKey = platform.CronJobsDedupeKey(dedupeToken)
	}
	return QueueResult{Enqueued: result.Enqueued, Message: result.Message, DedupeKey: dedupeKey}, nil
}
