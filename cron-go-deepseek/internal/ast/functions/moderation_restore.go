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
		channelID, userID, moderationNowMs(env), moderationRandomBase36(6))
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

func moderationProcessRestoreJobs(ctx context.Context, env *platform.Env) error {
	client, err := moderationCacheClient(ctx, env, "processRestoreModeratorJobs")
	if err != nil {
		return err
	}
	now := moderationNowMs(env)
	due, err := client.ZRangeByScore(ctx, moderationRemodQueueKey, &redis.ZRangeBy{
		Min: "0",
		Max: strconv.FormatInt(now, 10),
	}).Result()
	if err != nil {
		return err
	}
	if len(due) > 25 {
		due = due[:25]
	}
	for _, jobID := range due {
		removed, err := client.ZRem(ctx, moderationRemodQueueKey, jobID).Result()
		if err != nil {
			return err
		}
		if removed == 0 {
			continue
		}
		dataKey := moderationRemodDataKeyPrefix + jobID
		raw, err := client.Get(ctx, dataKey).Result()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return err
		}
		if raw == "" {
			continue
		}
		var job moderationRestoreJob
		if err := json.Unmarshal([]byte(raw), &job); err != nil {
			if delErr := client.Del(ctx, dataKey).Err(); delErr != nil {
				return delErr
			}
			continue
		}
		modStatus := moderationIsTwitchModeratorByID(ctx, env, job.ChannelID, job.UserID)
		if !modStatus.Error && modStatus.IsModerator {
			if err := client.Del(ctx, dataKey).Err(); err != nil {
				return err
			}
			continue
		}
		addResult := moderationAddModerator(ctx, env, job.ChannelID, job.UserID)
		if addResult.Status == 200 {
			if err := client.Del(ctx, dataKey).Err(); err != nil {
				return err
			}
			continue
		}
		nextAttempts := job.Attempts + 1
		if nextAttempts >= 5 {
			moderationLog(ctx, env, platform.LogLevelError, "processRestoreModeratorJobs", "Failed to restore moderator after retries", map[string]any{
				"channelID": job.ChannelID,
				"userID":    job.UserID,
				"userLogin": job.UserLogin,
				"attempts":  nextAttempts,
				"message":   addResult.Message,
				"status":    addResult.Status,
			}, platform.LogDestinationConsole, job.ChannelID)
			if err := client.Del(ctx, dataKey).Err(); err != nil {
				return err
			}
			continue
		}
		retryAt := moderationNowMs(env) + 30000
		job.Attempts = nextAttempts
		job.ExecuteAt = retryAt
		encoded, err := moderationMarshalJSON(job)
		if err != nil {
			return err
		}
		if err := client.Set(ctx, dataKey, string(encoded), time.Duration(moderationRemodTTLSeconds)*time.Second).Err(); err != nil {
			return err
		}
		if err := moderationRedisZAdd(client, ctx, moderationRemodQueueKey, float64(retryAt), jobID); err != nil {
			return err
		}
	}
	return nil
}

// ProcessModerationRestoreJobs runs one bounded baseline restore-moderator
// pass (up to 25 due jobs) against the shared cache queue. The baseline bot
// starts a 2s loop at registration; the cron candidate keeps registration
// side-effect free and exposes this pass for the owner of the worker loop.
func ProcessModerationRestoreJobs(ctx context.Context, env *platform.Env) error {
	if err := moderationProcessRestoreJobs(ctx, env); err != nil {
		moderationLog(ctx, env, platform.LogLevelError, "processRestoreModeratorJobs", "Error processing moderator restore jobs", map[string]any{
			"error": err.Error(),
		}, platform.LogDestinationConsole, "")
		return err
	}
	return nil
}
