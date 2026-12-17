package clips

import (
	"context"
	"math"
	"strings"
	"time"

	"dimacron/internal/queue"
)

// RecommendationSnapshot is the projected subset used by reconciliation.
type RecommendationSnapshot struct {
	ID                        string
	QueueJobID                string
	ChannelID                 string
	Channel                   string
	SessionID                 string
	StreamID                  string
	VodID                     string
	VodURL                    string
	VodDurationMinutes        float64
	Source                    string
	Status                    string
	BillingStatus             string
	NotificationStatus        string
	BillingNextRetryAt        *time.Time
	NotificationNextRetryAt   *time.Time
	PreviewCleanupNextRetryAt *time.Time
}

// ReconcileDeps are the injected store, queue and clock dependencies.
type ReconcileDeps struct {
	Now                 func() time.Time
	FindDue             func(ctx context.Context, now time.Time, limit int64) ([]RecommendationSnapshot, error)
	UpdateRetryDeadline func(ctx context.Context, id, status, billingStatus, retryField string, expected *time.Time, next time.Time) error
	Enqueue             func(ctx context.Context, input queue.EnqueueInput) (queue.EnqueueResult, error)
}

// ReconcileOptions mirrors reconcileClipRecommendations options.
type ReconcileOptions struct {
	BatchSize      int
	Interval       time.Duration
	ShouldContinue func() bool
}

// ClampReconcileBatch applies the TS Math.max(1, Math.min(500, batchSize)).
func ClampReconcileBatch(batchSize int) int {
	if batchSize < 1 {
		return 1
	}
	if batchSize > 500 {
		return 500
	}
	return batchSize
}

// ReconcileClipRecommendations ports reconcileClipRecommendations.
func ReconcileClipRecommendations(ctx context.Context, deps ReconcileDeps, options ReconcileOptions) (int, error) {
	ctx = ensureContext(ctx)
	if options.BatchSize == 0 {
		options.BatchSize = 25
	}
	if options.Interval == 0 {
		options.Interval = 15 * time.Minute
	}
	shouldContinue := options.ShouldContinue
	if shouldContinue == nil {
		shouldContinue = func() bool { return true }
	}
	now := time.Now()
	if deps.Now != nil {
		now = deps.Now()
	}
	limit := int64(ClampReconcileBatch(options.BatchSize))
	if deps.FindDue == nil {
		return 0, errReconcileNotConfigured
	}
	recommendations, err := deps.FindDue(ctx, now, limit)
	if err != nil {
		return 0, err
	}
	dedupeSeconds := int(math.Max(3600, math.Ceil(float64(options.Interval.Milliseconds())*4/1000)))
	enqueued := 0
	for _, recommendation := range recommendations {
		if !shouldContinue() {
			break
		}
		originalQueueJobID := strings.TrimSpace(recommendation.QueueJobID)
		if originalQueueJobID == "" {
			continue
		}
		cleanup := recommendation.Status == "failed"
		recoveryMode := "completion"
		if cleanup {
			recoveryMode = "cleanup"
		}
		if deps.Enqueue == nil {
			return enqueued, errReconcileNotConfigured
		}
		result, err := deps.Enqueue(ctx, queue.EnqueueInput{
			Job:           ClipRecommendationAnalysisJob,
			RequestedBy:   "clip-recommendation-reconciliation",
			ChannelID:     recommendation.ChannelID,
			QueueKey:      ClipRecommendationsQueueKey,
			DedupeToken:   "clip-recommendation-recovery:" + originalQueueJobID,
			DedupeSeconds: dedupeSeconds,
			Data: map[string]any{
				"recommendationQueueJobID": originalQueueJobID,
				"recoveryMode":             recoveryMode,
				"channelID":                recommendation.ChannelID,
				"channel":                  recommendation.Channel,
				"sessionID":                recommendation.SessionID,
				"streamID":                 recommendation.StreamID,
				"vodID":                    recommendation.VodID,
				"vodUrl":                   recommendation.VodURL,
				"vodDurationMinutes":       recommendation.VodDurationMinutes,
				"source":                   "recovery",
				"originalSource":           recommendation.Source,
			},
		})
		if err != nil {
			return enqueued, err
		}
		if result.Enqueued {
			enqueued++
		}
		retryField := "billingNextRetryAt"
		var expected *time.Time
		if cleanup {
			retryField = "previewCleanupNextRetryAt"
			expected = CloneTime(recommendation.PreviewCleanupNextRetryAt)
		} else if recommendation.BillingStatus == "charged" {
			retryField = "notificationNextRetryAt"
			expected = CloneTime(recommendation.NotificationNextRetryAt)
		} else {
			expected = CloneTime(recommendation.BillingNextRetryAt)
		}
		if deps.UpdateRetryDeadline == nil {
			return enqueued, errReconcileNotConfigured
		}
		if err := deps.UpdateRetryDeadline(ctx, recommendation.ID, recommendation.Status,
			recommendation.BillingStatus, retryField, expected, now.Add(options.Interval)); err != nil {
			return enqueued, err
		}
	}
	return enqueued, nil
}

var errReconcileNotConfigured = &reconcileNotConfiguredError{}

type reconcileNotConfiguredError struct{}

func (e *reconcileNotConfiguredError) Error() string {
	return "clip reconciliation dependency is not configured"
}
