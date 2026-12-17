package functions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func queueRestores(t *testing.T, fb *moderationFakeBackend, count int) {
	t.Helper()
	for i := range count {
		id := fmt.Sprintf("%02d", i)
		if err := fb.ScheduleRestoreModerator(t.Context(), moderationRestoreJob{JobID: id, ChannelID: "42", UserID: id, ExecuteAt: 1}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestorePassBoundAndStopBetweenClaims(t *testing.T) {
	fb := newModerationFakeBackend()
	queueRestores(t, fb, 27)
	w := newModerationRestoreWorkerWithBackend(fb)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fb.onAddMod = func(string) { cancel() }
	if err := w.ProcessDue(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !slices.Equal(fb.effects, []string{"mod:00"}) || len(fb.queue) != 26 || len(fb.jobs) != 26 {
		t.Fatal("shutdown lost unprocessed jobs", fb.effects, len(fb.queue), len(fb.jobs))
	}
	fb.onAddMod = nil
	if err := w.ProcessDue(t.Context()); err != nil || len(fb.queue) != 1 || fb.queue["26"] != 1 || len(fb.effects) != 26 {
		t.Fatal("pass exceeded 25 jobs or lost queued work", err, fb.queue, fb.effects)
	}
}

type competingRestore struct {
	*moderationFakeBackend
	other *ModerationRestoreWorker
}

func (b competingRestore) DueRestoreJobs(ctx context.Context, now int64, limit int) ([]string, error) {
	ids, err := b.moderationFakeBackend.DueRestoreJobs(ctx, now, limit)
	if err != nil {
		return nil, err
	}
	// Both consumers saw the same ID. The other one wins ZREM, attempts
	// the action and reschedules it before this one resumes.
	return ids, b.other.ProcessDue(ctx)
}

func TestRestoreConcurrentConsumersRespectRetryScore(t *testing.T) {
	fb := newModerationFakeBackend()
	queueRestores(t, fb, 1)
	fb.addModRes = moderationOpResult{Error: true, Status: 503}
	w := newModerationRestoreWorkerWithBackend(competingRestore{fb, newModerationRestoreWorkerWithBackend(fb)})
	if err := w.ProcessDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fb.effects, []string{"mod:00"}) || fb.queue["00"] != fb.now.Add(30*time.Second).UnixMilli() {
		t.Fatal("stale claim repeated a moderator grant or consumed its retry", fb.effects, fb.queue)
	}
}
