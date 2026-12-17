package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("follow-defense", defenseTestFollowDefense)
}

func defenseFollowISO(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

func defenseFollowQueuePayload(eventID, channelID, channelLogin, channelName, followerID, followerLogin, followerName string, followedAt time.Time) ([]byte, error) {
	return json.Marshal(map[string]any{
		"type": "follow",
		"payload": map[string]any{
			"eventID":       eventID,
			"channelID":     channelID,
			"channelLogin":  channelLogin,
			"channelName":   channelName,
			"followerID":    followerID,
			"followerLogin": followerLogin,
			"followerName":  followerName,
			"followedAt":    defenseFollowISO(followedAt),
			"receivedAt":    followedAt.UnixMilli(),
		},
	})
}

func defenseFollowStateKey(channelID string) string {
	return "twitch:" + channelID + ":follow-defense:state"
}

func defenseTestFollowDefense(ctx context.Context, s *lab.Suite) error {
	const defaultDry = "{\n" +
		"  \"worker\": \"follow_defense\",\n" +
		"  \"message\": \"Dry run mode - resolved configuration\",\n" +
		"  \"config\": {\n" +
		"    \"intervalMs\": 1000,\n" +
		"    \"runOnce\": true,\n" +
		"    \"dryRun\": true,\n" +
		"    \"lockKey\": \"worker:follow-defense:lock\",\n" +
		"    \"lockTtlSeconds\": 120,\n" +
		"    \"lockRetryMs\": 5000,\n" +
		"    \"nodeEnv\": \"production\"\n" +
		"  }\n" +
		"}\n"
	dry, err := defenseRunDry(ctx, s, nil, "follow-defense default dry-run")
	if err != nil {
		return err
	}
	if dry.Stdout != defaultDry {
		return fmt.Errorf("follow-defense dry-run stdout = %q, want %q", dry.Stdout, defaultDry)
	}
	keyCount, err := s.Redis.DBSize(ctx).Result()
	if err != nil {
		return err
	}
	if keyCount != 0 {
		return fmt.Errorf("follow-defense dry-run touched redis (%d keys)", keyCount)
	}

	customEnv := map[string]string{
		"FOLLOW_DEFENSE_WORKER_INTERVAL_MS":      "100",
		"FOLLOW_DEFENSE_WORKER_LOCK_KEY":         "worker:custom-ñ:lock",
		"FOLLOW_DEFENSE_WORKER_LOCK_TTL_SECONDS": "5",
		"FOLLOW_DEFENSE_WORKER_LOCK_RETRY_MS":    "10",
	}
	const customDry = "{\n" +
		"  \"worker\": \"follow_defense\",\n" +
		"  \"message\": \"Dry run mode - resolved configuration\",\n" +
		"  \"config\": {\n" +
		"    \"intervalMs\": 250,\n" +
		"    \"runOnce\": true,\n" +
		"    \"dryRun\": true,\n" +
		"    \"lockKey\": \"worker:custom-ñ:lock\",\n" +
		"    \"lockTtlSeconds\": 30,\n" +
		"    \"lockRetryMs\": 1000,\n" +
		"    \"nodeEnv\": \"production\"\n" +
		"  }\n" +
		"}\n"
	customDryResult, err := defenseRunDry(ctx, s, customEnv, "follow-defense custom dry-run")
	if err != nil {
		return err
	}
	if customDryResult.Stdout != customDry {
		return fmt.Errorf("follow-defense custom dry-run stdout = %q, want %q", customDryResult.Stdout, customDry)
	}

	sentinelKey := "defense:follow:sentinel"
	if err := s.Redis.Set(ctx, sentinelKey, "keep-ñ😀", 0).Err(); err != nil {
		return err
	}
	if _, err := defenseRunExpectExit(ctx, s, map[string]string{"FOLLOW_DEFENSE_WORKER_INTERVAL_MS": "not-a-number"}, "follow-defense invalid interval"); err != nil {
		return err
	}
	if got, err := s.Redis.Get(ctx, sentinelKey).Result(); err != nil || got != "keep-ñ😀" {
		return fmt.Errorf("invalid config changed sentinel: %q err=%v", got, err)
	}
	if exists, err := s.Redis.Exists(ctx, "worker:follow-defense:lock").Result(); err != nil || exists != 0 {
		return fmt.Errorf("invalid config acquired default lock: exists=%d err=%v", exists, err)
	}

	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	lockKey := "defense:lock:follow-ñ"
	customEnv["FOLLOW_DEFENSE_WORKER_LOCK_KEY"] = lockKey

	summaryChannel := "defense-follow-summary-ñ"
	summaryLockChannel := "defense-follow-summary-lock-ñ"
	queueChannel := "defense-follow-q-ñ😀"
	failChannel := "defense-follow-fail-ñ"
	expireChannel := "defense-follow-expire-ñ😀"
	protectChannel := "defense-follow-protect-ñ😀"

	// Lock contention exits cleanly and leaves all durable work untouched.
	if err := s.Redis.Set(ctx, lockKey, "other-owner", time.Minute).Err(); err != nil {
		return err
	}
	lockProbeID := "defense-lock-probe-ñ"
	if err := s.Redis.ZAdd(ctx, "twitch:follow-defense:queue", redis.Z{Score: float64(nowMs - 1000), Member: lockProbeID}).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:follow-defense:queue:data:"+lockProbeID, "{bad", 0).Err(); err != nil {
		return err
	}
	summaryDoc, _ := json.Marshal(map[string]any{"id": "sum-ñ😀", "count": 4900, "notBefore": nowMs - 1000, "attack": false})
	summaryKey := "twitch:" + summaryChannel + ":follow-defense:summary"
	if err := s.Redis.Set(ctx, summaryKey, string(summaryDoc), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, "twitch:follow-defense:summaries", redis.Z{Score: float64(nowMs - 1000), Member: summaryChannel}).Err(); err != nil {
		return err
	}
	contendResult, err := defenseRunOK(ctx, s, customEnv, "follow-defense lock contention")
	if err != nil {
		return err
	}
	if err := defenseRequireStringContains(contendResult.Stdout+contendResult.Stderr, "Another follow defense worker is active", "follow-defense contention"); err != nil {
		return err
	}
	if got, err := s.Redis.Get(ctx, lockKey).Result(); err != nil || got != "other-owner" {
		return fmt.Errorf("contention changed lock: %q err=%v", got, err)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:follow-defense:queue:data:"+lockProbeID).Result(); err != nil || exists != 1 {
		return fmt.Errorf("contention consumed queue data: exists=%d err=%v", exists, err)
	}
	if exists, err := s.Redis.Exists(ctx, summaryKey).Result(); err != nil || exists != 1 {
		return fmt.Errorf("contention consumed summary: exists=%d err=%v", exists, err)
	}
	if score, exists, err := defenseZScore(ctx, s.Redis, "twitch:follow-defense:queue", lockProbeID); err != nil || !exists || score != float64(nowMs-1000) {
		return fmt.Errorf("contention changed queue score: exists=%v score=%v err=%v", exists, score, err)
	}
	if err := s.Redis.Del(ctx, lockKey).Err(); err != nil {
		return err
	}

	// Seed settings docs for queue channels.
	insertSettings := func(channelID, channelName string, protectionThreshold int64, language string) error {
		_, err := s.DB.Collection("follow_defense_settings").InsertOne(ctx, bson.M{
			"channelID":             channelID,
			"channel":               channelName,
			"enabled":               true,
			"silentModeEnabled":     true,
			"protectionModeEnabled": true,
			"attackModeEnabled":     true,
			"silentThresholdX":      int64(10),
			"silentWindowYSeconds":  int32(5),
			"protectionThresholdB":  protectionThreshold,
			"attackThreshold":       int64(500),
			"silentDurationSeconds": int64(60),
			"language":              language,
			"settingsVersion":       int64(1),
			"createdAt":             now,
			"updatedAt":             now,
		})
		return err
	}
	if err := insertSettings(queueChannel, "Canal Cola 😀", 100, "es"); err != nil {
		return err
	}
	if err := insertSettings(failChannel, "Canal Fallo ñ", 100, "en"); err != nil {
		return err
	}
	if err := insertSettings(protectChannel, "Canal Protección 😀", 1, "es"); err != nil {
		return err
	}

	// Queue fixtures: missing payload, invalid JSON, unknown type, a valid
	// multibyte follow, and a follow whose state projection fails.
	queueData := func(eventID, payload string) error {
		if err := s.Redis.ZAdd(ctx, "twitch:follow-defense:queue", redis.Z{Score: float64(nowMs - 1000), Member: eventID}).Err(); err != nil {
			return err
		}
		return s.Redis.Set(ctx, "twitch:follow-defense:queue:data:"+eventID, payload, 0).Err()
	}
	if err := s.Redis.ZAdd(ctx, "twitch:follow-defense:queue", redis.Z{Score: float64(nowMs - 1000), Member: "missing-ñ"}).Err(); err != nil {
		return err
	}
	if err := queueData("invalid-😀", "{not-json"); err != nil {
		return err
	}
	unknownPayload, _ := json.Marshal(map[string]any{"type": "mystery", "payload": map[string]any{"channelID": queueChannel}})
	if err := queueData("unknown-ñ", string(unknownPayload)); err != nil {
		return err
	}
	followedAt := now.Add(-200 * time.Millisecond)
	okEvent := "follow-ok-ñ😀"
	okPayload, err := defenseFollowQueuePayload(okEvent, queueChannel, "login-ñ", "Canal Cola 😀", "viewer-ñ😀", "viewer_login", "Espectador 😀", followedAt)
	if err != nil {
		return err
	}
	if err := queueData(okEvent, string(okPayload)); err != nil {
		return err
	}
	failEvent := "follow-fail-ñ"
	failPayload, err := defenseFollowQueuePayload(failEvent, failChannel, "fallo-login", "Canal Fallo ñ", "viewer-fallo-ñ", "fallo_login", "Espectador Fallo", now.Add(-150*time.Millisecond))
	if err != nil {
		return err
	}
	if err := queueData(failEvent, string(failPayload)); err != nil {
		return err
	}
	if err := s.Redis.HSet(ctx, defenseFollowStateKey(failChannel), "bad", "type-ñ").Err(); err != nil {
		return err
	}

	// Summary with no streamer preferences is finalized without chat delivery.
	lockSummaryDoc, _ := json.Marshal(map[string]any{"id": "sum-lock-😀", "count": 7, "notBefore": nowMs - 1000, "attack": false})
	lockSummaryKey := "twitch:" + summaryLockChannel + ":follow-defense:summary"
	lockSummaryLockKey := "twitch:" + summaryLockChannel + ":follow-defense:summary-lock"
	if err := s.Redis.Set(ctx, lockSummaryKey, string(lockSummaryDoc), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, lockSummaryLockKey, "other-owner", time.Minute).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, "twitch:follow-defense:summaries", redis.Z{Score: float64(nowMs - 1000), Member: summaryLockChannel}).Err(); err != nil {
		return err
	}

	// Expiring attack mode with one tracked follow persists a durable attack log
	// and resets state/index/tracked keys.
	expireEvent := "attack-evt-ñ😀"
	expireState, _ := json.Marshal(map[string]any{
		"mode":                 "attack",
		"channelID":            expireChannel,
		"channelLogin":         "ataque-login",
		"channelName":          "Canal Ataque 😀",
		"modeStartedAt":        nowMs - 120_000,
		"burstStartedAt":       nowMs - 120_000,
		"expiresAt":            nowMs - 1000,
		"triggeredBy":          "threshold",
		"lastTransitionReason": "attack_threshold",
		"lastUpdatedAt":        nowMs - 120_000,
		"version":              "ver-ñ😀",
	})
	if err := s.Redis.Set(ctx, defenseFollowStateKey(expireChannel), string(expireState), 0).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, "twitch:follow-defense:active-channels", redis.Z{Score: float64(nowMs - 1000), Member: expireChannel}).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, "twitch:"+expireChannel+":follow-defense:tracked", redis.Z{Score: float64(nowMs - 119_000), Member: expireEvent}).Err(); err != nil {
		return err
	}
	expireFollow, _ := json.Marshal(map[string]any{
		"eventID":       expireEvent,
		"channelID":     expireChannel,
		"channelLogin":  "ataque-login",
		"channelName":   "Canal Ataque 😀",
		"followerID":    "viewer-ataque-ñ",
		"followerLogin": "ataque_viewer",
		"followerName":  "Espectador Ataque 😀",
		"followedAt":    defenseFollowISO(now.Add(-120 * time.Second)),
		"receivedAt":    nowMs - 119_000,
	})
	if err := s.Redis.Set(ctx, "twitch:"+expireChannel+":follow-defense:follow:"+expireEvent, string(expireFollow), time.Hour).Err(); err != nil {
		return err
	}

	// A single follow crossing the custom protection threshold records Spanish
	// protection state and exactly one announcement action.
	protectEvent := "protect-evt-ñ😀"
	protectFollowed := now.Add(-300 * time.Millisecond)
	protectPayload, err := defenseFollowQueuePayload(protectEvent, protectChannel, "protege-login", "Canal Protección 😀", "viewer-protege-ñ", "protege_viewer", "Espectador Protección 😀", protectFollowed)
	if err != nil {
		return err
	}
	if err := queueData(protectEvent, string(protectPayload)); err != nil {
		return err
	}

	runStart := time.Now().UTC()
	mainResult, err := defenseRunOK(ctx, s, customEnv, "follow-defense main pass")
	if err != nil {
		return err
	}
	runEnd := time.Now().UTC()
	if err := defenseRequireStringContains(mainResult.Stdout+mainResult.Stderr, "Follow defense worker lock acquired", "follow-defense acquired log"); err != nil {
		return err
	}
	if exists, err := s.Redis.Exists(ctx, lockKey).Result(); err != nil || exists != 0 {
		return fmt.Errorf("follow-defense lock not released after once pass: exists=%d err=%v", exists, err)
	}

	for _, eventID := range []string{"missing-ñ", "invalid-😀", "unknown-ñ", okEvent, lockProbeID, protectEvent} {
		if err := s.Redis.ZScore(ctx, "twitch:follow-defense:queue", eventID).Err(); err == nil {
			return fmt.Errorf("queue member %q was not acknowledged", eventID)
		} else if err != redis.Nil {
			return fmt.Errorf("queue member %q check: %w", eventID, err)
		}
		if exists, err := s.Redis.Exists(ctx, "twitch:follow-defense:queue:data:"+eventID).Result(); err != nil || exists != 0 {
			return fmt.Errorf("queue data %q remains: exists=%d err=%v", eventID, exists, err)
		}
	}

	// Valid follow payload is cached with native UTF-8 and recent score.
	payloadKey := "twitch:" + queueChannel + ":follow-defense:follow:" + okEvent
	payloadRaw, err := s.Redis.Get(ctx, payloadKey).Result()
	if err != nil {
		return fmt.Errorf("follow payload missing: %w", err)
	}
	var storedPayload map[string]any
	if err := json.Unmarshal([]byte(payloadRaw), &storedPayload); err != nil {
		return fmt.Errorf("stored follow JSON: %w", err)
	}
	if storedPayload["channelName"] != "Canal Cola 😀" || storedPayload["followerName"] != "Espectador 😀" || storedPayload["followerLogin"] != "viewer_login" {
		return fmt.Errorf("stored follow UTF-8 fields = %#v", storedPayload)
	}
	payloadTTL, err := s.Redis.TTL(ctx, payloadKey).Result()
	if err != nil || payloadTTL < 23*time.Hour || payloadTTL > 24*time.Hour+time.Minute {
		return fmt.Errorf("follow payload TTL = %s err=%v, want about 24h", payloadTTL, err)
	}
	recentScore, exists, err := defenseZScore(ctx, s.Redis, "twitch:"+queueChannel+":follow-defense:recent", okEvent)
	if err != nil || !exists || recentScore != float64(followedAt.UnixMilli()) {
		return fmt.Errorf("recent score = %v exists=%v err=%v, want %d", recentScore, exists, err, followedAt.UnixMilli())
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:"+queueChannel+":follow-defense:completed:"+okEvent).Result(); err != nil || exists != 0 {
		return fmt.Errorf("queue follow unexpectedly wrote durable receipt: exists=%d err=%v", exists, err)
	}

	// Failed projection stays durable with a +5s retry receipt and error log.
	failScore, exists, err := defenseZScore(ctx, s.Redis, "twitch:follow-defense:queue", failEvent)
	if err != nil || !exists {
		return fmt.Errorf("failed queue event lost retry receipt: exists=%v err=%v", exists, err)
	}
	if failScore < float64(runStart.UnixMilli()+4000) || failScore > float64(runEnd.UnixMilli()+6000) {
		return fmt.Errorf("failed queue event retry score = %.0f, want about +5s", failScore)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:follow-defense:queue:data:"+failEvent).Result(); err != nil || exists != 1 {
		return fmt.Errorf("failed queue data deleted: exists=%d err=%v", exists, err)
	}
	if err := defenseRequireStringContains(mainResult.Stdout+mainResult.Stderr, failEvent, "follow-defense retry log"); err != nil {
		return err
	}

	// Summary finalization behavior: free/preference-disabled summary cleared,
	// locked summary remains untouched.
	if exists, err := s.Redis.Exists(ctx, summaryKey).Result(); err != nil || exists != 0 {
		return fmt.Errorf("summary was not finalized: exists=%d err=%v", exists, err)
	}
	if _, exists, err := defenseZScore(ctx, s.Redis, "twitch:follow-defense:summaries", summaryChannel); err != nil || exists {
		return fmt.Errorf("finalized summary index remains: exists=%v err=%v", exists, err)
	}
	if exists, err := s.Redis.Exists(ctx, lockSummaryKey).Result(); err != nil || exists != 1 {
		return fmt.Errorf("locked summary was consumed: exists=%d err=%v", exists, err)
	}
	if got, err := s.Redis.Get(ctx, lockSummaryLockKey).Result(); err != nil || got != "other-owner" {
		return fmt.Errorf("summary lock changed: %q err=%v", got, err)
	}
	if _, exists, err := defenseZScore(ctx, s.Redis, "twitch:follow-defense:summaries", summaryLockChannel); err != nil || !exists {
		return fmt.Errorf("locked summary index removed: exists=%v err=%v", exists, err)
	}

	// Expired attack mode wrote one attack log and reset state, tracked, active.
	if exists, err := s.Redis.Exists(ctx, defenseFollowStateKey(expireChannel)).Result(); err != nil || exists != 0 {
		return fmt.Errorf("expired state remains: exists=%d err=%v", exists, err)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:"+expireChannel+":follow-defense:tracked").Result(); err != nil || exists != 0 {
		return fmt.Errorf("expired tracked remains: exists=%d err=%v", exists, err)
	}
	if _, exists, err := defenseZScore(ctx, s.Redis, "twitch:follow-defense:active-channels", expireChannel); err != nil || exists {
		return fmt.Errorf("expired active channel remains: exists=%v err=%v", exists, err)
	}
	attackLog, found, err := defenseFindOne(ctx, s.DB.Collection("follow_attack_logs"), bson.M{"targetChannelID": expireChannel})
	if err != nil || !found {
		return fmt.Errorf("expired attack log found=%v err=%v", found, err)
	}
	if attackLog["modeTriggered"] != "attack" || attackLog["triggeredBy"] != "threshold" || attackLog["isRaid"] != false || attackLog["isHateRaid"] != false {
		return fmt.Errorf("attack log fields = %#v", attackLog)
	}
	if total, _ := defenseNumber(attackLog["totalFollows"]); total != 1 {
		return fmt.Errorf("attack log totalFollows = %v, want 1", attackLog["totalFollows"])
	}
	tracked := defenseArray(attackLog["trackedFollows"])
	if len(tracked) != 1 {
		return fmt.Errorf("attack log trackedFollows = %#v", attackLog["trackedFollows"])
	} else if entry := defenseMap(tracked[0]); entry == nil || entry["eventID"] != expireEvent || entry["banned"] != false {
		return fmt.Errorf("attack log tracked entry = %#v", tracked[0])
	}

	// Protection transition state and announcement action.
	protectStateRaw, err := s.Redis.Get(ctx, defenseFollowStateKey(protectChannel)).Result()
	if err != nil {
		return fmt.Errorf("protection state missing: %w", err)
	}
	var protectState map[string]any
	if err := json.Unmarshal([]byte(protectStateRaw), &protectState); err != nil {
		return fmt.Errorf("protection state JSON: %w", err)
	}
	if protectState["mode"] != "protection" || protectState["channelName"] != "Canal Protección 😀" {
		return fmt.Errorf("protection state = %#v", protectState)
	}
	expiresAt, ok := defenseNumber(protectState["expiresAt"])
	if !ok || expiresAt < float64(runStart.UnixMilli()+59_000) || expiresAt > float64(runEnd.UnixMilli()+61_000) {
		return fmt.Errorf("protection expiresAt = %v", protectState["expiresAt"])
	}
	if score, exists, err := defenseZScore(ctx, s.Redis, "twitch:follow-defense:active-channels", protectChannel); err != nil || !exists || score != expiresAt {
		return fmt.Errorf("protection active score = %v exists=%v err=%v, want %v", score, exists, err, expiresAt)
	}
	if _, exists, err := defenseZScore(ctx, s.Redis, "twitch:"+protectChannel+":follow-defense:tracked", protectEvent); err != nil || !exists {
		return fmt.Errorf("protection tracked follow missing: exists=%v err=%v", exists, err)
	}
	announcement, found, err := defenseFindOne(ctx, s.DB.Collection("follow_defense_actions"), bson.M{"channelID": protectChannel, "kind": "announcement"})
	if err != nil || !found {
		return fmt.Errorf("protection announcement action found=%v err=%v", found, err)
	}
	const spanishProtection = "⚠️ ¡Avalancha de follows detectada! Protección de follows activada. Usa !defmode para activar el modo ataque."
	if announcement["mode"] != "protection" || announcement["message"] != spanishProtection || announcement["status"] != "pending" {
		return fmt.Errorf("protection announcement = %#v", announcement)
	}
	actionCount, err := s.DB.Collection("follow_defense_actions").CountDocuments(ctx, bson.M{"channelID": protectChannel})
	if err != nil || actionCount != 1 {
		return fmt.Errorf("protection action count = %d err=%v, want 1", actionCount, err)
	}

	// Replaying the same protection follow is idempotent (no second action and
	// no state rewrite).
	if err := queueData(protectEvent, string(protectPayload)); err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, nil, "follow-defense replay pass"); err != nil {
		return err
	}
	if rawAfter, err := s.Redis.Get(ctx, defenseFollowStateKey(protectChannel)).Result(); err != nil || rawAfter != protectStateRaw {
		return fmt.Errorf("replayed protection follow rewrote state: %q -> %q err=%v", protectStateRaw, rawAfter, err)
	}
	actionCount, err = s.DB.Collection("follow_defense_actions").CountDocuments(ctx, bson.M{"channelID": protectChannel})
	if err != nil || actionCount != 1 {
		return fmt.Errorf("replay created duplicate action: count=%d err=%v", actionCount, err)
	}

	// Release the summary lock and verify the same summary finalizes.
	if err := s.Redis.Del(ctx, lockSummaryLockKey).Err(); err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, nil, "follow-defense summary retry"); err != nil {
		return err
	}
	if exists, err := s.Redis.Exists(ctx, lockSummaryKey).Result(); err != nil || exists != 0 {
		return fmt.Errorf("unlocked summary not cleared: exists=%d err=%v", exists, err)
	}
	if _, exists, err := defenseZScore(ctx, s.Redis, "twitch:follow-defense:summaries", summaryLockChannel); err != nil || exists {
		return fmt.Errorf("unlocked summary index remains: exists=%v err=%v", exists, err)
	}

	// Retry the failed projection after its receipt becomes due.
	if err := s.Redis.Del(ctx, defenseFollowStateKey(failChannel)).Err(); err != nil {
		return err
	}
	if err := s.Redis.ZAdd(ctx, "twitch:follow-defense:queue", redis.Z{Score: float64(time.Now().UnixMilli() - 100), Member: failEvent}).Err(); err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, nil, "follow-defense retry pass"); err != nil {
		return err
	}
	if err := s.Redis.ZScore(ctx, "twitch:follow-defense:queue", failEvent).Err(); err != redis.Nil {
		return fmt.Errorf("retried follow remains queued: err=%v", err)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:follow-defense:queue:data:"+failEvent).Result(); err != nil || exists != 0 {
		return fmt.Errorf("retried follow data remains: exists=%d err=%v", exists, err)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:"+failChannel+":follow-defense:follow:"+failEvent).Result(); err != nil || exists != 1 {
		return fmt.Errorf("retried follow payload missing: exists=%d err=%v", exists, err)
	}
	if _, exists, err := defenseZScore(ctx, s.Redis, "twitch:"+failChannel+":follow-defense:recent", failEvent); err != nil || !exists {
		return fmt.Errorf("retried follow not recorded in recent: exists=%v err=%v", exists, err)
	}
	return nil
}
