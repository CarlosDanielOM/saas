package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"dimacron/checks/lab"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("follow-defense", defenseCheckFollowDefense) }

func defenseFollowQueueEnqueue(ctx context.Context, s *lab.Suite, eventID string, scoreMs int64, event any) error {
	if err := s.Redis.Set(ctx, "twitch:follow-defense:queue:data:"+eventID, defenseMustJSON(event), defenseDay).Err(); err != nil {
		return err
	}
	return s.Redis.ZAdd(ctx, "twitch:follow-defense:queue", redis.Z{Score: float64(scoreMs), Member: eventID}).Err()
}

func defenseFollowPayload(channelID, eventID, followerID, followerLogin, followerName string, at time.Time) map[string]any {
	return map[string]any{
		"eventID":       eventID,
		"channelID":     channelID,
		"channelLogin":  "chan_" + channelID,
		"channelName":   "Chan " + channelID,
		"followerID":    followerID,
		"followerLogin": followerLogin,
		"followerName":  followerName,
		"followedAt":    at.UTC().Format(time.RFC3339Nano),
		"receivedAt":    at.UnixMilli(),
	}
}

func defenseCheckFollowDefense(ctx context.Context, s *lab.Suite) error {
	d := defenseCase{ctx, s}
	const (
		lockKey   = "worker:follow-defense:lock"
		queueKey  = "twitch:follow-defense:queue"
		activeKey = "twitch:follow-defense:active-channels"
		sumZKey   = "twitch:follow-defense:summaries"
		chEsc     = "fd-esc-101"
		chRaid    = "fd-raid-102"
		chHate    = "fd-hate-103"
		chAlive   = "fd-alive-104"
		chCancel  = "fd-cancel-105"
	)

	now := time.Now().UTC().Truncate(time.Millisecond)
	nowMs := now.UnixMilli()

	// Seed settings for channels.
	if _, err := s.DB.Collection("follow_defense_settings").InsertMany(ctx, []bson.M{
		{
			"channelID": chEsc, "channel": "esc_ch", "enabled": true,
			"silentModeEnabled": true, "protectionModeEnabled": true, "attackModeEnabled": true,
			"silentThresholdX": 2, "silentWindowYSeconds": 30, "protectionThresholdB": 3,
			"attackThreshold": 4, "silentDurationSeconds": 60, "language": "es", "settingsVersion": 1,
		},
		{
			"channelID": chRaid, "channel": "raid_ch", "enabled": true,
			"silentModeEnabled": true, "protectionModeEnabled": true, "attackModeEnabled": true,
			"silentThresholdX": 2, "silentWindowYSeconds": 30, "protectionThresholdB": 3,
			"attackThreshold": 3, "silentDurationSeconds": 60, "language": "en", "settingsVersion": 1,
		},
		{
			"channelID": chCancel, "channel": "cancel_ch", "enabled": true,
			"silentModeEnabled": true, "protectionModeEnabled": true, "attackModeEnabled": true,
			"silentThresholdX": 2, "silentWindowYSeconds": 30, "protectionThresholdB": 3,
			"attackThreshold": 4, "silentDurationSeconds": 60, "language": "en", "settingsVersion": 1,
		},
	}); err != nil {
		return fmt.Errorf("seed settings: %w", err)
	}

	// 1. Live worker lock must prevent processing and stay untouched.
	ev1 := chEsc + ":f1"
	if err := defenseFollowQueueEnqueue(ctx, s, ev1, nowMs-5000, map[string]any{
		"type":    "follow",
		"payload": defenseFollowPayload(chEsc, ev1, "u1", "viewer1", "Viewer1", now.Add(-5*time.Second)),
	}); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, lockKey, "live-owner-999", 60*time.Second).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once under live lock: %w", err)
	}
	if err := errors.Join(
		d.keyValue(lockKey, "live-owner-999"),
		d.zCard(queueKey, 1),
		d.absentKeys("twitch:"+chEsc+":follow-defense:state"),
	); err != nil {
		return fmt.Errorf("live lock isolation: %w", err)
	}

	// 2. Release lock; single follow below silentThresholdX=2 is a false positive (no mode, no actions).
	if err := s.Redis.Del(ctx, lockKey).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once false-positive follow: %w", err)
	}
	if err := errors.Join(
		d.absentKeys(lockKey, "twitch:"+chEsc+":follow-defense:state", "twitch:follow-defense:queue:data:"+ev1),
		d.zCard(queueKey, 0),
		d.zCard("twitch:"+chEsc+":follow-defense:recent", 1),
		d.keyTTLBetween("twitch:"+chEsc+":follow-defense:follow:"+ev1, 23*time.Hour, 25*time.Hour),
		d.count("follow_defense_actions", bson.M{"channelID": chEsc}, 0),
	); err != nil {
		return fmt.Errorf("false positive suppression: %w", err)
	}

	// 3. Seed escalation wave (with multibyte UTF-8), malformed & orphan queue items, raid-protected wave,
	// cancelled manual attack, expired hate-raid state, and non-expired active state.
	now = time.Now().UTC().Truncate(time.Millisecond)
	nowMs = now.UnixMilli()

	// Channel A: 3 more follows -> silent (2) -> protection (3) -> attack (4).
	for i, name := range []string{"Viewer2", "Ñandú", "日本語🌸Ñandú"} {
		idx := i + 2
		evID := fmt.Sprintf("%s:f%d", chEsc, idx)
		at := now.Add(-time.Duration(4-i) * time.Second)
		if err := defenseFollowQueueEnqueue(ctx, s, evID, at.UnixMilli(), map[string]any{
			"type":    "follow",
			"payload": defenseFollowPayload(chEsc, evID, fmt.Sprintf("u%d", idx), fmt.Sprintf("viewer%d", idx), name, at),
		}); err != nil {
			return err
		}
	}
	// Malformed JSON queue entry and orphan queue ID (missing data key).
	if err := s.Redis.Set(ctx, "twitch:follow-defense:queue:data:bad-json", "{not-json", time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, queueKey,
		redis.Z{Score: float64(nowMs - 4500), Member: "bad-json"},
		redis.Z{Score: float64(nowMs - 4400), Member: "orphan-no-data"},
	).Err(); err != nil {
		return err
	}

	// Channel B: active raid marker must cap at protection (never attack, 0 bans, 0 announcements).
	if err := s.Redis.Set(ctx, "twitch:"+chRaid+":follow-defense:raid", defenseMustJSON(map[string]any{
		"channelID": chRaid, "channelLogin": "raid_ch", "channelName": "RaidCh",
		"raiderChannelID": "raider-friendly", "raiderChannelLogin": "friendly", "raiderChannelName": "Friendly",
		"raidViewers": 50, "createdAt": nowMs - 10_000, "expiresAt": nowMs + 300_000, "eventID": "raid-m1",
	}), 5*time.Minute).Err(); err != nil {
		return err
	}
	for i := 1; i <= 3; i++ {
		evID := fmt.Sprintf("%s:r%d", chRaid, i)
		at := now.Add(-time.Duration(4-i) * time.Second)
		if err := defenseFollowQueueEnqueue(ctx, s, evID, at.UnixMilli(), map[string]any{
			"type":    "follow",
			"payload": defenseFollowPayload(chRaid, evID, fmt.Sprintf("ru%d", i), fmt.Sprintf("raider%d", i), fmt.Sprintf("Raider%d", i), at),
		}); err != nil {
			return err
		}
	}

	// Channel Cancel: manual_attack triggered at or before cancelledThrough must be ignored.
	if _, err := s.DB.Collection("follow_defense_controls").InsertOne(ctx, bson.M{
		"_id": chCancel, "cancelledThrough": now.Add(10 * time.Second),
		"pendingUntil": time.UnixMilli(0).UTC(), "nextAllowedAt": time.UnixMilli(0).UTC(),
		"lastServedAt": time.UnixMilli(0).UTC(), "ratePerSecond": 5, "successStreak": 0,
		"lockedUntil": time.UnixMilli(0).UTC(), "leaseToken": "",
	}); err != nil {
		return err
	}
	if err := defenseFollowQueueEnqueue(ctx, s, "manual-cancelled-1", nowMs-1000, map[string]any{
		"type": "manual_attack",
		"payload": map[string]any{
			"eventID": "manual-cancelled-1", "channelID": chCancel,
			"channelLogin": "cancel_ch", "channelName": "CancelCh",
			"triggeredBy": "manual", "triggeredAt": nowMs - 1000,
		},
	}); err != nil {
		return err
	}

	// Channel Hate: expired manual attack with raid marker -> persistAttackLog + hate raid source + reset state.
	const hateVersion = "v-hate-1"
	const hateEventID = "ev-hate-1"
	hateState := map[string]any{
		"mode": "attack", "channelID": chHate, "channelLogin": "hate_ch", "channelName": "HateCh",
		"modeStartedAt": nowMs - 70_000, "burstStartedAt": nowMs - 70_000, "expiresAt": nowMs - 5_000,
		"triggeredBy": "manual", "lastTransitionReason": "manual_attack_command",
		"lastUpdatedAt": nowMs - 65_000, "version": hateVersion,
	}
	hateRaw := defenseMustJSON(hateState)
	if err := s.Redis.Set(ctx, "twitch:"+chHate+":follow-defense:state", hateRaw, 0).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, activeKey, redis.Z{Score: float64(nowMs - 5_000), Member: chHate}).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, "twitch:"+chHate+":follow-defense:tracked", redis.Z{Score: float64(nowMs - 65_000), Member: hateEventID}).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chHate+":follow-defense:follow:"+hateEventID, defenseMustJSON(
		defenseFollowPayload(chHate, hateEventID, "hr-u1", "raider_utf8", "Raider🔥日本語", now.Add(-65*time.Second)),
	), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chHate+":follow-defense:raid", defenseMustJSON(map[string]any{
		"channelID": chHate, "channelLogin": "hate_ch", "channelName": "HateCh",
		"raiderChannelID": "raider-99", "raiderChannelLogin": "badraider", "raiderChannelName": "BadRaider",
		"raidViewers": 120, "createdAt": nowMs - 80_000, "expiresAt": nowMs + 300_000, "eventID": "raid-hate-1",
	}), 5*time.Minute).Err(); err != nil {
		return err
	}
	hateActionID := defenseActionID(chHate, hateEventID, "ban")
	if _, err := s.DB.Collection("follow_defense_actions").InsertOne(ctx, bson.M{
		"_id": hateActionID, "channelID": chHate, "eventID": hateEventID, "kind": "ban",
		"followerID": "hr-u1", "authorization": "manual", "mode": "attack", "reason": "manual",
		"authorizedAt": now.Add(-60 * time.Second), "followedAt": now.Add(-65 * time.Second),
		"status": "succeeded", "nextAttemptAt": now.Add(-60 * time.Second),
		"lockedUntil": time.UnixMilli(0).UTC(), "leaseToken": "", "attempts": 1, "failures": 0,
		"lastStatus": 200, "lastMessage": "Success", "completedAt": now.Add(-55 * time.Second),
		"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
	}); err != nil {
		return err
	}

	// Channel Alive: non-expired active state must remain untouched.
	aliveState := map[string]any{
		"mode": "silent", "channelID": chAlive, "channelLogin": "alive_ch", "channelName": "AliveCh",
		"modeStartedAt": nowMs - 5_000, "burstStartedAt": nowMs - 5_000, "expiresAt": nowMs + 60_000,
		"triggeredBy": "threshold", "lastTransitionReason": "silent_threshold", "lastUpdatedAt": nowMs - 5_000,
		"version": "v-alive-1",
	}
	if err := s.Redis.Set(ctx, "twitch:"+chAlive+":follow-defense:state", defenseMustJSON(aliveState), 0).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, activeKey, redis.Z{Score: float64(nowMs + 60_000), Member: chAlive}).Err(); err != nil {
		return err
	}

	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once escalation and expiry: %w", err)
	}

	// Verify Channel A escalated to attack with exact ES announcements + 4 bans + BSON types.
	var escState map[string]any
	escRaw, err := s.Redis.Get(ctx, "twitch:"+chEsc+":follow-defense:state").Result()
	if err != nil {
		return fmt.Errorf("read esc state: %w", err)
	}
	if err := json.Unmarshal([]byte(escRaw), &escState); err != nil || escState["mode"] != "attack" {
		return fmt.Errorf("expected %s mode=attack, got %s", chEsc, escRaw)
	}
	var raidState map[string]any
	raidRaw, err := s.Redis.Get(ctx, "twitch:"+chRaid+":follow-defense:state").Result()
	if err != nil {
		return fmt.Errorf("read raid state: %w", err)
	}
	if err := json.Unmarshal([]byte(raidRaw), &raidState); err != nil || raidState["mode"] != "protection" {
		return fmt.Errorf("expected raid-protected %s mode=protection, got %s", chRaid, raidRaw)
	}

	logID, err := defenseAttackLogObjectID(chHate, hateVersion)
	if err != nil {
		return err
	}
	_, aliveInZ, err := d.zScore(activeKey, chAlive)
	if err != nil {
		return err
	}
	if !aliveInZ {
		return errors.New("non-expired active channel was removed from active-channels")
	}
	_, hateInZ, err := d.zScore(activeKey, chHate)
	if err != nil {
		return err
	}
	if hateInZ {
		return errors.New("expired hate-raid channel remained in active-channels")
	}

	if err := errors.Join(
		d.absentKeys(lockKey, "twitch:follow-defense:queue:data:bad-json", "twitch:"+chCancel+":follow-defense:state",
			"twitch:"+chHate+":follow-defense:state", "twitch:"+chHate+":follow-defense:tracked"),
		d.zCard(queueKey, 0),
		d.count("follow_defense_actions", bson.M{"channelID": chEsc, "kind": "ban", "mode": "attack", "status": "pending",
			"authorizedAt": bson.M{"$type": "date"}, "followedAt": bson.M{"$type": "date"},
			"expiresAt": bson.M{"$type": "date"}, "purgeAt": bson.M{"$type": "date"}}, 4),
		d.count("follow_defense_actions", bson.M{"_id": defenseActionID(chEsc, chEsc+":f4", "ban"), "followerID": "u4"}, 1),
		d.count("follow_defense_actions", bson.M{"channelID": chEsc, "kind": "announcement", "mode": "attack",
			"message": "🚨 ¡Modo ataque activado! Baneando todos los follows de esta ola."}, 1),
		d.count("follow_defense_actions", bson.M{"channelID": chEsc, "kind": "announcement", "mode": "protection"}, 1),
		d.count("follow_defense_controls", bson.M{"_id": chEsc, "pendingUntil": bson.M{"$type": "date"}}, 1),
		// Raid-protected channel must queue zero bans and zero announcements.
		d.count("follow_defense_actions", bson.M{"channelID": chRaid}, 0),
		// Cancelled manual_attack must queue zero actions.
		d.count("follow_defense_actions", bson.M{"channelID": chCancel}, 0),
		// Hate-raid attack log persisted with deterministic ObjectID, multibyte followerName, BSON dates.
		d.count("follow_attack_logs", bson.M{
			"_id": logID, "targetChannelID": chHate, "modeTriggered": "attack", "triggeredBy": "manual",
			"totalFollows": 1, "isRaid": true, "isHateRaid": true,
			"raidInfo.raiderChannelID": "raider-99", "raidInfo.raidViewers": 120,
			"createdAt":                     bson.M{"$type": "date"},
			"trackedFollows.0.eventID":      hateEventID,
			"trackedFollows.0.followerName": "Raider🔥日本語",
			"trackedFollows.0.followedAt":   bson.M{"$type": "date"},
			"trackedFollows.0.banned":       true,
		}, 1),
		d.count("follow_hate_raid_sources", bson.M{
			"targetChannelID": chHate, "raiderChannelID": "raider-99", "count": 1,
			"appliedLogIDs": logID, "firstSeenAt": bson.M{"$type": "date"}, "lastSeenAt": bson.M{"$type": "date"},
		}, 1),
		d.count("follow_defense_actions", bson.M{"_id": hateActionID, "auditPending": true}, 1),
		// Index checks on owned collections.
		d.index("follow_attack_logs", "targetChannelID -createdAt", false, false),
		d.index("follow_attack_logs", "raidInfo.raiderChannelID isHateRaid", false, false),
		d.index("follow_hate_raid_sources", "targetChannelID raiderChannelID", true, false),
		d.index("follow_defense_actions", "purgeAt", false, true),
		d.noTTLIndex("follow_defense_controls"),
	); err != nil {
		return fmt.Errorf("escalation and expiry assertions: %w", err)
	}

	// 4. Replay idempotency: re-expiring the exact same state version must not duplicate attack log or hate-raid count.
	if err := s.Redis.Set(ctx, "twitch:"+chHate+":follow-defense:state", hateRaw, 0).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, activeKey, redis.Z{Score: float64(nowMs - 5_000), Member: chHate}).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once replay expiry: %w", err)
	}
	if err := errors.Join(
		d.count("follow_attack_logs", bson.M{"targetChannelID": chHate}, 1),
		d.count("follow_hate_raid_sources", bson.M{"targetChannelID": chHate, "raiderChannelID": "raider-99", "count": 1}, 1),
		d.absentKeys(lockKey, "twitch:"+chHate+":follow-defense:state"),
	); err != nil {
		return fmt.Errorf("replay idempotency: %w", err)
	}

	// 5. Injected HTTP provider checks for pending follow-defense summaries.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	nowMs = now.UnixMilli()

	const (
		sumEN       = "sum-en-201"
		sumESAtk    = "sum-es-202"
		sumLocked   = "sum-lock-203"
		sumDisabled = "sum-off-204"
		sumStale    = "sum-old-205"
		sumActive   = "sum-live-206"
	)
	if err := s.Redis.Set(ctx, "app:twitch:token", "fixture-app-token", time.Hour).Err(); err != nil {
		return err
	}
	seedSummaryChannel := func(ch, lang string, chatEnabled, settingsEnabled bool) error {
		if _, err := s.DB.Collection("users").InsertOne(ctx, bson.M{
			"accounts": bson.A{bson.M{
				"type": "twitch", "id": ch, "name": "user_" + ch,
				"actived": true, "has_permissions": true, "chat_enabled": chatEnabled,
			}},
		}); err != nil {
			return err
		}
		chatFlag := "false"
		if chatEnabled {
			chatFlag = "true"
		}
		if err := s.Redis.HSet(ctx, "accounts:twitch:"+ch+":data",
			"id", ch, "name", "user_"+ch, "chat_enabled", chatFlag,
		).Err(); err != nil {
			return err
		}
		if _, err := s.DB.Collection("follow_defense_settings").InsertOne(ctx, bson.M{
			"channelID": ch, "channel": "user_" + ch, "enabled": settingsEnabled, "language": lang,
		}); err != nil {
			return err
		}
		_, err := s.DB.Collection("eventsubs").InsertOne(ctx, bson.M{
			"id": "es-" + ch, "status": "enabled", "type": "channel.follow", "version": "2",
			"condition": bson.M{"broadcaster_user_id": ch}, "created_at": now.Format(time.RFC3339),
			"transport": bson.M{"method": "webhook", "callback": "https://fixture.invalid"},
			"cost":      0, "channel": "user_" + ch, "channelID": ch, "enabled": true, "message": "Welcome {user}!",
		})
		return err
	}
	for _, item := range []struct {
		ch, lang          string
		chatOn, settingOn bool
	}{
		{sumEN, "en", true, true},
		{sumESAtk, "es", true, true},
		{sumLocked, "en", true, true},
		{sumDisabled, "en", false, true},
		{sumStale, "en", true, true},
		{sumActive, "en", true, true},
	} {
		if err := seedSummaryChannel(item.ch, item.lang, item.chatOn, item.settingOn); err != nil {
			return err
		}
	}

	seedSummary := func(ch, id string, count int, notBefore int64, attack bool) error {
		payload := map[string]any{
			"id": id, "count": count, "startedAt": notBefore - 30_000,
			"lastAt": notBefore, "notBefore": notBefore, "attack": attack,
		}
		if err := s.Redis.Set(ctx, "twitch:"+ch+":follow-defense:summary", defenseMustJSON(payload), 48*time.Hour).Err(); err != nil {
			return err
		}
		return s.Redis.ZAdd(ctx, sumZKey, redis.Z{Score: float64(notBefore), Member: ch}).Err()
	}

	dueAt := nowMs - 2_000
	if err := seedSummary(sumEN, "id-en", 1200, dueAt, false); err != nil {
		return err
	}
	if err := seedSummary(sumESAtk, "id-es", 20, dueAt, true); err != nil {
		return err
	}
	if err := seedSummary(sumLocked, "id-lock", 5, dueAt, false); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+sumLocked+":follow-defense:summary-lock", "other-sender", 120*time.Second).Err(); err != nil {
		return err
	}
	if err := seedSummary(sumDisabled, "id-off", 3, dueAt, false); err != nil {
		return err
	}
	if err := seedSummary(sumStale, "id-old", 4, nowMs-6*60_000, false); err != nil {
		return err
	}
	if err := seedSummary(sumActive, "id-live", 7, dueAt, false); err != nil {
		return err
	}
	liveUntil := nowMs + 60_000
	if err := s.Redis.Set(ctx, "twitch:"+sumActive+":follow-defense:state", defenseMustJSON(map[string]any{
		"mode": "protection", "channelID": sumActive, "expiresAt": liveUntil,
		"modeStartedAt": nowMs - 5_000, "burstStartedAt": nowMs - 5_000,
	}), 0).Err(); err != nil {
		return err
	}

	// Seed attack ban actions for sumESAtk: latest status per followerID (2 succeeded, 1 pending; older failed overridden).
	followedInside := time.UnixMilli(dueAt - 10_000).UTC()
	if _, err := s.DB.Collection("follow_defense_actions").InsertMany(ctx, []bson.M{
		{
			"_id": defenseActionID(sumESAtk, "b1-old", "ban"), "channelID": sumESAtk, "eventID": "b1-old",
			"kind": "ban", "followerID": "f1", "mode": "attack", "status": "failed",
			"authorizedAt": followedInside, "followedAt": followedInside, "nextAttemptAt": followedInside,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "createdAt": now.Add(-20 * time.Second),
		},
		{
			"_id": defenseActionID(sumESAtk, "b1-new", "ban"), "channelID": sumESAtk, "eventID": "b1-new",
			"kind": "ban", "followerID": "f1", "mode": "attack", "status": "succeeded",
			"authorizedAt": followedInside, "followedAt": followedInside, "nextAttemptAt": followedInside,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "createdAt": now.Add(-10 * time.Second),
		},
		{
			"_id": defenseActionID(sumESAtk, "b2", "ban"), "channelID": sumESAtk, "eventID": "b2",
			"kind": "ban", "followerID": "f2", "mode": "attack", "status": "succeeded",
			"authorizedAt": followedInside, "followedAt": followedInside, "nextAttemptAt": followedInside,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "createdAt": now.Add(-10 * time.Second),
		},
		{
			"_id": defenseActionID(sumESAtk, "b3", "ban"), "channelID": sumESAtk, "eventID": "b3",
			"kind": "ban", "followerID": "f3", "mode": "attack", "status": "pending",
			"authorizedAt": followedInside, "followedAt": followedInside, "nextAttemptAt": followedInside,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "createdAt": now.Add(-10 * time.Second),
		},
	}); err != nil {
		return err
	}

	var (
		mu       sync.Mutex
		sentMsgs = map[string][]string{}
		failEN   = true
		httpErrs []error
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.Host != "api.twitch.tv" || r.URL.Path != "/helix/chat/messages" {
			httpErrs = append(httpErrs, fmt.Errorf("unexpected HTTP call %s %s%s", r.Method, r.Host, r.URL.Path))
			defenseWriteJSON(w, http.StatusNotFound, nil, map[string]any{"error": "unexpected"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-app-token" || r.Header.Get("Client-Id") != defenseClientID {
			httpErrs = append(httpErrs, errors.New("missing or wrong Twitch chat auth headers"))
		}
		var body struct {
			BroadcasterID string `json:"broadcaster_id"`
			SenderID      string `json:"sender_id"`
			Message       string `json:"message"`
			ForSourceOnly bool   `json:"for_source_only"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			httpErrs = append(httpErrs, err)
			defenseWriteJSON(w, http.StatusBadRequest, nil, map[string]any{"message": "bad body"})
			return
		}
		if body.SenderID != defenseBotID || !body.ForSourceOnly {
			httpErrs = append(httpErrs, fmt.Errorf("chat send requires bot sender_id=%s and for_source_only=true", defenseBotID))
		}
		if body.BroadcasterID == sumEN && failEN {
			failEN = false
			defenseWriteJSON(w, http.StatusInternalServerError, nil, map[string]any{"error": "Internal", "message": "transient outage"})
			return
		}
		sentMsgs[body.BroadcasterID] = append(sentMsgs[body.BroadcasterID], body.Message)
		defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
			"data": []map[string]any{{"message_id": "msg-" + body.BroadcasterID, "is_sent": true}},
		})
	})

	vars := map[string]string{"CLIENT_ID": defenseClientID}
	if err := s.Injected(ctx, vars, handler); err != nil {
		return fmt.Errorf("injected summaries pass 1: %w", err)
	}

	// Verify pass 1: sumEN failed -> kept and backed off +30s; sumESAtk sent; locked untouched; disabled & stale discarded; live postponed.
	enScore, enPresent, err := d.zScore(sumZKey, sumEN)
	if err != nil {
		return err
	}
	if !enPresent || enScore < float64(nowMs+20_000) {
		return fmt.Errorf("failed summary %s must back off +30s, got present=%v score=%.0f", sumEN, enPresent, enScore)
	}
	activeScore, activePresent, err := d.zScore(sumZKey, sumActive)
	if err != nil {
		return err
	}
	if !activePresent || activeScore < float64(liveUntil) {
		return fmt.Errorf("active-state summary %s must postpone to state.expiresAt (%d), got %.0f", sumActive, liveUntil, activeScore)
	}
	if err := errors.Join(
		d.absentKeys(lockKey, "twitch:"+sumEN+":follow-defense:summary-lock",
			"twitch:"+sumESAtk+":follow-defense:summary",
			"twitch:"+sumDisabled+":follow-defense:summary",
			"twitch:"+sumStale+":follow-defense:summary"),
		d.keyValue("twitch:"+sumLocked+":follow-defense:summary-lock", "other-sender"),
	); err != nil {
		return fmt.Errorf("summaries pass 1 state: %w", err)
	}

	// Make sumEN due again and recover it on pass 2.
	if err := s.Redis.ZAdd(ctx, sumZKey, redis.Z{Score: float64(nowMs - 1_000), Member: sumEN}).Err(); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, handler); err != nil {
		return fmt.Errorf("injected summaries pass 2: %w", err)
	}
	// Pass 3 replay: no further HTTP calls allowed!
	if err := s.Injected(ctx, vars, nil); err != nil {
		return fmt.Errorf("injected summaries replay: %w", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(httpErrs) > 0 {
		return errors.Join(httpErrs...)
	}
	const wantEN = "1,200 additional follows were received while announcements were paused. Thanks for following!"
	const wantES = "Ataque: 20 anuncios de follow bloqueados; 2 cuentas baneadas hasta ahora. 1 bans en cola."
	if len(sentMsgs[sumEN]) != 1 || sentMsgs[sumEN][0] != wantEN {
		return fmt.Errorf("EN summary mismatch: got %q, want %q", sentMsgs[sumEN], wantEN)
	}
	if len(sentMsgs[sumESAtk]) != 1 || sentMsgs[sumESAtk][0] != wantES {
		return fmt.Errorf("ES attack summary mismatch: got %q, want %q", sentMsgs[sumESAtk], wantES)
	}
	for _, suppressed := range []string{sumLocked, sumDisabled, sumStale, sumActive} {
		if len(sentMsgs[suppressed]) != 0 {
			return fmt.Errorf("suppressed/postponed channel %s must not send summary: %v", suppressed, sentMsgs[suppressed])
		}
	}
	return d.absentKeys("twitch:"+sumEN+":follow-defense:summary", lockKey)
}
