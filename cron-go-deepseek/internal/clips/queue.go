package clips

import (
	"context"
	"math"
	"strings"

	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

// EnqueueClipRecommendationInput mirrors EnqueueClipRecommendationJobInput.
type EnqueueClipRecommendationInput struct {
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

// EnqueueClipRecommendationResult mirrors EnqueueClipRecommendationJobResult.
type EnqueueClipRecommendationResult struct {
	Enqueued  bool
	Message   string
	DedupeKey string
	Job       queue.Job
}

func varsOrOS(vars platform.Vars) platform.Vars {
	if vars != nil {
		return vars
	}
	return platform.OSVars{}
}

// clipDedupeSeconds mirrors the TS DEFAULT_DEDUPE_SECONDS clamp. An invalid
// value becomes 0 so the shared queue's default applies, matching enqueueCronJob.
func clipDedupeSeconds(vars platform.Vars) int {
	raw := varsOrOS(vars).Get("CLIP_RECOMMENDATIONS_DEDUPE_SECONDS")
	if raw == "" {
		raw = "21600"
	}
	number := JSNumber(raw)
	if !finite(number) {
		return 0
	}
	if number < 60 {
		number = 60
	}
	if number > float64(math.MaxInt32) {
		number = float64(math.MaxInt32)
	}
	return int(math.Trunc(number))
}

// GetClipRecommendationDedupeKey mirrors getClipRecommendationDedupeKey.
func GetClipRecommendationDedupeKey(channelID, sessionID, vodID string) string {
	values := []string{"clip-recommendation-analysis", strings.TrimSpace(channelID), strings.TrimSpace(sessionID), strings.TrimSpace(vodID)}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			parts = append(parts, value)
		}
	}
	return queue.CronJobDedupeKey(strings.Join(parts, ":"))
}

// EnqueueClipRecommendationJob ports enqueueClipRecommendationJob over the
// shared durable queue client.
func EnqueueClipRecommendationJob(
	ctx context.Context,
	client *queue.Client,
	vars platform.Vars,
	input EnqueueClipRecommendationInput,
) (EnqueueClipRecommendationResult, error) {
	channelID := strings.TrimSpace(input.ChannelID)
	vodURL := strings.TrimSpace(input.VodURL)
	sessionID := strings.TrimSpace(input.SessionID)
	streamID := strings.TrimSpace(input.StreamID)
	vodID := strings.TrimSpace(input.VodID)

	if channelID == "" {
		return EnqueueClipRecommendationResult{Enqueued: false, Message: "Invalid channel ID", DedupeKey: ""}, nil
	}
	if vodURL == "" {
		return EnqueueClipRecommendationResult{Enqueued: false, Message: "Missing VOD URL", DedupeKey: ""}, nil
	}

	vodOrStream := vodID
	if vodOrStream == "" {
		vodOrStream = streamID
	}
	if vodOrStream == "" {
		vodOrStream = vodURL
	}
	dedupeParts := []string{"clip-recommendation-analysis", channelID, sessionID, vodOrStream}
	dedupeToken := strings.Join(dedupeParts, ":")
	data := map[string]any{
		"channel":            strings.TrimSpace(input.Channel),
		"sessionID":          sessionID,
		"streamID":           streamID,
		"vodID":              vodID,
		"vodUrl":             vodURL,
		"source":             input.Source,
		"vodDurationMinutes": JSOrNumber(input.VodDurationMinutes, 0),
		"notBeforeUnix":      JSOrNumber(input.NotBeforeUnix, 0),
	}
	enqueueResult, err := client.Enqueue(ctx, queue.EnqueueInput{
		Job:           ClipRecommendationAnalysisJob,
		QueueKey:      ClipRecommendationsQueueKey,
		RequestedBy:   strings.TrimSpace(input.RequestedBy),
		ChannelID:     channelID,
		AccountID:     channelID,
		DedupeToken:   dedupeToken,
		DedupeSeconds: clipDedupeSeconds(vars),
		Data:          data,
	})
	if err != nil {
		return EnqueueClipRecommendationResult{}, err
	}
	dedupeKey := enqueueResult.Job.DedupeKey
	if dedupeKey == "" {
		dedupeKey = queue.CronJobDedupeKey(dedupeToken)
	}
	return EnqueueClipRecommendationResult{
		Enqueued:  enqueueResult.Enqueued,
		Message:   enqueueResult.Message,
		DedupeKey: dedupeKey,
		Job:       enqueueResult.Job,
	}, nil
}
