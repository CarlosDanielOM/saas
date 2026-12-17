package clips

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/queue"
)

func TestReconcileRecommendationsEnqueuesAndRotatesDeadlines(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	interval := 15 * time.Minute
	due := now.Add(-time.Minute)
	snapshots := []RecommendationSnapshot{
		{
			ID: "rec-1", QueueJobID: " original-queue-job ", ChannelID: "channel-123", Channel: "example-channel",
			SessionID: "accepted-session-123", StreamID: "stream-123", VodID: "123", VodURL: "https://www.twitch.tv/videos/123",
			VodDurationMinutes: 90, Source: "stream_offline", Status: "completed", BillingStatus: "pending",
			NotificationStatus: "pending", BillingNextRetryAt: &due,
		},
		{
			ID: "rec-2", QueueJobID: "failed-job", ChannelID: "channel-2", Channel: "two",
			VodURL: "url", VodDurationMinutes: 10, Source: "manual", Status: "failed", BillingStatus: "pending",
			NotificationStatus: "not_required",
		},
		{
			ID: "rec-3", QueueJobID: "charged-job", ChannelID: "channel-3", Status: "completed",
			BillingStatus: "charged", NotificationStatus: "failed",
		},
		{ID: "rec-4", QueueJobID: "   ", ChannelID: "skip"},
	}
	var capturedNow time.Time
	var capturedLimit int64
	var enqueues []queue.EnqueueInput
	updates := 0
	var capturedExpected []*time.Time
	var capturedFields []string
	enqueueCalls := 0
	expectedInterval := interval
	deps := ReconcileDeps{
		Now: func() time.Time { return now },
		FindDue: func(ctx context.Context, at time.Time, limit int64) ([]RecommendationSnapshot, error) {
			capturedNow = at
			capturedLimit = limit
			return snapshots, nil
		},
		Enqueue: func(ctx context.Context, input queue.EnqueueInput) (queue.EnqueueResult, error) {
			enqueueCalls++
			enqueues = append(enqueues, input)
			return queue.EnqueueResult{Enqueued: true, Message: "x", Job: queue.Job{ID: "new-job"}}, nil
		},
		UpdateRetryDeadline: func(ctx context.Context, id, status, billingStatus, retryField string, expected *time.Time, next time.Time) error {
			updates++
			capturedExpected = append(capturedExpected, CloneTime(expected))
			capturedFields = append(capturedFields, retryField)
			if !next.Equal(now.Add(expectedInterval)) {
				t.Fatalf("next = %s", next)
			}
			return nil
		},
	}
	enqueued, err := ReconcileClipRecommendations(context.Background(), deps, ReconcileOptions{ShouldContinue: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	if enqueued != 3 || enqueueCalls != 3 || updates != 3 {
		t.Fatalf("enqueued=%d calls=%d updates=%d", enqueued, enqueueCalls, updates)
	}
	if !capturedNow.Equal(now) || capturedLimit != 25 {
		t.Fatalf("find args now=%s limit=%d", capturedNow, capturedLimit)
	}
	first := enqueues[0]
	if first.Job != ClipRecommendationAnalysisJob || first.RequestedBy != "clip-recommendation-reconciliation" ||
		first.ChannelID != "channel-123" || first.QueueKey != ClipRecommendationsQueueKey ||
		first.DedupeToken != "clip-recommendation-recovery:original-queue-job" || first.DedupeSeconds != 3600 {
		t.Fatalf("first enqueue = %#v", first)
	}
	if first.Data["recommendationQueueJobID"] != "original-queue-job" || first.Data["recoveryMode"] != "completion" ||
		first.Data["channelID"] != "channel-123" || first.Data["channel"] != "example-channel" ||
		first.Data["sessionID"] != "accepted-session-123" || first.Data["streamID"] != "stream-123" ||
		first.Data["vodID"] != "123" || first.Data["vodUrl"] != "https://www.twitch.tv/videos/123" ||
		first.Data["vodDurationMinutes"] != 90.0 || first.Data["source"] != "recovery" || first.Data["originalSource"] != "stream_offline" {
		t.Fatalf("first data = %#v", first.Data)
	}
	if enqueues[1].Data["recoveryMode"] != "cleanup" || enqueues[1].Data["originalSource"] != "manual" ||
		enqueues[1].DedupeToken != "clip-recommendation-recovery:failed-job" {
		t.Fatalf("cleanup enqueue = %#v", enqueues[1])
	}
	if enqueues[2].Data["recoveryMode"] != "completion" || enqueues[2].Data["source"] != "recovery" {
		t.Fatalf("charged enqueue = %#v", enqueues[2])
	}
	if capturedFields[0] != "billingNextRetryAt" || capturedFields[1] != "previewCleanupNextRetryAt" || capturedFields[2] != "notificationNextRetryAt" {
		t.Fatalf("retry fields = %#v", capturedFields)
	}
	if capturedExpected[0] == nil || !capturedExpected[0].Equal(due) || capturedExpected[1] != nil || capturedExpected[2] != nil {
		t.Fatalf("expected deadlines = %#v", capturedExpected)
	}
	// 30 minute interval increases recovery dedupe window to 7200 seconds.
	enqueues = nil
	expectedInterval = 30 * time.Minute
	if _, err := ReconcileClipRecommendations(context.Background(), deps, ReconcileOptions{Interval: 30 * time.Minute, BatchSize: 501}); err != nil {
		t.Fatal(err)
	}
	if capturedLimit != 500 || enqueues[0].DedupeSeconds != 7200 {
		t.Fatalf("second limit=%d dedupe=%d", capturedLimit, enqueues[0].DedupeSeconds)
	}
}

func TestReconcileRecommendationsDeduplicatedEnqueueStillRotatesWithoutCounting(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	due := now.Add(-time.Minute)
	recommendations := []RecommendationSnapshot{
		{ID: "rec-1", QueueJobID: "job-1", ChannelID: "channel-1", Status: "completed", BillingStatus: "pending", BillingNextRetryAt: &due},
		{ID: "rec-2", QueueJobID: "job-2", ChannelID: "channel-2", Status: "failed", BillingStatus: "pending", PreviewCleanupNextRetryAt: &due},
	}
	enqueueCalls := 0
	updates := make([]string, 0, len(recommendations))
	deps := ReconcileDeps{
		Now: func() time.Time { return now },
		FindDue: func(ctx context.Context, at time.Time, limit int64) ([]RecommendationSnapshot, error) {
			return recommendations, nil
		},
		Enqueue: func(ctx context.Context, input queue.EnqueueInput) (queue.EnqueueResult, error) {
			enqueueCalls++
			// A retry that hits the shared queue dedupe must not count or clone work.
			return queue.EnqueueResult{Enqueued: false, Message: "Cron job already queued recently", Job: queue.Job{ID: "existing"}}, nil
		},
		UpdateRetryDeadline: func(ctx context.Context, id, status, billingStatus, retryField string, expected *time.Time, next time.Time) error {
			updates = append(updates, retryField)
			if expected == nil || !expected.Equal(due) || !next.Equal(now.Add(15*time.Minute)) {
				t.Fatalf("deadline update id=%s field=%s expected=%v next=%s", id, retryField, expected, next)
			}
			return nil
		},
	}
	enqueued, err := ReconcileClipRecommendations(context.Background(), deps, ReconcileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if enqueued != 0 || enqueueCalls != 2 || len(updates) != 2 {
		t.Fatalf("enqueued=%d calls=%d updates=%#v", enqueued, enqueueCalls, updates)
	}
	if updates[0] != "billingNextRetryAt" || updates[1] != "previewCleanupNextRetryAt" {
		t.Fatalf("retry fields = %#v", updates)
	}
}

func TestReconcileRecommendationsStopsAndPropagatesErrors(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	calls := 0
	deps := ReconcileDeps{
		Now: func() time.Time { return now },
		FindDue: func(ctx context.Context, at time.Time, limit int64) ([]RecommendationSnapshot, error) {
			return []RecommendationSnapshot{{ID: "1", QueueJobID: "q", ChannelID: "c", Status: "completed"}}, nil
		},
		Enqueue: func(ctx context.Context, input queue.EnqueueInput) (queue.EnqueueResult, error) {
			calls++
			return queue.EnqueueResult{Enqueued: true}, nil
		},
		UpdateRetryDeadline: func(ctx context.Context, id, status, billingStatus, retryField string, expected *time.Time, next time.Time) error {
			t.Fatal("must not update when stopped")
			return nil
		},
	}
	if n, err := ReconcileClipRecommendations(context.Background(), deps, ReconcileOptions{ShouldContinue: func() bool { return false }}); err != nil || n != 0 || calls != 0 {
		t.Fatalf("stopped n=%d err=%v calls=%d", n, err, calls)
	}
	failure := errors.New("Injected enqueue failure")
	deps.Enqueue = func(ctx context.Context, input queue.EnqueueInput) (queue.EnqueueResult, error) {
		return queue.EnqueueResult{}, failure
	}
	deps.UpdateRetryDeadline = func(ctx context.Context, id, status, billingStatus, retryField string, expected *time.Time, next time.Time) error {
		t.Fatal("must not update after enqueue error")
		return nil
	}
	if n, err := ReconcileClipRecommendations(context.Background(), deps, ReconcileOptions{}); !errors.Is(err, failure) || n != 0 {
		t.Fatalf("enqueue error n=%d err=%v", n, err)
	}
	for input, want := range map[int]int{-10: 1, 0: 1, 1: 1, 37: 37, 500: 500, 501: 500} {
		if got := ClampReconcileBatch(input); got != want {
			t.Fatalf("clamp(%d)=%d want %d", input, got, want)
		}
	}
}
