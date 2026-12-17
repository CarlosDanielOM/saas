package usage

import (
	"context"
	"errors"
	"math"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// Backfill queue keys (ai_usage_backfill_queue.ts).
const (
	BackfillQueueKey      = "cron:ai-usage-backfills:queue"
	BackfillProcessingKey = "cron:ai-usage-backfills:processing"
	BackfillDeadKey       = "cron:ai-usage-backfills:dead"
	backfillDedupePrefix  = "cron:ai-usage-backfills:dedupe"
	ScriptEnqueueBackfill = `
if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'EX', ARGV[2]) then
  redis.call('RPUSH', KEYS[2], ARGV[3])
  return 1
end
return 0
`
)

// Backfill reasons.
const (
	ReasonAPIRequest   = "api_request"
	ReasonDailySweep   = "daily_sweep"
	ReasonStartupSweep = "startup_sweep"
)

// BackfillJob is AiUsageBackfillJob. PlanTier may carry the raw users
// plan_tier once the worker re-reads it; retention normalizes it.
type BackfillJob struct {
	ID, ChannelID, CustomerID, PlanTier string
	CoverageStart, RequestedAt          string
	Reason                              string
	Attempts                            float64
	DedupeKey                           string
}

// JSON is JSON.stringify(job).
func (j BackfillJob) JSON() string {
	return StringifyJSON(Object{
		{"id", j.ID}, {"channelID", j.ChannelID}, {"customerId", j.CustomerID}, {"planTier", j.PlanTier},
		{"coverageStart", j.CoverageStart}, {"requestedAt", j.RequestedAt}, {"reason", j.Reason},
		{"attempts", j.Attempts}, {"dedupeKey", j.DedupeKey},
	})
}

func safePart(v any) string {
	s, _ := v.(string)
	return doc.TrimSpace(s)
}

// DesiredCoverageStart is getAiUsageDesiredCoverageStart: UTC midnight of
// the oldest day the plan retains.
func DesiredCoverageStart(planTier any, now time.Time) time.Time {
	return utcDayStart(doc.JSTime(now)).AddDate(0, 0, -(RetentionDays(planTier) - 1))
}

func dateString(v any, present bool) (time.Time, bool) {
	text := ""
	if jsTruthy(v, present) {
		text = jsToString(v)
	}
	return ParseDate(text)
}

// ParseBackfillJob is parseAiUsageBackfillJob; ok is false when malformed.
func ParseBackfillJob(raw string) (BackfillJob, bool) {
	parsed, ok := parseObject(raw)
	if !ok {
		return BackfillJob{}, false
	}
	coverageRaw, hasCoverage := parsed["coverageStart"]
	requestedRaw, hasRequested := parsed["requestedAt"]
	coverageStart, okCoverage := dateString(coverageRaw, hasCoverage)
	requestedAt, okRequested := dateString(requestedRaw, hasRequested)
	job := BackfillJob{
		ID: safePart(parsed["id"]), ChannelID: safePart(parsed["channelID"]), CustomerID: safePart(parsed["customerId"]),
		PlanTier: ValidTier(parsed["planTier"]), DedupeKey: safePart(parsed["dedupeKey"]), Reason: ReasonAPIRequest,
	}
	if job.ID == "" || job.ChannelID == "" || job.CustomerID == "" || job.DedupeKey == "" || !okCoverage || !okRequested {
		return BackfillJob{}, false
	}
	job.CoverageStart, job.RequestedAt = ISO(coverageStart), ISO(requestedAt)
	if reason := parsed["reason"]; reason == ReasonDailySweep || reason == ReasonStartupSweep {
		job.Reason = reason.(string)
	}
	if attempts, ok := parsed["attempts"].(float64); ok && attempts == math.Trunc(attempts) && doc.IsFinite(attempts) {
		job.Attempts = math.Max(0, attempts)
	}
	return job, true
}

// EnqueueInput is the input of enqueueAiUsageBackfill.
type EnqueueInput struct {
	ChannelID, CustomerID string
	PlanTier              any
	CoverageStart         time.Time // zero means the plan's desired start
	Reason                string    // empty means api_request
	Now                   time.Time // zero means now
}

// ErrBackfillIDs keeps the TypeScript message.
var ErrBackfillIDs = errors.New("AI usage backfill requires channel and customer IDs")

// DedupeSeconds is AI_USAGE_BACKFILL_DEDUPE_SECONDS (at least 300).
func DedupeSeconds(vars core.Vars) float64 {
	return math.Max(300, EnvNumber(vars, "AI_USAGE_BACKFILL_DEDUPE_SECONDS", 172_800))
}

// EnqueueBackfill is enqueueAiUsageBackfill: one queued job per channel and
// customer until the job releases its dedupe key (or it expires).
func EnqueueBackfill(ctx context.Context, cache Cache, vars core.Vars, clock core.Clock, in EnqueueInput) (bool, BackfillJob, error) {
	now := in.Now
	if now.IsZero() {
		now = clock.Now()
	}
	now = doc.JSTime(now)
	channelID, customerID := doc.TrimSpace(in.ChannelID), doc.TrimSpace(in.CustomerID)
	if channelID == "" || customerID == "" {
		return false, BackfillJob{}, ErrBackfillIDs
	}
	planTier := ValidTier(in.PlanTier)
	coverageStart := in.CoverageStart
	if coverageStart.IsZero() {
		coverageStart = DesiredCoverageStart(planTier, now)
	}
	reason := in.Reason
	if reason == "" {
		reason = ReasonAPIRequest
	}
	dedupeKey := backfillDedupePrefix + ":v" + doc.FormatNumber(ReportVersion) + ":" + channelID + ":" + customerID
	job := BackfillJob{
		ID: NewUUID(), ChannelID: channelID, CustomerID: customerID, PlanTier: planTier,
		CoverageStart: ISO(coverageStart), RequestedAt: ISO(now), Reason: reason, DedupeKey: dedupeKey,
	}
	n, err := cache.Eval(ctx, ScriptEnqueueBackfill, []string{dedupeKey, BackfillQueueKey}, job.ID, doc.FormatNumber(DedupeSeconds(vars)), job.JSON()).Int64()
	if err != nil {
		return false, job, err
	}
	return n == 1, job, nil
}
