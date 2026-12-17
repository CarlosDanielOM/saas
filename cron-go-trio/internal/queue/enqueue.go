package queue

import (
	"context"
	"strconv"
	"strings"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// EnqueueInput is EnqueueCronJobInput. Strings are trimmed. DedupeToken
// defaults to job:channelID:userID:accountID (non-empty parts);
// DedupeSeconds <= 0 uses CRON_JOBS_DEDUPE_SECONDS (900); QueueKey
// defaults to cron:jobs:queue. Data keeps its order on the wire.
type EnqueueInput struct {
	Job           string
	RequestedBy   string
	UserID        string
	AccountID     string
	ChannelID     string
	Data          bson.D
	DedupeToken   string
	DedupeSeconds int64
	QueueKey      string
}

// EnqueueResult is EnqueueCronJobResult.
type EnqueueResult struct {
	Enqueued bool
	Message  string
	Job      Job
}

// Producer messages, unchanged from TypeScript.
const (
	MessageInvalidJob       = "Invalid cron job name"
	MessageQueued           = "Cron job queued"
	MessageQueuedRecently   = "Cron job already queued recently"
	MessageDurablyAccepted  = "Cron job durably accepted"
	MessageAlreadyAccepted  = "Cron job already accepted"
	MessageInvalidChannel   = "Invalid channel ID"
	MessageMissingVOD       = "Missing VOD URL"
	MessageInvalidCadence   = "Invalid maintenance cadence"
	streamOfflineSource     = "stream_offline"
	defaultDedupeTokenParts = 4
)

func defaultDedupeToken(in EnqueueInput) string {
	parts := make([]string, 0, defaultDedupeTokenParts)
	for _, part := range []string{in.Job, in.ChannelID, in.UserID, in.AccountID} {
		if trimmed := doc.TrimSpace(part); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, ":")
}

// Enqueue is enqueueCronJob. Stream-memory jobs on the stream-memory queue
// and clip analysis on the clip queue are durably accepted in Mongo first
// and then published; everything else uses one atomic Redis script so a
// dedupe marker never acknowledges an unpushed job. Stream-offline session
// jobs also write a permanent acceptance key that survives response loss
// and dedupe expiry. An error after durable acceptance leaves the intent
// for Recover to publish.
func (q *Queue) Enqueue(ctx context.Context, in EnqueueInput) (EnqueueResult, error) {
	name := doc.TrimSpace(in.Job)
	now := q.now()
	if name == "" {
		return EnqueueResult{Message: MessageInvalidJob, Job: Job{ID: q.deps.UUID(), RequestedAt: doc.ISOTime(now)}}, nil
	}
	job := Job{
		ID:          q.deps.UUID(),
		Job:         name,
		RequestedAt: doc.ISOTime(now),
		RequestedBy: doc.TrimSpace(in.RequestedBy),
		UserID:      doc.TrimSpace(in.UserID),
		AccountID:   doc.TrimSpace(in.AccountID),
		ChannelID:   doc.TrimSpace(in.ChannelID),
		Data:        in.Data,
	}
	token := doc.TrimSpace(in.DedupeToken)
	if token == "" {
		token = defaultDedupeToken(in)
	}
	seconds := in.DedupeSeconds
	if seconds <= 0 {
		seconds = dedupeSeconds(envNumber(q.deps.Vars, envJobsDedupe, defaultJobsDedupe))
	} else {
		seconds = max(seconds, minimumDedupeSeconds)
	}
	queueKey := doc.TrimSpace(in.QueueKey)
	if queueKey == "" {
		queueKey = JobsQueueKey
	}

	if durableQueue(queueKey, name) {
		if token != "" {
			job.DedupeKey = DedupeKey(token)
		}
		return q.enqueueDurable(ctx, job, queueKey, seconds)
	}

	client, err := q.redis(ctx)
	if err != nil {
		return EnqueueResult{}, err
	}
	if token == "" {
		if err := client.LPush(ctx, queueKey, Serialize(job)); err != nil {
			return EnqueueResult{}, err
		}
		return EnqueueResult{Enqueued: true, Message: MessageQueued, Job: job}, nil
	}
	job.DedupeKey = DedupeKey(token)
	keys := []string{job.DedupeKey, queueKey}
	// Automatic session jobs are one-shot: acceptance is kept apart from the
	// TTL marker that workers delete, covering a lost enqueue response.
	if session := doc.Trimmed(in.Data, "sessionID"); doc.String(in.Data, "source") == streamOfflineSource && session != "" {
		keys = append(keys, AcceptedPrefix+":"+name+":"+job.ChannelID+":"+session)
	}
	reply, err := client.Eval(ctx, EnqueueDeduplicated, keys, strconv.FormatInt(seconds, 10), Serialize(job))
	if err != nil {
		return EnqueueResult{}, err
	}
	if replyInt(reply) == 0 {
		return EnqueueResult{Message: MessageQueuedRecently, Job: job}, nil
	}
	return EnqueueResult{Enqueued: true, Message: MessageQueued, Job: job}, nil
}

func (q *Queue) enqueueDurable(ctx context.Context, job Job, queueKey string, seconds int64) (EnqueueResult, error) {
	acceptance := AutomaticKey(job)
	// A pre-upgrade marker has no recoverable payload: keep it as an
	// unknown legacy acceptance unless a real old payload is consumed.
	legacy := false
	if acceptance != "" {
		client, err := q.redis(ctx)
		if err != nil {
			return EnqueueResult{}, err
		}
		if legacy, err = client.Exists(ctx, acceptance); err != nil {
			return EnqueueResult{}, err
		}
	}
	prepared, err := q.Prepare(ctx, job, queueKey, PrepareOptions{DedupeSeconds: seconds, AcceptanceKey: acceptance, LegacyAccepted: legacy})
	if err != nil {
		return EnqueueResult{}, err
	}
	if prepared.Status == StatusQueued {
		if _, err := q.Publish(ctx, prepared.Job, queueKey); err != nil {
			return EnqueueResult{}, err
		}
	}
	if prepared.Created && prepared.Status == StatusQueued {
		return EnqueueResult{Enqueued: true, Message: MessageDurablyAccepted, Job: prepared.Job}, nil
	}
	return EnqueueResult{Message: MessageAlreadyAccepted, Job: prepared.Job}, nil
}

// ClearDedupe is clearCronJobDedupeByKey: delete a dedupe marker so the
// same work may be queued again. Empty keys are ignored.
func (q *Queue) ClearDedupe(ctx context.Context, dedupeKey string) error {
	key := doc.TrimSpace(dedupeKey)
	if key == "" {
		return nil
	}
	client, err := q.redis(ctx)
	if err != nil {
		return err
	}
	return client.Del(ctx, key)
}
