package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"dimacron/internal/growth"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func init() { lab.Register("growth-delivery", streamDelivery) }

func streamDelivery(ctx context.Context, s *lab.Suite) error {
	vars := streamGrowthVars(false)
	if err := streamGrowthStart(ctx, s, vars); err != nil {
		return err
	}
	q := s.DB.Collection("growth_outbox")
	now := time.Now().UTC().Truncate(time.Millisecond)
	expires := now.Add(7 * 24 * time.Hour)
	row := func(i int) (bson.M, map[string]any) {
		id := fmt.Sprintf("%032x", i)
		event := map[string]any{
			"event_id": id, "type": "module_metric", "creator_ref": strings.Repeat("a", 64),
			"channel_ref": strings.Repeat("c", 64), "occurred_at": now.Format("2006-01-02T15:04:05.000Z"),
			"platform": "twitch", "scope": "authorized", "module": "ai", "metric": "tokens", "value": float64(i),
		}
		data, _ := json.Marshal(event)
		return bson.M{
			"_id": id, "body": string(data), "creator_ref": event["creator_ref"], "attempts": int32(0),
			"next_at": now, "expires_at": expires, "lease": nil,
		}, event
	}
	retry, a := row(400)
	held, _ := row(403)
	held["lease"], held["next_at"] = "other-worker", now.Add(time.Hour)
	if _, err := q.InsertMany(ctx, []bson.M{retry, held}); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, now, true, streamBatch{[]map[string]any{a}, 503, 0}); err != nil {
		return err
	}
	zero := int32(0)
	if err := streamIndexes(ctx, q, map[string]streamIndex{
		"next_at": {Key: streamKeys("next_at")}, "next_at_expiry": {Key: streamKeys("next_at", "expires_at")}, "lease": {Key: streamKeys("lease")},
		"creator_ref": {Key: streamKeys("creator_ref"), Sparse: true}, "anon_ref": {Key: streamKeys("anon_ref"), Sparse: true},
		"expires_at_ttl": {Key: streamKeys("expires_at"), Expiry: &zero},
	}); err != nil {
		return err
	}
	if err := streamIndexes(ctx, s.DB.Collection("growth_delivery_preferences"), map[string]streamIndex{
		"expires_at_1": {Key: streamKeys("expires_at"), Expiry: &zero},
	}); err != nil {
		return err
	}
	retry["attempts"], retry["lease"], retry["next_at"] = bson.M{"$eq": 1, "$type": "int"}, streamType("null"), now.Add(5*time.Second)
	if err := streamCount(ctx, q, retry, 1, "503 releases the frozen event with a five-second backoff"); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, now.Add(4999*time.Millisecond), false); err != nil {
		return err
	}
	now = now.Add(5 * time.Second)
	if err := streamGrowthPass(ctx, s, vars, now, false, streamBatch{[]map[string]any{a}, 200, 1}); err != nil {
		return err
	}
	if err := streamCount(ctx, q, bson.M{}, 1, "deduplicated ACK removes only its own lease"); err != nil {
		return err
	}

	bad, b := row(401)
	good, c := row(402)
	if _, err := q.InsertMany(ctx, []bson.M{bad, good}); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, now, true,
		streamBatch{[]map[string]any{b, c}, 409, 0},
		streamBatch{[]map[string]any{b}, 409, 0},
		streamBatch{[]map[string]any{c}, 200, 0}); err != nil {
		return err
	}
	bad["lease"], bad["attempts"], bad["dead"], bad["next_at"] = streamType("null"), 1, "rejected", bson.DateTime(8640000000000000)
	now = now.Add(time.Minute)
	if err := streamGrowthPass(ctx, s, vars, now, false); err != nil {
		return err
	}
	if err := streamCount(ctx, q, bad, 1, "409 parks only the refused event until TTL"); err != nil {
		return err
	}
	if err := streamCount(ctx, q, held, 1, "foreign lease survives"); err != nil {
		return err
	}
	if err := streamCount(ctx, q, bson.M{}, 2, "accepted sibling removed"); err != nil {
		return err
	}
	// Authentication issues release a claim without spending retry budget.
	halted, d := row(404)
	if _, err := q.InsertOne(ctx, halted); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, now, true, streamBatch{[]map[string]any{d}, 401, 0}); err != nil {
		return err
	}
	halted["lease"], halted["next_at"] = streamType("null"), now.Add(5*time.Minute)
	if err := streamCount(ctx, q, halted, 1, "unauthorized delivery defers without incrementing attempts"); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, now.Add(5*time.Minute), false, streamBatch{[]map[string]any{d}, 200, 0}); err != nil {
		return err
	}
	if err := streamCount(ctx, q, bson.M{"_id": halted["_id"]}, 0, "delivery resumes after auth halt"); err != nil {
		return err
	}
	health := s.DB.Collection("growth_health")
	if err := streamCount(ctx, health, bson.M{
		"_id": "producer:cron", "since": streamType("date"), "last_seen_at": streamType("date"), "queued": 0,
		"dropped": 0,
	}, 1, "cron heartbeat"); err != nil {
		return err
	}
	if err := streamCount(ctx, health, bson.M{
		"_id": "queue:runtime", "accepted": 2, "deduplicated": 1, "rejected": 1, "exhausted": 0,
		"updated_at": streamType("date"),
	}, 1, "settlement counters after replay"); err != nil {
		return err
	}
	return streamQualityDelivery(ctx, s, vars, now.Add(6*time.Minute))
}

type streamGrowthDB struct{ db *mongo.Database }

func (d streamGrowthDB) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	return d.db, ctx.Err()
}

// Exercise the producer and its wire validator before the delivery worker claims the real outbox row.
func streamQualityDelivery(ctx context.Context, s *lab.Suite, vars map[string]string, now time.Time) error {
	const channel = "785"
	owner := bson.NewObjectID()
	account := bson.M{"type": "twitch", "id": channel, "actived": true, "has_permissions": true}
	if _, err := s.DB.Collection("users").InsertOne(ctx, bson.M{"_id": owner, "accounts": bson.A{account}}); err != nil {
		return err
	}
	env := core.NewEnv(nil)
	defer env.Close(ctx)
	env.Vars = core.MapVars{"CRON_SUPERVISOR": "true", "GROWTH_HMAC_KEY": scheduledGrowthKey}
	env.Mongo, env.Clock = streamGrowthDB{s.DB}, streamClock{core.RealClock{}, now}
	producer := growth.New(env)
	producer.RecordTTSCompleted(channel, "speech-quality", "minimax", "hello 👋", "chat-command", 2)
	if err := producer.Close(ctx); err != nil {
		return err
	}
	want := map[string]any{
		"event_id":    scheduledGrowthID("event", "module_used", "twitch", channel, "", "tts/speech-quality")[:32],
		"creator_ref": scheduledGrowthID("creator", owner.Hex()), "channel_ref": scheduledGrowthID("channel", "twitch", channel),
		"occurred_at": now.Format("2006-01-02T15:04:05.000Z"), "type": "module_used", "module": "tts",
		"scope": "authorized", "platform": "twitch", "voice_tier": "quality", "input_origin": "twitch",
		"tts_characters": float64(7), "measured_by": "cdom", "credits_spent": float64(2),
	}
	return streamGrowthPass(ctx, s, vars, now, false, streamBatch{[]map[string]any{want}, 200, 0})
}
