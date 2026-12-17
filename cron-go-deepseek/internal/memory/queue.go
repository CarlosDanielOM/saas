package memory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

func clampIntEnv(raw string, fallback, min int64) (int64, error) {
	value := float64(fallback)
	if raw != "" {
		value = parseJSNumber(raw)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, errors.New("invalid numeric environment value")
	}
	if value < float64(min) {
		value = float64(min)
	}
	return int64(value), nil
}

func summaryDedupeSeconds(vars platform.Vars) (int, error) {
	raw := ""
	if vars != nil {
		raw = vars.Get("STREAM_MEMORY_SUMMARY_DEDUPE_SECONDS")
	}
	value, err := clampIntEnv(raw, StreamMemorySummaryDedupe, 60)
	if err != nil {
		return 0, err
	}
	return int(value), nil
}

func weeklyDedupeSeconds(vars platform.Vars) (int, error) {
	raw := ""
	if vars != nil {
		raw = vars.Get("STREAM_MEMORY_WEEKLY_DEDUPE_SECONDS")
	}
	value, err := clampIntEnv(raw, StreamMemoryWeeklyDedupe, 60)
	if err != nil {
		return 0, err
	}
	return int(value), nil
}

func monthlyDedupeSeconds(vars platform.Vars) (int, error) {
	raw := ""
	if vars != nil {
		raw = vars.Get("STREAM_MEMORY_MONTHLY_DEDUPE_SECONDS")
	}
	value, err := clampIntEnv(raw, StreamMemoryMonthlyDedupe, 60)
	if err != nil {
		return 0, err
	}
	return int(value), nil
}

func pad2(value int) string {
	return fmt.Sprintf("%02d", value)
}

func getISOWeek(now time.Time) (int, int) {
	utc := now.UTC()
	date := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	dayNum := int(date.Weekday())
	if dayNum == 0 {
		dayNum = 7
	}
	date = date.AddDate(0, 0, 4-dayNum)
	yearStart := time.Date(date.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	days := int(date.Sub(yearStart) / (24 * time.Hour))
	week := (days + 1 + 6) / 7
	return date.Year(), week
}

// GetWeeklyMaintenancePeriodToken mirrors getWeeklyMaintenancePeriodToken.
func GetWeeklyMaintenancePeriodToken(now time.Time) string {
	year, week := getISOWeek(now)
	return fmt.Sprintf("%d-W%s", year, pad2(week))
}

// GetMonthlyMaintenancePeriodToken mirrors getMonthlyMaintenancePeriodToken.
func GetMonthlyMaintenancePeriodToken(now time.Time) string {
	utc := now.UTC()
	return fmt.Sprintf("%d-%s", utc.Year(), pad2(int(utc.Month())))
}

// GetCronJobDedupeKey mirrors getCronJobDedupeKey in cron_jobs_queue.ts.
func GetCronJobDedupeKey(token string) string {
	return StreamMemoryDedupePrefix + ":" + TrimJSWhitespace(token)
}

// GetStreamMemorySummaryDedupeKey mirrors getStreamMemorySummaryDedupeKey.
func GetStreamMemorySummaryDedupeKey(channelID, sessionID, streamID string) string {
	parts := make([]string, 0, 4)
	for _, part := range []string{"stream-memory-summary", channelID, sessionID, streamID} {
		normalized := TrimJSWhitespace(part)
		if normalized != "" {
			parts = append(parts, normalized)
		}
	}
	return GetCronJobDedupeKey(strings.Join(parts, ":"))
}

// GetMaintenanceDedupeKey mirrors getMaintenanceDedupeKey.
func GetMaintenanceDedupeKey(channelID, cadence, periodToken string) string {
	token := "stream-memory-" + cadence + ":" + TrimJSWhitespace(channelID) + ":" + TrimJSWhitespace(periodToken)
	return GetCronJobDedupeKey(token)
}

// EnqueueStreamMemorySummaryJobInput mirrors IEnqueueStreamMemorySummaryJobInput.
type EnqueueStreamMemorySummaryJobInput struct {
	ChannelID     string
	SessionID     string
	StreamID      string
	Reason        string
	Source        string
	NotBeforeUnix int64
	RequestedBy   string
}

// EnqueueMemoryMaintenanceJobInput mirrors IEnqueueMemoryMaintenanceJobInput.
type EnqueueMemoryMaintenanceJobInput struct {
	ChannelID   string
	Cadence     string
	PeriodToken string
	Reason      string
	RequestedBy string
}

// EnqueueJobResult mirrors IEnqueueJobResult.
type EnqueueJobResult struct {
	Enqueued  bool
	Message   string
	DedupeKey string
	Job       queue.Job
}

// EnqueueStreamMemorySummaryJob mirrors enqueueStreamMemorySummaryJob.
func EnqueueStreamMemorySummaryJob(ctx context.Context, client *queue.Client, vars platform.Vars, input EnqueueStreamMemorySummaryJobInput) (EnqueueJobResult, error) {
	channelID := TrimJSWhitespace(input.ChannelID)
	sessionID := TrimJSWhitespace(input.SessionID)
	streamID := TrimJSWhitespace(input.StreamID)
	reason := TrimJSWhitespace(input.Reason)
	if reason == "" {
		reason = "stream_offline"
	}
	source := input.Source
	if source == "" {
		source = "stream_offline"
	}
	if channelID == "" {
		return EnqueueJobResult{Enqueued: false, Message: "Invalid channel ID", DedupeKey: ""}, nil
	}
	parts := make([]string, 0, 4)
	for _, part := range []string{"stream-memory-summary", channelID, sessionID, streamID} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	dedupeToken := strings.Join(parts, ":")
	seconds, err := summaryDedupeSeconds(vars)
	if err != nil {
		return EnqueueJobResult{}, err
	}
	requestedBy := TrimJSWhitespace(input.RequestedBy)
	result, err := client.Enqueue(ctx, queue.EnqueueInput{
		Job:           StreamMemorySummaryJob,
		QueueKey:      StreamMemoryQueueKey,
		RequestedBy:   requestedBy,
		ChannelID:     channelID,
		AccountID:     channelID,
		DedupeToken:   dedupeToken,
		DedupeSeconds: seconds,
		Data: map[string]any{
			"reason":        reason,
			"source":        source,
			"sessionID":     sessionID,
			"streamID":      streamID,
			"notBeforeUnix": input.NotBeforeUnix,
		},
	})
	if err != nil {
		return EnqueueJobResult{}, err
	}
	dedupeKey := result.Job.DedupeKey
	if dedupeKey == "" {
		dedupeKey = GetCronJobDedupeKey(dedupeToken)
	}
	return EnqueueJobResult{
		Enqueued:  result.Enqueued,
		Message:   result.Message,
		DedupeKey: dedupeKey,
		Job:       result.Job,
	}, nil
}

// EnqueueMemoryMaintenanceJob mirrors enqueueMemoryMaintenanceJob. now is
// passed explicitly so the default period token uses the worker clock.
func EnqueueMemoryMaintenanceJob(ctx context.Context, client *queue.Client, vars platform.Vars, now time.Time, input EnqueueMemoryMaintenanceJobInput) (EnqueueJobResult, error) {
	channelID := TrimJSWhitespace(input.ChannelID)
	cadence := input.Cadence
	reason := TrimJSWhitespace(input.Reason)
	if reason == "" {
		reason = cadence + "_maintenance"
	}
	if channelID == "" {
		return EnqueueJobResult{Enqueued: false, Message: "Invalid channel ID", DedupeKey: ""}, nil
	}
	periodToken := TrimJSWhitespace(input.PeriodToken)
	if periodToken == "" {
		if cadence == "weekly" {
			periodToken = GetWeeklyMaintenancePeriodToken(now)
		} else {
			periodToken = GetMonthlyMaintenancePeriodToken(now)
		}
	}
	jobName := StreamMemoryMonthlyJob
	if cadence == "weekly" {
		jobName = StreamMemoryWeeklyJob
	}
	dedupeToken := "stream-memory-" + cadence + ":" + channelID + ":" + periodToken
	var seconds int
	var err error
	if cadence == "weekly" {
		seconds, err = weeklyDedupeSeconds(vars)
	} else {
		seconds, err = monthlyDedupeSeconds(vars)
	}
	if err != nil {
		return EnqueueJobResult{}, err
	}
	source := "monthly_maintenance"
	if cadence == "weekly" {
		source = "weekly_maintenance"
	}
	requestedBy := TrimJSWhitespace(input.RequestedBy)
	result, err := client.Enqueue(ctx, queue.EnqueueInput{
		Job:           jobName,
		QueueKey:      StreamMemoryQueueKey,
		RequestedBy:   requestedBy,
		ChannelID:     channelID,
		AccountID:     channelID,
		DedupeToken:   dedupeToken,
		DedupeSeconds: seconds,
		Data: map[string]any{
			"cadence":     cadence,
			"periodToken": periodToken,
			"reason":      reason,
			"source":      source,
		},
	})
	if err != nil {
		return EnqueueJobResult{}, err
	}
	dedupeKey := result.Job.DedupeKey
	if dedupeKey == "" {
		dedupeKey = GetCronJobDedupeKey(dedupeToken)
	}
	return EnqueueJobResult{
		Enqueued:  result.Enqueued,
		Message:   result.Message,
		DedupeKey: dedupeKey,
		Job:       result.Job,
	}, nil
}
