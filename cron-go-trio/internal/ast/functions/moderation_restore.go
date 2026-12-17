package functions

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
)

// ModerationRestoreWorker drains the same ban.mod queue as the bot. Commands
// starts one worker per Env on first special rendering, never at registration.
type ModerationRestoreWorker struct {
	backend moderationBackend
	running atomic.Bool
	started atomic.Bool
	done    chan struct{}
}

func NewModerationRestoreWorker(d Deps) *ModerationRestoreWorker {
	return newModerationRestoreWorkerWithBackend(newModerationLiveBackend(d))
}

func newModerationRestoreWorkerWithBackend(b moderationBackend) *ModerationRestoreWorker {
	return &ModerationRestoreWorker{backend: b, done: make(chan struct{})}
}

// ProcessDue snapshots at most 25 IDs. Like moderation.functions.ts, claim
// just before handling each item so a failed pass leaves the rest available.
func (w *ModerationRestoreWorker) ProcessDue(ctx context.Context) error {
	if !w.running.CompareAndSwap(false, true) {
		return nil
	}
	defer w.running.Store(false)
	if err := ctx.Err(); err != nil {
		return err
	}
	now := w.backend.Now().UnixMilli()
	ids, err := w.backend.DueRestoreJobs(ctx, now, moderationRemodBatchSize)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := w.restoreOne(ctx, id, now); err != nil {
			return err
		}
	}
	return nil
}

func (w *ModerationRestoreWorker) restoreOne(stop context.Context, id string, now int64) error {
	// Once ZREM wins, finish this item even as the process stops. Bound the
	// drain below the shortest command shutdown budget (four seconds).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(stop), 30*time.Second)
	defer cancel()
	stopDrain := context.AfterFunc(stop, func() {
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
			cancel()
		}
	})
	defer stopDrain()
	b := w.backend
	claimed, err := b.ClaimRestoreJob(ctx, id, now)
	if err != nil || !claimed {
		return err
	}
	raw, found, err := b.GetRestoreJob(ctx, id)
	if err != nil || !found || raw == "" {
		return err
	}
	var job moderationRestoreJob
	if json.Unmarshal([]byte(raw), &job) != nil || job.JobID != id || job.ChannelID == "" || job.UserID == "" {
		return b.DeleteRestoreJob(ctx, id)
	}
	status := b.IsModeratorByID(ctx, job.ChannelID, job.UserID)
	if !status.Error && status.IsModerator {
		return b.DeleteRestoreJob(ctx, id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result := b.AddModerator(ctx, job.ChannelID, job.UserID)
	if result.Status == http.StatusOK {
		return b.DeleteRestoreJob(ctx, id)
	}
	job.Attempts++
	if job.Attempts >= moderationRemodMaxAttempts {
		b.LogError("Failed to restore moderator after retries", core.Fields{
			"channelID": job.ChannelID, "userID": job.UserID, "attempts": job.Attempts, "status": result.Status,
		})
		return b.DeleteRestoreJob(ctx, id)
	}
	job.ExecuteAt = b.Now().UnixMilli() + moderationRemodRetryDelayMs
	return b.RequeueRestoreJob(ctx, job)
}

// Start runs an immediate pass and then checks every two seconds, skipping
// ticks during a busy pass. Only the owning process cancels ctx.
func (w *ModerationRestoreWorker) Start(ctx context.Context) {
	if ctx.Err() != nil || !w.started.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer close(w.done)
		for ctx.Err() == nil {
			start := w.backend.Now()
			if err := w.ProcessDue(ctx); err != nil && ctx.Err() == nil {
				w.backend.LogError("Error processing moderator restore jobs", nil)
			}
			if ctx.Err() != nil {
				return
			}
			// setInterval drops ticks while processRestoreModeratorJobs is busy.
			elapsed := max(w.backend.Now().Sub(start), 0)
			delay := moderationRemodTickInterval - elapsed%moderationRemodTickInterval
			select {
			case <-ctx.Done():
				return
			case <-w.backend.After(delay):
			}
		}
	}()
}

// WaitContext waits for shutdown without extending the caller's deadline.
func (w *ModerationRestoreWorker) WaitContext(ctx context.Context) error {
	if !w.started.Load() {
		return nil
	}
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *ModerationRestoreWorker) Wait() {
	_ = w.WaitContext(context.Background())
}
