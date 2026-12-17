package usage

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"
)

const enqueueAiUsageBackfillLua = `
if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'EX', ARGV[2]) then
  redis.call('RPUSH', KEYS[2], ARGV[3])
  return 1
end
return 0
`

// GetAiUsageDesiredCoverageStart mirrors getAiUsageDesiredCoverageStart.
func GetAiUsageDesiredCoverageStart(planTier any, now time.Time) time.Time {
	retentionDays := GetAiUsageRetentionDays(planTier)
	start := now.UTC()
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	return start.AddDate(0, 0, -(retentionDays - 1))
}

// ParseAiUsageBackfillJob mirrors parseAiUsageBackfillJob.
func ParseAiUsageBackfillJob(raw string) *AiUsageBackfillJob {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil
	}
	coverageStart, coverageOK := parseDateValue(parsed["coverageStart"])
	requestedAt, requestedOK := parseDateValue(parsed["requestedAt"])
	id := safePart(parsed["id"])
	channelID := safePart(parsed["channelID"])
	customerID := safePart(parsed["customerId"])
	dedupeKey := safePart(parsed["dedupeKey"])
	if id == "" || channelID == "" || customerID == "" || dedupeKey == "" || !coverageOK || !requestedOK {
		return nil
	}
	attempts := 0
	switch value := parsed["attempts"].(type) {
	case float64:
		if !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value {
			if value < 0 {
				attempts = 0
			} else if value > math.MaxInt32 {
				attempts = math.MaxInt32
			} else {
				attempts = int(value)
			}
		}
	case int:
		if value > 0 {
			attempts = value
		}
	case int64:
		if value > 0 {
			attempts = int(value)
		}
	}
	reason := "api_request"
	if value, ok := parsed["reason"].(string); ok && (value == "daily_sweep" || value == "startup_sweep") {
		reason = value
	}
	return &AiUsageBackfillJob{
		ID: id, ChannelID: channelID, CustomerID: customerID,
		PlanTier:      NormalizeTier(parsed["planTier"]),
		CoverageStart: isoMillis(coverageStart), RequestedAt: isoMillis(requestedAt),
		Reason: reason, Attempts: attempts, DedupeKey: dedupeKey,
	}
}

// EnqueueAiUsageBackfill mirrors enqueueAiUsageBackfill.
func EnqueueAiUsageBackfill(ctx context.Context, cache Cache, input BackfillEnqueueInput) (BackfillEnqueueResult, error) {
	if cache == nil {
		return BackfillEnqueueResult{}, errors.New("AI usage backfill cache is unavailable")
	}
	now := time.Now().UTC()
	if input.Now != nil {
		now = *input.Now
	}
	channelID := safePart(input.ChannelID)
	customerID := safePart(input.CustomerID)
	if channelID == "" || customerID == "" {
		return BackfillEnqueueResult{}, errors.New("AI usage backfill requires channel and customer IDs")
	}
	planTier := NormalizeTier(input.PlanTier)
	coverageStart := GetAiUsageDesiredCoverageStart(planTier, now)
	if input.CoverageStart != nil {
		coverageStart = *input.CoverageStart
	}
	dedupeSeconds := input.DedupeSeconds
	if dedupeSeconds == 0 {
		dedupeSeconds = AIUsageBackfillDedupeSeconds
	}
	if dedupeSeconds < 300 {
		dedupeSeconds = 300
	}
	dedupeKey := AIUsageBackfillDedupePrefix + ":v" + itoa(AIUsageReportVersion) + ":" + channelID + ":" + customerID
	reason := input.Reason
	if reason == "" {
		reason = "api_request"
	}
	job := AiUsageBackfillJob{
		ID: newUUID(), ChannelID: channelID, CustomerID: customerID,
		PlanTier: planTier, CoverageStart: isoMillis(coverageStart),
		RequestedAt: isoMillis(now), Reason: reason, Attempts: 0, DedupeKey: dedupeKey,
	}
	payload, err := marshalJSON(job)
	if err != nil {
		return BackfillEnqueueResult{}, err
	}
	value, err := cache.Eval(ctx, enqueueAiUsageBackfillLua, []string{dedupeKey, AIUsageBackfillQueueKey},
		job.ID, strconv.Itoa(dedupeSeconds), string(payload))
	if err != nil {
		return BackfillEnqueueResult{}, err
	}
	count, _ := int64FromAny(value)
	return BackfillEnqueueResult{Enqueued: count == 1, Job: job}, nil
}

// BackfillSyncOptionsFromEnv normalizes the module-level settings.
func BackfillSyncOptionsWithDefaults(options BackfillSyncOptions) BackfillSyncOptions {
	if options.OverlapDays == 0 || math.IsNaN(float64(options.OverlapDays)) {
		options.OverlapDays = 2
	}
	if options.OverlapDays < 1 {
		options.OverlapDays = 1
	}
	if options.FreshnessMS == 0 {
		options.FreshnessMS = millisecondsPerDay
	}
	if options.FreshnessMS < 60_000 {
		options.FreshnessMS = 60_000
	}
	return options
}
