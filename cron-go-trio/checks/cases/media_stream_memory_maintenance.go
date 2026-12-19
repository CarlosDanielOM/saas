package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// mediaMemoryMaintenanceSkip verifies against disposable MongoDB, Redis and the
// real stream-memory worker binary that scheduled weekly/monthly maintenance
// completes as skipped when no closed stream session exists (no session or only
// an open session), while stream_offline and explicit session targets still fail.
func mediaMemoryMaintenanceSkip(ctx context.Context, s *lab.Suite) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.Reset(ctx); err != nil {
		return err
	}
	const queue = "cron:stream-memory:queue"
	const processing = "cron:stream-memory:processing"
	const dead = "cron:stream-memory:dead-letter"
	const metricsKey = "metrics:bot:stream_memory:job:cumulative"

	if _, err := s.DB.Collection("users").InsertMany(ctx, []any{
		bson.M{"plan_tier": "free", "accounts": bson.A{bson.M{"type": "twitch", "id": "7921", "name": "idle_weekly", "actived": true}}},
		bson.M{"plan_tier": "free", "accounts": bson.A{bson.M{"type": "twitch", "id": "7922", "name": "live_monthly", "actived": true}}},
		bson.M{"plan_tier": "free", "accounts": bson.A{bson.M{"type": "twitch", "id": "7923", "name": "explicit_target", "actived": true}}},
	}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("streamsessions").InsertOne(ctx, bson.M{
		"channelID": "7922", "channel": "live_monthly", "stream_id": "live-stream-1",
		"status": "live", "started_at": time.Now().UTC().Add(-time.Hour), "ended_at": nil,
	}); err != nil {
		return err
	}

	const weeklyNoSession = `{"id":"weekly-no-session","job":"memory-maintenance-weekly","channelID":"7921","requestedAt":"2026-01-01T00:00:00Z","requestedBy":"stream_memory_worker_scheduler","data":{"cadence":"weekly","periodToken":"2026-W01","reason":"weekly_scheduled","source":"weekly_maintenance"}}`
	const monthlyOpenOnly = `{"id":"monthly-open-only","job":"memory-maintenance-monthly","channelID":"7922","requestedAt":"2026-01-01T00:00:00Z","requestedBy":"stream_memory_worker_scheduler","data":{"cadence":"monthly","periodToken":"2026-01","reason":"monthly_scheduled","source":"monthly_maintenance"}}`
	const offlineNoSession = `{"id":"offline-no-session","job":"stream-memory-summary","channelID":"7923","requestedAt":"2026-01-01T00:00:00Z","data":{"source":"stream_offline"}}`
	missingSessionID := bson.NewObjectID().Hex()
	weeklyExplicitMissing := fmt.Sprintf(`{"id":"weekly-explicit-missing","job":"memory-maintenance-weekly","channelID":"7923","requestedAt":"2026-01-01T00:00:00Z","data":{"cadence":"weekly","periodToken":"2026-W01","reason":"weekly_scheduled","source":"weekly_maintenance","sessionID":%q}}`, missingSessionID)

	if err := s.Redis.RPush(ctx, queue, weeklyNoSession, monthlyOpenOnly, offlineNoSession, weeklyExplicitMissing).Err(); err != nil {
		return err
	}

	vars := map[string]string{
		"SECRET_KEY":                                "fixture",
		"STREAM_MEMORY_RUN_ON_START":                "false",
		"STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS": "1",
		"STREAM_MEMORY_JOB_MAX_ATTEMPTS":            "1",
		"STREAM_MEMORY_REQUEUE_DELAY_MS":            "60000",
	}
	if err := s.RunUntil(ctx, vars, func(ctx context.Context) (bool, error) {
		n, err := s.Redis.Exists(ctx, queue, processing).Result()
		if err != nil || n != 0 {
			return false, err
		}
		metrics, err := s.Redis.HGetAll(ctx, metricsKey).Result()
		if err != nil {
			return false, err
		}
		return metrics["requests"] == "4", nil
	}); err != nil {
		return err
	}

	if n, err := s.Redis.Exists(ctx, queue, processing, "worker:stream-memory:lock").Result(); err != nil || n != 0 {
		return errors.New("undrained memory transport or leaked worker lock")
	}
	for _, id := range []string{"weekly-no-session", "monthly-open-only"} {
		filter := mediaIntent(id, "completed")
		filter["queueKey"] = queue
		if err := mediaCount(ctx, s, mediaIntents, filter, 1); err != nil {
			return err
		}
	}
	for _, id := range []string{"offline-no-session", "weekly-explicit-missing"} {
		filter := mediaIntent(id, "dead")
		filter["queueKey"] = queue
		filter["reason"] = "No closed stream session found"
		if err := mediaCount(ctx, s, mediaIntents, filter, 1); err != nil {
			return err
		}
	}
	if err := mediaCount(ctx, s, mediaIntents, bson.M{}, 4); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, "channelstreamsummaries", bson.M{}, 0); err != nil {
		return err
	}
	letters, err := s.Redis.LRange(ctx, dead, 0, -1).Result()
	if err != nil || len(letters) != 2 {
		return errors.New("expected only offline and explicit-target failures in dead letters")
	}
	seenDead := make(map[string]bool, len(letters))
	for _, raw := range letters {
		var item struct{ ID string }
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return err
		}
		seenDead[item.ID] = true
	}
	if !seenDead["offline-no-session"] || !seenDead["weekly-explicit-missing"] {
		return errors.New("unexpected dead-letter job ids")
	}
	metrics, err := s.Redis.HGetAll(ctx, metricsKey).Result()
	if err != nil || metrics["requests"] != "4" || metrics["status:skipped"] != "2" || metrics["status:failed"] != "2" || metrics["errors"] != "2" {
		return errors.New("unexpected stream memory job metrics")
	}
	return nil
}
