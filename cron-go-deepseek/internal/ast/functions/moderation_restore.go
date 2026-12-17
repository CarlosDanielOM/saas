package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

type moderationRestoreJob struct {
	JobID     string `json:"jobId"`
	ChannelID string `json:"channelID"`
	UserID    string `json:"userID"`
	UserLogin string `json:"userLogin"`
	Attempts  int    `json:"attempts"`
	ExecuteAt int64  `json:"executeAt"`
}

func moderationCreateRestoreJobID(env *platform.Env, channelID, userID string) string {
	return fmt.Sprintf("%s:%s:%d:%s",
		channelID, userID, platform.Now(env).UnixMilli(), moderationRandomBase36(6))
}

func moderationScheduleRestoreModerator(ctx context.Context, env *platform.Env, channelID, userID, userLogin string, executeAt int64) bool {
	client, err := moderationCacheClient(ctx, env, "scheduleRestoreModerator")
	if err != nil {
		moderationLog(ctx, env, platform.LogLevelError, "scheduleRestoreModerator", "Error scheduling moderator restore job", map[string]any{
			"channelID": channelID,
			"userID":    userID,
			"userLogin": userLogin,
			"executeAt": executeAt,
			"error":     err.Error(),
		}, platform.LogDestinationConsole, channelID)
		return false
	}
	jobID := moderationCreateRestoreJobID(env, channelID, userID)
	dataKey := moderationRemodDataKeyPrefix + jobID
	payload := moderationRestoreJob{
		JobID:     jobID,
		ChannelID: channelID,
		UserID:    userID,
		UserLogin: userLogin,
		Attempts:  0,
		ExecuteAt: executeAt,
	}
	encoded, err := moderationMarshalJSON(payload)
	if err != nil {
		moderationLog(ctx, env, platform.LogLevelError, "scheduleRestoreModerator", "Error scheduling moderator restore job", map[string]any{
			"channelID": channelID,
			"userID":    userID,
			"userLogin": userLogin,
			"executeAt": executeAt,
			"error":     err.Error(),
		}, platform.LogDestinationConsole, channelID)
		return false
	}
	ttl := time.Duration(moderationRemodTTLSeconds) * time.Second
	if err := client.Set(ctx, dataKey, string(encoded), ttl).Err(); err != nil {
		moderationLog(ctx, env, platform.LogLevelError, "scheduleRestoreModerator", "Error scheduling moderator restore job", map[string]any{
			"channelID": channelID,
			"userID":    userID,
			"userLogin": userLogin,
			"executeAt": executeAt,
			"error":     err.Error(),
		}, platform.LogDestinationConsole, channelID)
		return false
	}
	if err := moderationRedisZAdd(client, ctx, moderationRemodQueueKey, float64(executeAt), jobID); err != nil {
		moderationLog(ctx, env, platform.LogLevelError, "scheduleRestoreModerator", "Error scheduling moderator restore job", map[string]any{
			"channelID": channelID,
			"userID":    userID,
			"userLogin": userLogin,
			"executeAt": executeAt,
			"error":     err.Error(),
		}, platform.LogDestinationConsole, channelID)
		return false
	}
	return true
}

const (
	moderationRestoreBatchLimit     = 25
	moderationRestoreMaxAttempts    = 5
	moderationRestoreRetryDelayMs   = int64(30000)
	moderationRestoreRequeueTimeout = 5 * time.Second
)

// moderationRequeueRestoreJob puts a claimed queue member back even when the
// caller context was canceled while it was being processed, preserving their
// retry payload and original due time.
func moderationRequeueRestoreJob(ctx context.Context, client redis.UniversalClient, jobID string, score float64) error {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	requeueCtx, cancel := context.WithTimeout(base, moderationRestoreRequeueTimeout)
	defer cancel()
	return moderationRedisZAdd(client, requeueCtx, moderationRemodQueueKey, score, jobID)
}

// moderationProcessClaimedRestoreJob processes one job whose queue member was
// atomically claimed with ZREM. If anything fails before the job reaches a
// terminal outcome or is durably rescheduled, the deferred requeue restores
// the member so retries are never lost on cache, provider or shutdown errors.
func moderationProcessClaimedRestoreJob(ctx context.Context, env *platform.Env, client redis.UniversalClient, jobID string, now int64) (err error) {
	dataKey := moderationRemodDataKeyPrefix + jobID
	raw, getErr := client.Get(ctx, dataKey).Result()
	if errors.Is(getErr, redis.Nil) {
		return nil
	}
	if getErr != nil {
		if requeueErr := moderationRequeueRestoreJob(ctx, client, jobID, float64(now)); requeueErr != nil {
			return fmt.Errorf("%w; requeue restore job: %v", getErr, requeueErr)
		}
		return getErr
	}
	if raw == "" {
		return nil
	}
	var job moderationRestoreJob
	if unmarshalErr := json.Unmarshal([]byte(raw), &job); unmarshalErr != nil {
		if delErr := client.Del(ctx, dataKey).Err(); delErr != nil {
			if requeueErr := moderationRequeueRestoreJob(ctx, client, jobID, float64(now)); requeueErr != nil {
				return fmt.Errorf("%w; requeue restore job: %v", delErr, requeueErr)
			}
			return delErr
		}
		return nil
	}
	// A stale due snapshot can claim a member that another pass already
	// rescheduled for the future. Restore its future score instead of running
	// the retry early.
	if job.ExecuteAt > now {
		if addErr := moderationRedisZAdd(client, ctx, moderationRemodQueueKey, float64(job.ExecuteAt), jobID); addErr != nil {
			if requeueErr := moderationRequeueRestoreJob(ctx, client, jobID, float64(job.ExecuteAt)); requeueErr != nil {
				return fmt.Errorf("%w; requeue restore job: %v", addErr, requeueErr)
			}
			return addErr
		}
		return nil
	}

	claimed := true
	requeueScore := float64(job.ExecuteAt)
	defer func() {
		if !claimed {
			return
		}
		if requeueErr := moderationRequeueRestoreJob(ctx, client, jobID, requeueScore); requeueErr != nil {
			if err == nil {
				err = requeueErr
			} else {
				err = fmt.Errorf("%w; requeue restore job: %v", err, requeueErr)
			}
		}
	}()

	modStatus := moderationIsTwitchModeratorByID(ctx, env, job.ChannelID, job.UserID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if !modStatus.Error && modStatus.IsModerator {
		if delErr := client.Del(ctx, dataKey).Err(); delErr != nil {
			return delErr
		}
		claimed = false
		return nil
	}
	addResult := moderationAddModerator(ctx, env, job.ChannelID, job.UserID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if addResult.Status == 200 {
		if delErr := client.Del(ctx, dataKey).Err(); delErr != nil {
			return delErr
		}
		claimed = false
		return nil
	}
	nextAttempts := job.Attempts + 1
	if nextAttempts >= moderationRestoreMaxAttempts {
		moderationLog(ctx, env, platform.LogLevelError, "processRestoreModeratorJobs", "Failed to restore moderator after retries", map[string]any{
			"channelID": job.ChannelID,
			"userID":    job.UserID,
			"userLogin": job.UserLogin,
			"attempts":  nextAttempts,
			"message":   addResult.Message,
			"status":    addResult.Status,
		}, platform.LogDestinationConsole, job.ChannelID)
		if delErr := client.Del(ctx, dataKey).Err(); delErr != nil {
			return delErr
		}
		claimed = false
		return nil
	}
	retryAt := platform.Now(env).UnixMilli() + moderationRestoreRetryDelayMs
	job.Attempts = nextAttempts
	job.ExecuteAt = retryAt
	encoded, marshalErr := moderationMarshalJSON(job)
	if marshalErr != nil {
		return marshalErr
	}
	if setErr := client.Set(ctx, dataKey, string(encoded), time.Duration(moderationRemodTTLSeconds)*time.Second).Err(); setErr != nil {
		return setErr
	}
	// From here the stored job already carries its retry schedule; a failed
	// queue add is requeued at retryAt by the deferred claim restore.
	requeueScore = float64(retryAt)
	if addErr := moderationRedisZAdd(client, ctx, moderationRemodQueueKey, requeueScore, jobID); addErr != nil {
		return addErr
	}
	claimed = false
	return nil
}

func moderationProcessRestoreJobs(ctx context.Context, env *platform.Env) error {
	client, err := moderationCacheClient(ctx, env, "processRestoreModeratorJobs")
	if err != nil {
		return err
	}
	now := platform.Now(env).UnixMilli()
	due, err := client.ZRangeByScore(ctx, moderationRemodQueueKey, &redis.ZRangeBy{
		Min: "0",
		Max: strconv.FormatInt(now, 10),
	}).Result()
	if err != nil {
		return err
	}
	if len(due) > moderationRestoreBatchLimit {
		due = due[:moderationRestoreBatchLimit]
	}
	for _, jobID := range due {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		removed, err := client.ZRem(ctx, moderationRemodQueueKey, jobID).Result()
		if err != nil {
			return err
		}
		if removed == 0 {
			continue
		}
		if err := moderationProcessClaimedRestoreJob(ctx, env, client, jobID, now); err != nil {
			return err
		}
	}
	return nil
}

// ProcessModerationRestoreJobs runs one bounded baseline restore-moderator
// pass (up to 25 due jobs) against the shared cache queue. Registration stays
// side-effect free; ActivateModerationRestore lazily starts the single 2s loop
// after an eligible special-parser render.
func ProcessModerationRestoreJobs(ctx context.Context, env *platform.Env) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := moderationProcessRestoreJobs(ctx, env); err != nil {
		if ctx.Err() == nil {
			moderationLog(ctx, env, platform.LogLevelError, "processRestoreModeratorJobs", "Error processing moderator restore jobs", map[string]any{
				"error": err.Error(),
			}, platform.LogDestinationConsole, "")
		}
		return err
	}
	return nil
}
