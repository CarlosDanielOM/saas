package main

import (
	"context"
	"errors"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("stream-analytics", streamAnalytics) }

func streamAnalytics(ctx context.Context, s *lab.Suite) error {
	snapshots := s.DB.Collection("streamviewersnapshots")
	sessions := s.DB.Collection("streamsessions")
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := snapshots.InsertMany(ctx, []bson.M{
		{"captured_at": now.Add(-91 * 24 * time.Hour)}, {"captured_at": now.Add(-89 * 24 * time.Hour)},
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := streamCount(ctx, snapshots, bson.M{}, 1, "90-day snapshot cleanup"); err != nil {
		return err
	}
	if err := streamCount(ctx, snapshots, bson.M{"captured_at": now.Add(-89 * 24 * time.Hour)}, 1, "recent snapshot retained"); err != nil {
		return err
	}
	if n, err := s.Redis.Exists(ctx, "worker:stream-analytics:lock").Result(); err != nil || n != 0 {
		return errors.New("binary left snapshot lock held")
	}

	id := bson.NewObjectID()
	if _, err := sessions.InsertOne(ctx, bson.M{
		"_id": id, "channelID": "771", "stream_id": "stream-placeholder",
		"started_at": now.Add(-30 * time.Minute), "status": "live", "ended_at": nil, "sample_count": 1,
		"sample_total_viewers": 8, "peak_viewers": 8, "messages": 15, "commands": 2,
		"consecutive_offline_checks": 1,
	}); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "app:twitch:token", "fixture-app", time.Hour).Err(); err != nil {
		return err
	}
	vars := map[string]string{"CLIENT_ID": "fixture-client"}
	run := func(status int, body bson.M) error {
		return streamTwitch(ctx, s, vars, now, streamRequest{"GET", "streams?type=live&first=100&user_id=771", nil, status, body})
	}
	if err := run(503, bson.M{"error": "unavailable"}); err != nil {
		return err
	}
	if err := run(200, bson.M{"data": bson.A{}, "pagination": bson.M{"cursor": "more"}}); err != nil {
		return err
	}
	if err := streamCount(ctx, sessions, bson.M{
		"_id": id, "status": "live", "consecutive_offline_checks": 1, "sample_count": 1,
	}, 1, "failed and incomplete lists cannot prove absence"); err != nil {
		return err
	}

	live := bson.M{"id": "882", "user_id": "771", "viewer_count": 17, "title": "¡Música! 🎻", "game_name": "音楽"}
	if err := run(200, bson.M{"data": bson.A{live}}); err != nil {
		return err
	}
	if err := streamCount(ctx, snapshots, bson.M{
		"_id": streamType("objectId"), "session_id": id, "stream_id": "882", "channelID": "771",
		"viewers": bson.M{"$eq": 17, "$type": "int"}, "captured_at": now, "created_at": now, "updated_at": now,
		"messages": 15, "commands": 2, "title": live["title"], "game_name": live["game_name"],
	}, 1, "live snapshot and BSON types"); err != nil {
		return err
	}
	if err := streamCount(ctx, sessions, bson.M{
		"_id": id, "stream_id": "882", "sample_count": 2, "sample_total_viewers": 25, "peak_viewers": 17,
		"average_viewers": 13, "last_seen_live_at": now, "consecutive_offline_checks": 0,
	}, 1, "placeholder confirmation and rounded average"); err != nil {
		return err
	}
	empty := bson.M{"data": bson.A{}}
	if err := run(200, empty); err != nil {
		return err
	}
	if err := streamCount(ctx, sessions, bson.M{"_id": id, "status": "live", "consecutive_offline_checks": 1}, 1, "first complete absence"); err != nil {
		return err
	}
	if err := run(200, empty); err != nil {
		return err
	}
	if err := streamCount(ctx, sessions, bson.M{
		"_id": id, "status": "orphaned", "closure_source": "snapshot", "consecutive_offline_checks": 2,
		"duration_minutes": 30, "ended_at": now,
	}, 1, "second complete absence closes the session"); err != nil {
		return err
	}
	if err := streamTwitch(ctx, s, vars, now); err != nil {
		return err
	}

	intents := s.DB.Collection("cron_job_intents")
	queue := "cron:stream-memory:queue"
	accepted := "cron:jobs:accepted:stream-memory-summary:771:" + id.Hex()
	dedupe := "cron:jobs:dedupe:stream-memory-summary:771:" + id.Hex() + ":882"
	due := time.Unix(now.Unix()+120, 0)
	if err := streamCount(ctx, intents, bson.M{
		"status": "queued", "queueKey": queue, "automaticKey": accepted, "activeKey": queue + "\x00" + dedupe,
		"dueAt": due, "nextPublishAt": due, "dedupeUntil": now.Add(12 * time.Hour),
		"payload.job": "stream-memory-summary", "payload.requestedBy": "collectLiveViewerSnapshots",
		"payload.data.sessionID": id.Hex(), "payload.data.streamID": "882",
		"payload.data.reason": "orphaned_session_reconciliation", "payload.data.source": "stream_offline",
		"payload.data.notBeforeUnix": due.Unix(),
	}, 1, "delayed durable stream summary"); err != nil {
		return err
	}
	if err := streamCount(ctx, intents, bson.M{}, 1, "no duplicate summary on replay"); err != nil {
		return err
	}
	if n, err := s.Redis.Exists(ctx, queue, accepted, dedupe).Result(); err != nil || n != 0 {
		return errors.New("future durable intent published too soon")
	}
	return streamIndexes(ctx, intents, map[string]streamIndex{
		"automaticKey_1": {Key: streamKeys("automaticKey"), Sparse: true, Unique: true},
		"activeKey_1":    {Key: streamKeys("activeKey"), Sparse: true, Unique: true},
	})
}
