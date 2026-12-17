package queue

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ProducerResult is IEnqueueJobResult: Job is nil when input was rejected
// before reaching the queue.
type ProducerResult struct {
	Enqueued  bool
	Message   string
	DedupeKey string
	Job       *Job
}

func producerResult(result EnqueueResult, fallbackToken string) ProducerResult {
	key := result.Job.DedupeKey
	if key == "" {
		key = DedupeKey(fallbackToken)
	}
	job := result.Job
	return ProducerResult{Enqueued: result.Enqueued, Message: result.Message, DedupeKey: key, Job: &job}
}

func joinNonEmpty(parts ...string) string {
	kept := parts[:0:0]
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, ":")
}

// jsNumber is Number(value || 0) for a numeric producer input, in the BSON
// shape a JavaScript producer stores.
func jsNumber(value float64) any {
	if math.IsNaN(value) {
		value = 0
	}
	return doc.NumberValue(value)
}

// StreamMemorySummaryDedupeKey is getStreamMemorySummaryDedupeKey.
func StreamMemorySummaryDedupeKey(channelID, sessionID, streamID string) string {
	return DedupeKey(joinNonEmpty(StreamMemorySummaryJob, doc.TrimSpace(channelID), doc.TrimSpace(sessionID), doc.TrimSpace(streamID)))
}

// WeeklyPeriodToken is getWeeklyMaintenancePeriodToken: ISO week in UTC,
// for example "2026-W01".
func WeeklyPeriodToken(at time.Time) string {
	year, week := at.UTC().ISOWeek()
	return fmt.Sprintf("%d-W%02d", year, week)
}

// MonthlyPeriodToken is getMonthlyMaintenancePeriodToken: "2026-11" in UTC.
func MonthlyPeriodToken(at time.Time) string {
	at = at.UTC()
	return fmt.Sprintf("%d-%02d", at.Year(), int(at.Month()))
}

// Cadence is a memory maintenance schedule.
type Cadence string

const (
	Weekly  Cadence = "weekly"
	Monthly Cadence = "monthly"
)

// MaintenanceDedupeKey is getMaintenanceDedupeKey.
func MaintenanceDedupeKey(channelID string, cadence Cadence, periodToken string) string {
	return DedupeKey("stream-memory-" + string(cadence) + ":" + doc.TrimSpace(channelID) + ":" + doc.TrimSpace(periodToken))
}

// SummaryInput is IEnqueueStreamMemorySummaryJobInput. Reason and Source
// default to "stream_offline" (Source is not trimmed, as in TypeScript).
type SummaryInput struct {
	ChannelID     string
	SessionID     string
	StreamID      string
	Reason        string
	Source        string
	NotBeforeUnix float64
	RequestedBy   string
}

// EnqueueStreamMemorySummary is enqueueStreamMemorySummaryJob. A
// stream-offline summary with a session is accepted permanently per
// channel and session.
func (q *Queue) EnqueueStreamMemorySummary(ctx context.Context, in SummaryInput) (ProducerResult, error) {
	channelID := doc.TrimSpace(in.ChannelID)
	sessionID := doc.TrimSpace(in.SessionID)
	streamID := doc.TrimSpace(in.StreamID)
	reason := doc.TrimSpace(in.Reason)
	if reason == "" {
		reason = streamOfflineSource
	}
	source := in.Source
	if source == "" {
		source = streamOfflineSource
	}
	if channelID == "" {
		return ProducerResult{Message: MessageInvalidChannel}, nil
	}
	token := joinNonEmpty(StreamMemorySummaryJob, channelID, sessionID, streamID)
	result, err := q.Enqueue(ctx, EnqueueInput{
		Job: StreamMemorySummaryJob, QueueKey: StreamMemoryQueueKey, RequestedBy: in.RequestedBy,
		ChannelID: channelID, AccountID: channelID, DedupeToken: token,
		DedupeSeconds: dedupeSeconds(envNumber(q.deps.Vars, envSummaryDedupe, defaultSummaryDedupe)),
		Data: bson.D{
			{Key: "reason", Value: reason},
			{Key: "source", Value: source},
			{Key: "sessionID", Value: sessionID},
			{Key: "streamID", Value: streamID},
			{Key: "notBeforeUnix", Value: jsNumber(in.NotBeforeUnix)},
		},
	})
	if err != nil {
		return ProducerResult{}, err
	}
	return producerResult(result, token), nil
}

// MaintenanceInput is IEnqueueMemoryMaintenanceJobInput. PeriodToken
// defaults to the current period; Reason to "<cadence>_maintenance".
type MaintenanceInput struct {
	ChannelID   string
	Cadence     Cadence
	PeriodToken string
	Reason      string
	RequestedBy string
}

// EnqueueMemoryMaintenance is enqueueMemoryMaintenanceJob: one weekly or
// monthly job per channel and period.
func (q *Queue) EnqueueMemoryMaintenance(ctx context.Context, in MaintenanceInput) (ProducerResult, error) {
	channelID := doc.TrimSpace(in.ChannelID)
	if channelID == "" {
		return ProducerResult{Message: MessageInvalidChannel}, nil
	}
	if in.Cadence != Weekly && in.Cadence != Monthly {
		return ProducerResult{Message: MessageInvalidCadence}, nil
	}
	reason := doc.TrimSpace(in.Reason)
	if reason == "" {
		reason = string(in.Cadence) + "_maintenance"
	}
	period := doc.TrimSpace(in.PeriodToken)
	job, envName, fallback := StreamMemoryMonthlyJob, envMonthlyDedupe, float64(defaultMonthlyDedupe)
	if in.Cadence == Weekly {
		job, envName, fallback = StreamMemoryWeeklyJob, envWeeklyDedupe, defaultWeeklyDedupe
	}
	if period == "" {
		if in.Cadence == Weekly {
			period = WeeklyPeriodToken(q.now())
		} else {
			period = MonthlyPeriodToken(q.now())
		}
	}
	token := "stream-memory-" + string(in.Cadence) + ":" + channelID + ":" + period
	result, err := q.Enqueue(ctx, EnqueueInput{
		Job: job, QueueKey: StreamMemoryQueueKey, RequestedBy: in.RequestedBy,
		ChannelID: channelID, AccountID: channelID, DedupeToken: token,
		DedupeSeconds: dedupeSeconds(envNumber(q.deps.Vars, envName, fallback)),
		Data: bson.D{
			{Key: "cadence", Value: string(in.Cadence)},
			{Key: "periodToken", Value: period},
			{Key: "reason", Value: reason},
			{Key: "source", Value: string(in.Cadence) + "_maintenance"},
		},
	})
	if err != nil {
		return ProducerResult{}, err
	}
	return producerResult(result, token), nil
}

// ClipRecommendationDedupeKey is getClipRecommendationDedupeKey.
func ClipRecommendationDedupeKey(channelID, sessionID, vodID string) string {
	return DedupeKey(joinNonEmpty(ClipAnalysisJob, doc.TrimSpace(channelID), doc.TrimSpace(sessionID), doc.TrimSpace(vodID)))
}

// ClipInput is EnqueueClipRecommendationJobInput. Source is
// "stream_offline" or "manual" (written unchanged; omitted when empty).
type ClipInput struct {
	ChannelID          string
	Channel            string
	SessionID          string
	StreamID           string
	VodID              string
	VodURL             string
	Source             string
	RequestedBy        string
	VodDurationMinutes float64
	NotBeforeUnix      float64
}

// EnqueueClipRecommendation is enqueueClipRecommendationJob. The dedupe
// token uses the VOD ID, else the stream ID, else the VOD URL.
func (q *Queue) EnqueueClipRecommendation(ctx context.Context, in ClipInput) (ProducerResult, error) {
	channelID := doc.TrimSpace(in.ChannelID)
	vodURL := doc.TrimSpace(in.VodURL)
	sessionID := doc.TrimSpace(in.SessionID)
	streamID := doc.TrimSpace(in.StreamID)
	vodID := doc.TrimSpace(in.VodID)
	if channelID == "" {
		return ProducerResult{Message: MessageInvalidChannel}, nil
	}
	if vodURL == "" {
		return ProducerResult{Message: MessageMissingVOD}, nil
	}
	target := vodID
	if target == "" {
		target = streamID
	}
	if target == "" {
		target = vodURL
	}
	token := joinNonEmpty(ClipAnalysisJob, channelID, sessionID, target)
	data := bson.D{
		{Key: "channel", Value: doc.TrimSpace(in.Channel)},
		{Key: "sessionID", Value: sessionID},
		{Key: "streamID", Value: streamID},
		{Key: "vodID", Value: vodID},
		{Key: "vodUrl", Value: vodURL},
	}
	if in.Source != "" {
		data = append(data, bson.E{Key: "source", Value: in.Source})
	}
	data = append(data,
		bson.E{Key: "vodDurationMinutes", Value: jsNumber(in.VodDurationMinutes)},
		bson.E{Key: "notBeforeUnix", Value: jsNumber(in.NotBeforeUnix)})
	result, err := q.Enqueue(ctx, EnqueueInput{
		Job: ClipAnalysisJob, QueueKey: ClipQueueKey, RequestedBy: in.RequestedBy,
		ChannelID: channelID, AccountID: channelID, DedupeToken: token,
		DedupeSeconds: dedupeSeconds(envNumber(q.deps.Vars, envClipDedupe, defaultClipDedupe)),
		Data:          data,
	})
	if err != nil {
		return ProducerResult{}, err
	}
	return producerResult(result, token), nil
}

// FollowLedgerDedupeKey is getFollowLedgerDedupeKey.
func FollowLedgerDedupeKey(channelID string) string {
	return DedupeKey(FollowLedgerDedupePrefix + ":" + doc.TrimSpace(channelID))
}

// EnqueueFollowLedgerSync is enqueueFollowLedgerSyncJob on the shared
// cron:jobs:queue. Reason defaults to "manual_request".
func (q *Queue) EnqueueFollowLedgerSync(ctx context.Context, channelID, reason, requestedBy string) (ProducerResult, error) {
	channel := doc.TrimSpace(channelID)
	why := doc.TrimSpace(reason)
	if why == "" {
		why = "manual_request"
	}
	if channel == "" {
		return ProducerResult{Message: MessageInvalidChannel}, nil
	}
	token := FollowLedgerDedupePrefix + ":" + channel
	result, err := q.Enqueue(ctx, EnqueueInput{
		Job: FollowLedgerJob, ChannelID: channel, AccountID: channel, RequestedBy: requestedBy,
		DedupeSeconds: dedupeSeconds(envNumber(q.deps.Vars, envFollowLedgerDedupe, defaultFollowDedupe)),
		DedupeToken:   token,
		Data:          bson.D{{Key: "reason", Value: why}, {Key: "type", Value: FollowLedgerJob}},
	})
	if err != nil {
		return ProducerResult{}, err
	}
	return producerResult(result, token), nil
}
