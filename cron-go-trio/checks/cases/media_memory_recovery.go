package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Replay the summary that --once left untouched, without the scheduled work
// from the injected checks. A different owner fences off the provider path.
func mediaMemoryRecovery(ctx context.Context, s *lab.Suite, summary string) error {
	// Allow for setup and postchecks around RunUntil's seven-second budget.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.Reset(ctx); err != nil {
		return err
	}
	const queue = "cron:stream-memory:queue"
	const processing = "cron:stream-memory:processing"
	const dead = "cron:stream-memory:dead-letter"
	const fence = "cron:stream-memory:running:7921"
	if err := s.Redis.Set(ctx, fence, "other-owner", time.Minute).Err(); err != nil {
		return err
	}

	// Simulate a crash after a claim. Both the interrupted transport and a
	// duplicate are delivered. The expired intent must stay uncertain.
	const stale = `{"id":"stale","job":"stream-memory-summary","channelID":"7921","requestedAt":"2026-01-01T00:00:00Z"}`
	var payload bson.M
	if err := json.Unmarshal([]byte(stale), &payload); err != nil {
		return err
	}
	past := time.Now().Add(-time.Hour)
	if _, err := s.DB.Collection(mediaIntents).InsertOne(ctx, bson.M{
		"jobID": "stale", "queueKey": queue, "payload": payload, "status": "processing",
		"activeKey": queue + "\x00job:stale", "dedupeUntil": past.Add(12 * time.Hour),
		"owner": "gone", "token": "expired", "leaseUntil": past,
		"dueAt": past, "nextPublishAt": past, "createdAt": past, "updatedAt": past,
	}); err != nil {
		return err
	}
	const unsupported = `{"id":"interrupted","job":"unsupported","requestedAt":"2026-01-01T00:00:00Z"}`
	if err := s.Redis.RPush(ctx, processing, stale, unsupported).Err(); err != nil {
		return err
	}
	const missing = `{"id":"missing","job":"stream-memory-summary","requestedAt":"2026-01-01T00:00:00Z"}`
	if err := s.Redis.RPush(ctx, queue, "{", stale, summary, missing).Err(); err != nil {
		return err
	}

	vars := map[string]string{
		"STREAM_MEMORY_RUN_ON_START": "false", "STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS": "1",
		"STREAM_MEMORY_REQUEUE_DELAY_MS": "60000",
	}
	if err := s.RunUntil(ctx, vars, func(ctx context.Context) (bool, error) {
		n, err := s.Redis.Exists(ctx, queue, processing).Result()
		return n == 0, err
	}); err != nil {
		return err
	}
	if n, err := s.Redis.Exists(ctx, queue, processing, "worker:stream-memory:lock").Result(); err != nil || n != 0 {
		return errors.New("undrained memory transport or leaked worker lock")
	}
	if owner, err := s.Redis.Get(ctx, fence).Result(); err != nil || owner != "other-owner" {
		return errors.New("foreign channel lock changed")
	}
	letters, err := s.Redis.LRange(ctx, dead, 0, -1).Result()
	if err != nil || len(letters) != 1 || letters[0] != unsupported {
		return errors.New("expected only the recovered unsupported job in dead letters")
	}
	expired := mediaIntent("stale", "uncertain")
	expired["reason"] = "processing lease expired"
	retry := mediaIntent("untouched", "queued")
	retry["payload.channelID"] = "7921"
	retry["dueAt"] = bson.M{"$gt": time.Now()}
	retry["$expr"] = bson.M{"$eq": bson.A{"$dueAt", "$nextPublishAt"}}
	rejected := mediaIntent("missing", "dead")
	rejected["reason"] = "Missing channel ID"
	for _, filter := range []bson.M{expired, retry, rejected} {
		filter["queueKey"] = queue
		if err := mediaCount(ctx, s, mediaIntents, filter, 1); err != nil {
			return err
		}
	}
	return mediaCount(ctx, s, mediaIntents, bson.M{}, 3)
}
