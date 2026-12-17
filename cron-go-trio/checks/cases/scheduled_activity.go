package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func scheduledTimerActivity(ctx context.Context, s *lab.Suite, start time.Time) error {
	for i, row := range []bson.M{
		{"kind": "command", "name": "hydrate", "outcome": "failed", "reason": "send_failed", "data.trigger": "timer", "data.func": "timer"},
		{"kind": "bot_message", "name": "timer", "outcome": "blocked", "reason": "held_for_moderation", "text": "Hola timerhost 🌊", "ref": "held", "data.twitchMessage": "review"},
		{"kind": "command", "name": "hydrate", "outcome": "ok", "data.trigger": "timer", "data.func": "timer"},
		{"kind": "bot_message", "name": "timer", "outcome": "ok", "text": "Hola timerhost 🌊", "ref": "sent-0"},
		{"kind": "command", "name": "!echo", "outcome": "ok", "data.trigger": "reference"},
		{"kind": "bot_message", "name": "command", "outcome": "ok", "text": "Café 茶", "ref": "sent-1"},
		{"kind": "command", "name": "!off", "outcome": "skipped", "reason": "disabled", "data.trigger": "reference"},
		{"kind": "command", "name": "!echo", "outcome": "skipped", "reason": "cooldown", "data.trigger": "reference"},
		{"kind": "command", "name": "!bye", "outcome": "ok", "data.trigger": "reference"},
		{"kind": "bot_message", "name": "command", "outcome": "ok", "text": "再见", "ref": "sent-2"},
	} {
		row["channelID"] = scheduledChannel
		row["service"] = "cron"
		row["_id"] = bson.M{"$type": "string", "$ne": ""}
		row["at"] = bson.M{"$type": "date", "$gte": start, "$lte": time.Now()}
		row["expiresAt"] = bson.M{"$type": "date"}
		row["$expr"] = bson.M{"$eq": bson.A{bson.M{"$subtract": bson.A{"$expiresAt", "$at"}}, (30 * 24 * time.Hour).Milliseconds()}}
		row["durationMs"] = bson.M{"$type": "number", "$gte": 0}
		if row["outcome"] == "ok" {
			row["reason"] = ""
		}
		if row["kind"] == "bot_message" {
			row["data.origin"] = row["name"]
			row["data.messageId"] = row["ref"]
		}
		if row["data.trigger"] == "reference" || row["name"] == "command" {
			row["actorID"] = scheduledChannel
			row["actorLogin"] = "timerhost"
			row["actorName"] = "timerhost"
		} else {
			row["actorID"] = ""
			row["actorLogin"] = ""
			row["actorName"] = ""
		}
		if err := scheduledCount(ctx, s, "activity_logs", row, 1); err != nil {
			return fmt.Errorf("timer activity row %d: %w", i, err)
		}
	}
	return scheduledIndex(ctx, s, "activity_logs", "expiresAt", true, false)
}

// The only absent field in these three growth frames is the stream ID.
// The receipt is bound to the exact firing time, never to the chat text.
func scheduledGrowthID(domain string, parts ...string) string {
	mac := hmac.New(sha256.New, []byte(scheduledGrowthKey))
	for _, part := range append([]string{"dima-growth/v1/" + domain}, parts...) {
		if part == "" {
			mac.Write([]byte{0})
			continue
		}
		mac.Write(binary.BigEndian.AppendUint32([]byte{1}, uint32(len(part))))
		mac.Write([]byte(part))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func scheduledTimerGrowth(ctx context.Context, s *lab.Suite, owner bson.ObjectID, start time.Time) error {
	creator := scheduledGrowthID("creator", owner.Hex())
	var row struct {
		ID   string `bson:"_id"`
		Body string
	}
	filter := bson.M{"creator_ref": creator, "attempts": 0, "lease": bson.M{"$type": "null"}, "body": bson.M{"$type": "string"},
		"next_at": bson.M{"$type": "date", "$gte": start, "$lte": time.Now()}, "expires_at": bson.M{"$type": "date"},
		"$expr": bson.M{"$eq": bson.A{bson.M{"$subtract": bson.A{"$expires_at", "$next_at"}}, (7 * 24 * time.Hour).Milliseconds()}}}
	if err := s.DB.Collection("growth_outbox").FindOne(ctx, filter).Decode(&row); err != nil {
		return fmt.Errorf("timer growth envelope: %w", err)
	}
	var event map[string]string
	if json.Unmarshal([]byte(row.Body), &event) != nil {
		return fmt.Errorf("invalid serialized timer event")
	}
	at, err := time.Parse(time.RFC3339Nano, event["occurred_at"])
	if err != nil || at.Before(start) || at.After(time.Now()) {
		return fmt.Errorf("incorrect growth occurrence time")
	}
	id := scheduledGrowthID("event", "module_used", "twitch", scheduledChannel, "", fmt.Sprintf("timers/due/%d", at.UnixMilli()))[:32]
	if row.ID != id || !maps.Equal(event, map[string]string{
		"creator_ref": creator, "channel_ref": scheduledGrowthID("channel", "twitch", scheduledChannel),
		"event_id": id, "type": "module_used", "platform": "twitch", "scope": "authorized", "plan_at_use": "premium",
		"occurred_at": event["occurred_at"], "module": "timers",
	}) {
		return fmt.Errorf("timer attribution, pseudonyms, receipt or event whitelist mismatch")
	}
	return nil
}
