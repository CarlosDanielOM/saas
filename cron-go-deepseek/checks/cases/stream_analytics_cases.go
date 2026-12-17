package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("stream-analytics", streamAnalyticsCase)
}

func streamAnalyticsCase(ctx context.Context, s *lab.Suite) error {
	if err := streamAnalyticsDryRunCase(ctx, s); err != nil {
		return err
	}
	if err := streamAnalyticsIdleAndStaleBoardCase(ctx, s); err != nil {
		return err
	}
	if err := streamAnalyticsLockContentionCase(ctx, s); err != nil {
		return err
	}
	return streamAnalyticsReconciliationCase(ctx, s)
}

func streamAnalyticsRequireConfig(ctx context.Context, s *lab.Suite, env map[string]string, want map[string]any, label string) error {
	res, err := s.RunDryRun(ctx, env)
	if err != nil {
		return fmt.Errorf("%s: framework error: %w", label, err)
	}
	if err := streamRequireOK(res, nil, label); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, label+" stdout"); err != nil {
		return err
	}
	payload, err := streamParseJSONObject(res.Stdout)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := streamRequireStringField(payload, "worker", "stream_analytics", label); err != nil {
		return err
	}
	if err := streamRequireStringField(payload, "message", "Dry run mode - resolved configuration", label); err != nil {
		return err
	}
	config := streamMap(payload["config"])
	if config == nil {
		return fmt.Errorf("%s: config is not an object: %#v", label, payload["config"])
	}
	for key, expected := range want {
		switch typed := expected.(type) {
		case string:
			if err := streamRequireStringField(config, key, typed, label); err != nil {
				return err
			}
		case bool:
			if err := streamRequireBoolField(config, key, typed, label); err != nil {
				return err
			}
		case int64:
			if err := streamRequireIntField(config, key, typed, label); err != nil {
				return err
			}
		case float64:
			got, ok := streamFloat(config[key])
			if !ok || got != typed {
				return fmt.Errorf("%s: config.%s = %#v, want %v", label, key, config[key], typed)
			}
		default:
			return fmt.Errorf("%s: unsupported expected type for %s: %T", label, key, expected)
		}
	}
	exists, err := s.Redis.Exists(ctx, streamAnalyticsLockKey).Result()
	if err != nil {
		return fmt.Errorf("%s: redis exists lock: %w", label, err)
	}
	if exists != 0 {
		return fmt.Errorf("%s: dry-run created the worker lock", label)
	}
	return nil
}

func streamAnalyticsDryRunCase(ctx context.Context, s *lab.Suite) error {
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 0, "stream-analytics dry-run baseline"); err != nil {
		return err
	}
	defaultWant := map[string]any{
		"intervalMs":     int64(300000),
		"runOnStart":     true,
		"runOnce":        true,
		"dryRun":         true,
		"lockKey":        streamAnalyticsLockKey,
		"lockTtlSeconds": int64(900),
		"lockRetryMs":    int64(10000),
		"nodeEnv":        "production",
	}
	if err := streamAnalyticsRequireConfig(ctx, s, nil, defaultWant, "stream-analytics dry-run defaults"); err != nil {
		return err
	}
	lockKey := "lock:ñandú-漢字-😀-combining-e\u0301"
	customEnv := map[string]string{
		"STREAM_ANALYTICS_INTERVAL_MS":                  "1",
		"STREAM_ANALYTICS_RUN_ON_START":                 "false",
		"STREAM_ANALYTICS_WORKER_LOCK_KEY":              lockKey,
		"STREAM_ANALYTICS_WORKER_LOCK_TTL_SECONDS":      "1",
		"STREAM_ANALYTICS_WORKER_LOCK_RETRY_MS":         "1",
		"STREAM_ANALYTICS_CACHED_LIVE_BOARD_MAX_AGE_MS": "1",
	}
	customWant := map[string]any{
		"intervalMs":     int64(60000),
		"runOnStart":     false,
		"runOnce":        true,
		"dryRun":         true,
		"lockKey":        lockKey,
		"lockTtlSeconds": int64(120),
		"lockRetryMs":    int64(2000),
		"nodeEnv":        "production",
	}
	if err := streamAnalyticsRequireConfig(ctx, s, customEnv, customWant, "stream-analytics dry-run clamps"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 0, "stream-analytics dry-run writes"); err != nil {
		return err
	}
	return nil
}

func streamAnalyticsIdleAndStaleBoardCase(ctx context.Context, s *lab.Suite) error {
	if err := s.Redis.Set(ctx, "stream:sentinel", "sentinel-é😀", 0).Err(); err != nil {
		return fmt.Errorf("seed sentinel: %w", err)
	}
	res, err := s.RunOnceWithTimeout(ctx, nil, 20*time.Second)
	if err != nil {
		return fmt.Errorf("stream-analytics idle run: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "stream-analytics idle run"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "stream-analytics idle stdout"); err != nil {
		return err
	}
	if err := streamRequireContains(res.Stdout, "Stream analytics worker initialized", "stream-analytics initialization log"); err != nil {
		return err
	}
	if err := streamRequireContains(res.Stdout, "Running stream analytics snapshot tick", "stream-analytics snapshot log"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 0, "stream-analytics idle no sessions"); err != nil {
		return err
	}
	exists, err := s.Redis.Exists(ctx, streamAnalyticsLockKey).Result()
	if err != nil {
		return fmt.Errorf("check released lock: %w", err)
	}
	if exists != 0 {
		return errors.New("stream-analytics idle run left its worker lock behind")
	}
	sentinel, err := s.Redis.Get(ctx, "stream:sentinel").Result()
	if err != nil {
		return fmt.Errorf("read sentinel: %w", err)
	}
	if sentinel != "sentinel-é😀" {
		return fmt.Errorf("sentinel changed to %q", sentinel)
	}

	now := time.Now().UTC()
	staleFetched := now.Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	staleBoard := []map[string]any{{
		"channelID": "streamfixture-stale-9101",
		"channel":   "Canal Ñandú 漢字 😀",
		"streamId":  "987654321",
		"title":     "private title",
		"gameName":  "private game",
		"viewers":   "42",
		"startedAt": now.Add(-3 * time.Hour).Format("2006-01-02T15:04:05.000Z"),
		"fetchedAt": staleFetched,
		"planTier":  "premium",
	}}
	encoded, err := json.Marshal(staleBoard)
	if err != nil {
		return fmt.Errorf("encode stale board: %w", err)
	}
	if err := s.Redis.Set(ctx, streamLiveBoardCacheKey, string(encoded), 0).Err(); err != nil {
		return fmt.Errorf("seed stale live board: %w", err)
	}
	staleEnv := map[string]string{
		"STREAM_ANALYTICS_CACHED_LIVE_BOARD_MAX_AGE_MS": "30000",
		"STREAM_ANALYTICS_INTERVAL_MS":                  "60000",
	}
	res, err = s.RunOnceWithTimeout(ctx, staleEnv, 20*time.Second)
	if err != nil {
		return fmt.Errorf("stream-analytics stale board: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "stream-analytics stale board"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 0, "stream-analytics stale board must not create sessions"); err != nil {
		return err
	}
	rawBoard, err := s.Redis.Get(ctx, streamLiveBoardCacheKey).Result()
	if err != nil {
		return fmt.Errorf("read live board cache: %w", err)
	}
	if rawBoard != string(encoded) {
		return fmt.Errorf("stale live board cache changed: %q", rawBoard)
	}
	exists, err = s.Redis.Exists(ctx, streamAnalyticsLockKey).Result()
	if err != nil {
		return fmt.Errorf("check released lock after stale run: %w", err)
	}
	if exists != 0 {
		return errors.New("stale-board run left its worker lock behind")
	}
	return nil
}

func streamAnalyticsLockContentionCase(ctx context.Context, s *lab.Suite) error {
	const otherOwner = "fixture-other-owner-😀"
	if err := s.Redis.Set(ctx, streamAnalyticsLockKey, otherOwner, 3500*time.Millisecond).Err(); err != nil {
		return fmt.Errorf("seed contended lock: %w", err)
	}
	env := map[string]string{
		"STREAM_ANALYTICS_WORKER_LOCK_RETRY_MS": "2000",
		"STREAM_ANALYTICS_INTERVAL_MS":          "60000",
	}
	started := time.Now()
	res, err := s.RunOnceWithTimeout(ctx, env, 20*time.Second)
	elapsed := time.Since(started)
	if err != nil {
		return fmt.Errorf("stream-analytics lock contention: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "stream-analytics lock contention"); err != nil {
		return err
	}
	if elapsed < 1800*time.Millisecond {
		return fmt.Errorf("stream-analytics lock contention returned too quickly (%s); worker did not wait", elapsed)
	}
	if err := streamRequireUTF8(res.Stdout, "stream-analytics contention stdout"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stderr, "stream-analytics contention stderr"); err != nil {
		return err
	}
	if err := streamRequireContains(res.Stderr, "Another stream analytics worker is active. Waiting for lock.", "stream-analytics contention warning"); err != nil {
		return err
	}
	exists, err := s.Redis.Exists(ctx, streamAnalyticsLockKey).Result()
	if err != nil {
		return fmt.Errorf("check lock after contention: %w", err)
	}
	if exists != 0 {
		return errors.New("stream-analytics contention run left the worker lock behind")
	}
	return nil
}

func streamAnalyticsReconciliationCase(ctx context.Context, s *lab.Suite) error {
	const (
		channelID     = "910010"
		adminID       = "910011"
		adminName     = "FixtureMod😀"
		leasedChannel = "910020"
	)
	adminLower := strings.ToLower(adminName)
	if err := streamInsert(ctx, s, streamAdminsCollection, bson.M{
		"channelID":   channelID,
		"adminID":     adminID,
		"adminName":   adminName,
		"actived":     true,
		"permissions": bson.A{"*"},
	}, "seed admin"); err != nil {
		return err
	}
	started := time.Now().UTC()
	if err := streamInsert(ctx, s, streamOpsReconciliationsCollection, bson.M{
		"_id":           channelID,
		"revision":      int32(3),
		"pending":       true,
		"nextAttemptAt": started.Add(-2 * time.Minute),
	}, "seed reconciliation"); err != nil {
		return err
	}
	leasedUntil := started.Add(10 * time.Minute).Truncate(time.Millisecond)
	if err := streamInsert(ctx, s, streamOpsReconciliationsCollection, bson.M{
		"_id":           leasedChannel,
		"revision":      int32(7),
		"pending":       true,
		"nextAttemptAt": started.Add(-3 * time.Minute),
		"leaseToken":    "other-owner-token",
		"leaseUntil":    leasedUntil,
	}, "seed leased reconciliation"); err != nil {
		return err
	}
	env := map[string]string{"STREAM_ANALYTICS_INTERVAL_MS": "60000"}
	res, err := s.RunOnceWithTimeout(ctx, env, 20*time.Second)
	finished := time.Now().UTC()
	if err != nil {
		return fmt.Errorf("stream-analytics reconciliation: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "stream-analytics reconciliation"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "stream-analytics reconciliation stdout"); err != nil {
		return err
	}
	recon, err := streamRequireFound(ctx, s, streamOpsReconciliationsCollection, bson.M{"_id": channelID}, "stream-analytics reconciliation state")
	if err != nil {
		return err
	}
	if err := streamRequireBoolField(recon, "pending", true, "reconciliation remains pending"); err != nil {
		return err
	}
	if err := streamRequireIntField(recon, "revision", 3, "reconciliation revision"); err != nil {
		return err
	}
	lastError := streamStringValue(recon["lastError"])
	if err := streamRequireContains(lastError, "editors: Twitch account "+channelID+" not found", "reconciliation lastError"); err != nil {
		return err
	}
	if err := streamRequireContains(lastError, "stream: Twitch account "+channelID+" not found", "reconciliation stream failure"); err != nil {
		return err
	}
	if err := streamRequireUTF8(lastError, "reconciliation lastError UTF-8"); err != nil {
		return err
	}
	nextAttempt := recon["nextAttemptAt"]
	nextTime, ok := streamTime(nextAttempt)
	if !ok {
		return fmt.Errorf("reconciliation nextAttemptAt is not a date: %#v", nextAttempt)
	}
	if nextTime.Before(started.Add(55*time.Second)) || nextTime.After(finished.Add(70*time.Second)) {
		return fmt.Errorf("reconciliation nextAttemptAt = %s, want about now+60s (started %s, finished %s)", nextTime, started, finished)
	}
	if err := streamRequireNilField(recon, "leaseToken", "reconciliation leaseToken"); err != nil {
		return err
	}
	if err := streamRequireNilField(recon, "leaseUntil", "reconciliation leaseUntil"); err != nil {
		return err
	}

	receipt, err := streamRequireFound(ctx, s, streamOpsReceiptsCollection, bson.M{"_id": "reauth:" + channelID + ":3"}, "stream-analytics receipt")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(receipt, "channelID", channelID, "receipt channelID"); err != nil {
		return err
	}
	if _, ok := streamTime(receipt["expiresAt"]); !ok {
		return fmt.Errorf("receipt expiresAt is not a date: %#v", receipt["expiresAt"])
	}
	steps := streamMap(receipt["steps"])
	if steps == nil {
		return fmt.Errorf("receipt steps is not an object: %#v", receipt["steps"])
	}
	adminsStep := streamMap(steps["admins"])
	if adminsStep == nil {
		return fmt.Errorf("receipt missing admins step: %#v", steps)
	}
	if err := streamRequireStringField(adminsStep, "status", "completed", "receipt admins status"); err != nil {
		return err
	}
	if _, ok := streamTime(adminsStep["at"]); !ok {
		return fmt.Errorf("receipt admins.at is not a date: %#v", adminsStep["at"])
	}
	editorsStep := streamMap(steps["editors"])
	if editorsStep == nil {
		return fmt.Errorf("receipt missing editors step: %#v", steps)
	}
	if err := streamRequireStringField(editorsStep, "status", "failed", "receipt editors status"); err != nil {
		return err
	}
	editorsReason := streamStringValue(editorsStep["reason"])
	if err := streamRequireContains(editorsReason, "Twitch account "+channelID+" not found", "receipt editors reason"); err != nil {
		return err
	}
	if _, ok := streamTime(editorsStep["at"]); !ok {
		return fmt.Errorf("receipt editors.at is not a date: %#v", editorsStep["at"])
	}
	if _, exists := steps["stream"]; exists {
		return fmt.Errorf("receipt unexpectedly recorded a stream step on auth lookup error: %#v", steps["stream"])
	}

	leased, err := streamRequireFound(ctx, s, streamOpsReconciliationsCollection, bson.M{"_id": leasedChannel}, "leased reconciliation state")
	if err != nil {
		return err
	}
	if err := streamRequireBoolField(leased, "pending", true, "leased reconciliation pending"); err != nil {
		return err
	}
	if err := streamRequireStringField(leased, "leaseToken", "other-owner-token", "leased reconciliation token"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(leased["leaseUntil"], leasedUntil, "leased reconciliation expiry"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamOpsReceiptsCollection, bson.M{"_id": "reauth:" + leasedChannel + ":7"}, 0, "leased reconciliation receipt"); err != nil {
		return err
	}

	isAdmin, err := s.Redis.SIsMember(ctx, fmt.Sprintf("twitch:%s:admins", channelID), adminLower).Result()
	if err != nil {
		return fmt.Errorf("read admin cache set: %w", err)
	}
	if !isAdmin {
		return fmt.Errorf("admin login %q missing from twitch:%s:admins", adminLower, channelID)
	}
	isAdminID, err := s.Redis.SIsMember(ctx, fmt.Sprintf("twitch:%s:admins:ids", channelID), adminID).Result()
	if err != nil {
		return fmt.Errorf("read admin id cache set: %w", err)
	}
	if !isAdminID {
		return fmt.Errorf("admin id %q missing from twitch:%s:admins:ids", adminID, channelID)
	}
	detail, err := s.Redis.HGetAll(ctx, fmt.Sprintf("twitch:%s:admins:%s", channelID, adminID)).Result()
	if err != nil {
		return fmt.Errorf("read admin detail hash: %w", err)
	}
	if detail["adminName"] != adminLower || detail["channelID"] != channelID || detail["actived"] != "true" {
		return fmt.Errorf("admin detail hash = %#v", detail)
	}
	if detail["permissions"] != `["*"]` {
		return fmt.Errorf("admin detail permissions = %q, want %q", detail["permissions"], `["*"]`)
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 0, "stream-analytics reconciliation must not create sessions"); err != nil {
		return err
	}
	exists, err := s.Redis.Exists(ctx, streamAnalyticsLockKey).Result()
	if err != nil {
		return fmt.Errorf("check lock after reconciliation: %w", err)
	}
	if exists != 0 {
		return errors.New("stream-analytics reconciliation left the worker lock behind")
	}
	return streamAnalyticsReconciliationSuccessCase(ctx, s)
}

func streamAnalyticsReconciliationSuccessCase(ctx context.Context, s *lab.Suite) error {
	const (
		channelID = "910030"
		adminID   = "910031"
		adminName = "SuccessMod😀é"
	)
	adminLower := strings.ToLower(adminName)
	if err := streamInsert(ctx, s, streamUsersCollection, bson.M{
		"_id":       bson.NewObjectID(),
		"name":      "Disabled 漢字 😀",
		"plan_tier": "free",
		"accounts": bson.A{bson.M{
			"type":            "twitch",
			"id":              channelID,
			"name":            "Disabled 漢字 😀",
			"account_role":    "broadcaster",
			"actived":         false,
			"has_permissions": false,
			"chat_enabled":    false,
		}},
	}, "seed disabled reconciliation account"); err != nil {
		return err
	}
	// Block the plan-cache write so account sync does not publish this disabled
	// streamer to the live-stream lookup set (which would require Twitch).
	fenceKey := fmt.Sprintf("twitch:%s:ai:credits:plan-version", channelID)
	if err := s.Redis.Set(ctx, fenceKey, "9999999999999:fixture-fence", 0).Err(); err != nil {
		return fmt.Errorf("seed plan cache fence: %w", err)
	}
	if err := streamInsert(ctx, s, streamAdminsCollection, bson.M{
		"channelID":   channelID,
		"adminID":     adminID,
		"adminName":   adminName,
		"actived":     true,
		"permissions": bson.A{"*"},
	}, "seed success admin"); err != nil {
		return err
	}
	now := time.Now().UTC()
	if err := streamInsert(ctx, s, streamOpsReconciliationsCollection, bson.M{
		"_id":           channelID,
		"revision":      int32(4),
		"pending":       true,
		"nextAttemptAt": now.Add(-time.Minute),
	}, "seed success reconciliation"); err != nil {
		return err
	}
	res, err := s.RunOnceWithTimeout(ctx, map[string]string{"STREAM_ANALYTICS_INTERVAL_MS": "60000"}, 20*time.Second)
	if err != nil {
		return fmt.Errorf("stream-analytics reconciliation success: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "stream-analytics reconciliation success"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "stream-analytics reconciliation success stdout"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stderr, "stream-analytics reconciliation success stderr"); err != nil {
		return err
	}
	if strings.Contains(res.Stderr, "Failed to get Twitch app token") || strings.Contains(res.Stderr, "Failed fetching live streams") {
		return fmt.Errorf("stream-analytics reconciliation success attempted Twitch: %q", streamClip(res.Stderr))
	}
	recon, err := streamRequireFound(ctx, s, streamOpsReconciliationsCollection, bson.M{"_id": channelID}, "success reconciliation state")
	if err != nil {
		return err
	}
	if err := streamRequireBoolField(recon, "pending", false, "success reconciliation pending"); err != nil {
		return err
	}
	if err := streamRequireIntField(recon, "revision", 4, "success reconciliation revision"); err != nil {
		return err
	}
	if err := streamRequireNilField(recon, "lastError", "success reconciliation lastError"); err != nil {
		return err
	}
	if err := streamRequireNilField(recon, "leaseToken", "success reconciliation leaseToken"); err != nil {
		return err
	}
	receipt, err := streamRequireFound(ctx, s, streamOpsReceiptsCollection, bson.M{"_id": "reauth:" + channelID + ":4"}, "success reconciliation receipt")
	if err != nil {
		return err
	}
	steps := streamMap(receipt["steps"])
	if steps == nil {
		return fmt.Errorf("success receipt steps missing: %#v", receipt["steps"])
	}
	adminsStep := streamMap(steps["admins"])
	if adminsStep == nil || streamStringValue(adminsStep["status"]) != "completed" {
		return fmt.Errorf("success receipt admins step = %#v", steps["admins"])
	}
	for _, stepName := range []string{"editors", "stream"} {
		step := streamMap(steps[stepName])
		if step == nil {
			return fmt.Errorf("success receipt missing %s step: %#v", stepName, steps)
		}
		if err := streamRequireStringField(step, "status", "skipped", "success receipt "+stepName+" status"); err != nil {
			return err
		}
		if got := streamStringValue(step["reason"]); got != "account_deactivated" {
			return fmt.Errorf("success receipt %s reason = %q, want account_deactivated", stepName, got)
		}
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 0, "success reconciliation no sessions"); err != nil {
		return err
	}
	isAdmin, err := s.Redis.SIsMember(ctx, fmt.Sprintf("twitch:%s:admins", channelID), adminLower).Result()
	if err != nil {
		return fmt.Errorf("read success admin cache: %w", err)
	}
	if !isAdmin {
		return fmt.Errorf("admin %q missing from success reconciliation cache", adminLower)
	}
	exists, err := s.Redis.Exists(ctx, streamAnalyticsLockKey).Result()
	if err != nil {
		return fmt.Errorf("check success lock: %w", err)
	}
	if exists != 0 {
		return errors.New("stream-analytics reconciliation success left the worker lock behind")
	}
	return nil
}
