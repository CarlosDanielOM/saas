package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"maps"
	"strings"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("eventsub-reconciliation", streamEventsub) }

const streamCallback = "https://subscriptions.domdimabot.com/eventsub"

// All auto-subscriptions except stream.offline, which must be recreated.
// Outbound raids require an explicit preference.
func streamRemote(now time.Time) []bson.M {
	var rows []bson.M
	kinds := strings.Fields(`channel.chat.message channel.chat.notification channel.follow stream.online channel.raid
 channel.poll.begin channel.poll.progress channel.poll.end channel.prediction.begin channel.prediction.progress channel.prediction.lock channel.prediction.end
 channel.hype_train.begin channel.hype_train.progress channel.hype_train.end channel.goal.begin channel.goal.progress channel.goal.end
 channel.shoutout.receive channel.ad_break.begin user.update channel.subscribe channel.subscription.gift channel.subscription.message channel.subscription.end
 channel.update channel.bits.use automod.message.hold`)
	for _, kind := range kinds {
		cond := bson.M{"broadcaster_user_id": "771"}
		switch kind {
		case "channel.chat.message", "channel.chat.notification":
			cond["user_id"] = "698614112"
		case "channel.follow", "channel.shoutout.receive":
			cond["moderator_user_id"] = "698614112"
		case "channel.raid":
			cond = bson.M{"to_broadcaster_user_id": "771"}
		case "user.update":
			cond = bson.M{"user_id": "771"}
		}
		version := "1"
		if kind == "channel.follow" || strings.HasPrefix(kind, "channel.hype_train.") {
			version = "2"
		}
		rows = append(rows, bson.M{
			"id": "remote-" + kind, "status": "enabled", "type": kind, "version": version, "condition": cond,
			"created_at": now.Add(-time.Hour).Format(time.RFC3339),
			"transport":  bson.M{"method": "webhook", "callback": streamCallback}, "cost": 0,
		})
	}
	return rows
}

func streamEventsub(ctx context.Context, s *lab.Suite) error {
	out, err := s.Exec(ctx, map[string]string{"EVENTSUB_RECONCILIATION_ENABLED": "false"}, "--once")
	if err != nil || !strings.Contains(out, "EventSub reconciliation worker disabled") {
		return errors.New("disabled reconciliation did not acknowledge switch")
	}
	const lock = "worker:eventsub-reconciliation:lock"
	if err := s.Redis.Set(ctx, lock, "other", time.Minute).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if owner, err := s.Redis.Get(ctx, lock).Result(); err != nil || owner != "other" {
		return errors.New("reconciliation disturbed a foreign lock")
	}
	if err := s.Redis.Del(ctx, lock).Err(); err != nil {
		return err
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	vars := map[string]string{
		"CLIENT_ID": "fixture-client", "SECRET_KEY": strings.Repeat("x", 32),
		"TWITCH_EVENTSUB_SECRET": "fixture-webhook-secret", "EVENTSUB_RECONCILIATION_REQUEST_DELAY_MS": "0",
	}
	block, err := aes.NewCipher([]byte(vars["SECRET_KEY"]))
	if err != nil {
		return err
	}
	iv := make([]byte, aes.BlockSize)
	token := []byte("fixture-streamer")
	cipher.NewCTR(block, iv).XORKeyStream(token, token)
	account := bson.M{
		"id": "771", "type": "twitch", "name": "Lúa 🌙", "actived": true, "has_permissions": true,
		"access_token":            bson.M{"iv": hex.EncodeToString(iv), "content": hex.EncodeToString(token)},
		"access_token_expires_at": now.Add(time.Hour).Unix(),
	}
	if _, err := s.DB.Collection("users").InsertOne(ctx, bson.M{"accounts": bson.A{account}}); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "app:twitch:token", "fixture-app", time.Hour).Err(); err != nil {
		return err
	}
	col := s.DB.Collection("eventsubs")
	config := bson.M{
		"id": "prior", "type": "stream.online", "version": "1",
		"condition": bson.M{"broadcaster_user_id": "771"}, "channelID": "771", "message": "¡En vivo! 📺",
		"enabled": false,
	}
	stale := maps.Clone(config)
	stale["id"], stale["type"], stale["remote_missing_since"] = "stale", "stream.offline", now.Add(-13*time.Hour)
	grace := maps.Clone(config)
	grace["id"], grace["type"] = "not-in-list", "custom.local"
	if _, err := col.InsertMany(ctx, []bson.M{config, stale, grace}); err != nil {
		return err
	}

	const path = "eventsub/subscriptions"
	get := func(rows []bson.M) streamRequest {
		return streamRequest{"GET", path + "?first=100", nil, 200, bson.M{"data": rows}}
	}
	remote := streamRemote(now)
	first := get(remote[:2])
	first.response = bson.M{"data": remote[:2], "pagination": bson.M{"cursor": "next"}}
	second := streamRequest{"GET", path + "?first=100&after=next", nil, 503, bson.M{"error": "unavailable"}}
	if err := streamTwitch(ctx, s, vars, now, first, second); err != nil {
		return err
	}
	if err := streamCount(ctx, col, bson.M{}, 3, "failed page cannot reconcile a partial listing"); err != nil {
		return err
	}
	unhealthy := make([]bson.M, 5)
	for i := range unhealthy {
		unhealthy[i] = maps.Clone(remote[i])
		unhealthy[i]["status"] = "authorization_revoked"
	}
	if err := streamTwitch(ctx, s, vars, now, get(unhealthy)); err != nil {
		return err
	}
	if err := streamCount(ctx, col, bson.M{
		"id": "not-in-list", "remote_missing_since": bson.M{"$exists": false},
	}, 1, "circuit breaker leaves missing grace untouched"); err != nil {
		return err
	}

	duplicate := maps.Clone(remote[3])
	duplicate["id"], duplicate["created_at"] = "duplicate", now.Format(time.RFC3339)
	second.status = 200
	second.response = bson.M{"data": append(remote[2:], duplicate)}
	remove := streamRequest{"DELETE", path + "?id=duplicate", nil, 204, nil}
	created := maps.Clone(remote[3])
	created["type"], created["id"] = "stream.offline", "replacement"
	created["status"], created["created_at"] = "webhook_callback_verification_pending", now.Format(time.RFC3339)
	post := streamRequest{"POST", path, map[string]any{
		"type": "stream.offline", "version": "1", "condition": map[string]any{"broadcaster_user_id": "771"},
		"transport": map[string]any{"method": "webhook", "callback": streamCallback, "secret": vars["TWITCH_EVENTSUB_SECRET"]},
	}, 202, bson.M{"data": bson.A{created}}}
	if err := streamTwitch(ctx, s, vars, now, first, second, remove, post); err != nil {
		return err
	}
	if err := streamTwitch(ctx, s, vars, now.Add(time.Minute), get(append(remote, created))); err != nil {
		return err
	}
	if err := streamCount(ctx, col, bson.M{}, int64(len(remote)+2), "stable subscriptions after replay"); err != nil {
		return err
	}
	if err := streamCount(ctx, col, bson.M{"id": "not-in-list", "remote_missing_since": now}, 1, "original missing grace date retained"); err != nil {
		return err
	}
	for _, id := range []string{"remote-stream.online", "replacement"} {
		if err := streamCount(ctx, col, bson.M{
			"_id": streamType("objectId"), "id": id, "created_at": streamType("string"), "channel": "Lúa 🌙",
			"channelID": "771", "message": config["message"], "enabled": false,
			"transport.secret": bson.M{"$exists": false},
		}, 1, "preserved local configuration and sanitized webhook"); err != nil {
			return err
		}
	}
	if cached, err := s.Redis.HGet(ctx, "accounts:twitch:771:data", "name").Result(); err != nil || cached != "Lúa 🌙" {
		return errors.New("active Twitch account was not cached")
	}
	if ok, err := s.Redis.SIsMember(ctx, "streamers:by:id", "771").Result(); err != nil || !ok {
		return errors.New("streamer membership missing")
	}
	return streamTTL(ctx, s, "app:twitch:token", time.Hour)
}
