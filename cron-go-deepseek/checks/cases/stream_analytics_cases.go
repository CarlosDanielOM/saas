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
	if err := streamAnalyticsReconciliationCase(ctx, s); err != nil {
		return err
	}
	if err := streamAnalyticsCachedBoardHistoricalSessionCase(ctx, s); err != nil {
		return err
	}
	return streamAnalyticsDomainLiveSessionReplayCase(ctx, s)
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
	if err := streamAnalyticsRequireNoTwitchAttempt(res.Stderr, "stream-analytics reconciliation success"); err != nil {
		return err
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

func streamAnalyticsRequireNoTwitchAttempt(stderr, label string) error {
	if strings.Contains(stderr, "Failed to get Twitch app token") || strings.Contains(stderr, "Failed fetching live streams") {
		return fmt.Errorf("%s attempted Twitch: %q", label, streamClip(stderr))
	}
	return nil
}

func streamAnalyticsRequireBSONInt32Field(doc map[string]any, key string, want int32, label string) error {
	got, ok := doc[key].(int32)
	if !ok {
		return fmt.Errorf("%s: %s BSON type = %T (%#v), want int32", label, key, doc[key], doc[key])
	}
	if got != want {
		return fmt.Errorf("%s: %s = %d, want %d", label, key, got, want)
	}
	return nil
}

func streamAnalyticsRequireDateField(doc map[string]any, key, label string) (time.Time, error) {
	value, ok := streamTime(doc[key])
	if !ok {
		return time.Time{}, fmt.Errorf("%s: %s is not a BSON date: %#v", label, key, doc[key])
	}
	return value, nil
}

func streamAnalyticsCachedBoardHistoricalSessionCase(ctx context.Context, s *lab.Suite) error {
	const (
		channelID     = "910040"
		oldStreamID   = "910040001"
		newerStreamID = "910040002"
		channelName   = "Canal Ñandú 漢字 😀"
	)
	if err := streamRequireUTF8(channelName, "historical fixture channel UTF-8"); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	oldStarted := now.Add(-2 * time.Hour)
	newerStarted := oldStarted.Add(90 * time.Minute)
	newerEnded := now.Add(-20 * time.Minute)
	if err := streamInsert(ctx, s, streamSessionsCollection, bson.M{
		"_id":                         bson.NewObjectID(),
		"channelID":                   channelID,
		"channel":                     "Newer Stream 漢字",
		"stream_id":                   newerStreamID,
		"started_at":                  newerStarted,
		"ended_at":                    newerEnded,
		"status":                      "offline",
		"peak_viewers":                int32(5),
		"average_viewers":             int32(3),
		"sample_count":                int32(1),
		"sample_total_viewers":        int32(5),
		"duration_minutes":            int32(10),
		"follows":                     int32(0),
		"subs":                        int32(0),
		"bits":                        int32(0),
		"donations":                   int32(0),
		"messages":                    int32(0),
		"commands":                    int32(0),
		"applied_domain_event_keys":   bson.A{},
		"offline_summary_enqueued_at": nil,
		"offline_clips_completed_at":  nil,
		"last_seen_live_at":           nil,
		"consecutive_offline_checks":  int32(0),
		"created_at":                  oldStarted.Add(-time.Hour),
		"updated_at":                  newerEnded,
	}, "seed newer historical session"); err != nil {
		return err
	}
	env := map[string]string{
		"STREAM_ANALYTICS_INTERVAL_MS":                  "60000",
		"STREAM_ANALYTICS_CACHED_LIVE_BOARD_MAX_AGE_MS": "60000",
	}
	seedBoard := func() error {
		fetched := time.Now().UTC().Truncate(time.Millisecond)
		board := []map[string]any{{
			"channelID": channelID,
			"channel":   channelName,
			"streamId":  oldStreamID,
			"title":     "private title",
			"gameName":  "private game",
			"viewers":   "42",
			"startedAt": oldStarted.Format("2006-01-02T15:04:05.000Z"),
			"fetchedAt": fetched.Format("2006-01-02T15:04:05.000Z"),
			"planTier":  "premium",
		}}
		encoded, err := json.Marshal(board)
		if err != nil {
			return fmt.Errorf("encode historical live board: %w", err)
		}
		if err := s.Redis.Set(ctx, streamLiveBoardCacheKey, string(encoded), 0).Err(); err != nil {
			return fmt.Errorf("seed historical live board: %w", err)
		}
		return nil
	}
	if err := seedBoard(); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, 1, "historical session baseline"); err != nil {
		return err
	}
	firstStarted := time.Now().UTC()
	res, err := s.RunOnceWithTimeout(ctx, env, 20*time.Second)
	firstFinished := time.Now().UTC()
	if err != nil {
		return fmt.Errorf("stream-analytics historical insert: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "stream-analytics historical insert"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "stream-analytics historical insert stdout"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stderr, "stream-analytics historical insert stderr"); err != nil {
		return err
	}
	if err := streamAnalyticsRequireNoTwitchAttempt(res.Stderr, "stream-analytics historical insert"); err != nil {
		return err
	}
	if err := streamRequireContains(res.Stdout, "Recovered live stream sessions from cached live board", "stream-analytics historical recovered log"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, 2, "historical session inserted count"); err != nil {
		return err
	}
	historical, err := streamRequireFound(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID, "stream_id": oldStreamID}, "inserted historical session")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(historical, "status", "orphaned", "historical session status"); err != nil {
		return err
	}
	if err := streamRequireStringField(historical, "closure_source", "superseded", "historical session closure_source"); err != nil {
		return err
	}
	if err := streamRequireStringField(historical, "channel", channelName, "historical session channel UTF-8"); err != nil {
		return err
	}
	if err := streamRequireUTF8(streamStringValue(historical["channel"]), "historical session channel UTF-8"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(historical["started_at"], oldStarted, "historical session started_at"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(historical["ended_at"], newerStarted, "historical session ended_at"); err != nil {
		return err
	}
	if err := streamAnalyticsRequireBSONInt32Field(historical, "duration_minutes", 90, "historical session duration_minutes"); err != nil {
		return err
	}
	for _, field := range []string{"peak_viewers", "average_viewers", "sample_count", "sample_total_viewers", "follows", "subs", "bits", "donations", "messages", "commands"} {
		if err := streamAnalyticsRequireBSONInt32Field(historical, field, 0, "historical session "+field); err != nil {
			return err
		}
	}
	createdBefore, err := streamAnalyticsRequireDateField(historical, "created_at", "historical session created_at")
	if err != nil {
		return err
	}
	updatedBefore, err := streamAnalyticsRequireDateField(historical, "updated_at", "historical session updated_at")
	if err != nil {
		return err
	}
	if createdBefore.Before(firstStarted.Add(-500*time.Millisecond)) || createdBefore.After(firstFinished.Add(500*time.Millisecond)) {
		return fmt.Errorf("historical session created_at = %s outside run window %s..%s", createdBefore, firstStarted, firstFinished)
	}
	if updatedBefore.Before(createdBefore) || updatedBefore.Before(firstStarted.Add(-500*time.Millisecond)) || updatedBefore.After(firstFinished.Add(500*time.Millisecond)) {
		return fmt.Errorf("historical session updated_at = %s outside expected window (created %s, run %s..%s)", updatedBefore, createdBefore, firstStarted, firstFinished)
	}

	if err := seedBoard(); err != nil {
		return err
	}
	res, err = s.RunOnceWithTimeout(ctx, env, 20*time.Second)
	if err != nil {
		return fmt.Errorf("stream-analytics historical replay: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "stream-analytics historical replay"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "stream-analytics historical replay stdout"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stderr, "stream-analytics historical replay stderr"); err != nil {
		return err
	}
	if err := streamAnalyticsRequireNoTwitchAttempt(res.Stderr, "stream-analytics historical replay"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, 2, "historical session replay count"); err != nil {
		return err
	}
	historicalAfter, err := streamRequireFound(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID, "stream_id": oldStreamID}, "replayed historical session")
	if err != nil {
		return err
	}
	createdAfter, err := streamAnalyticsRequireDateField(historicalAfter, "created_at", "historical replay created_at")
	if err != nil {
		return err
	}
	if !createdAfter.Equal(createdBefore) {
		return fmt.Errorf("historical replay rewrote created_at: before %s after %s", createdBefore, createdAfter)
	}
	updatedAfter, err := streamAnalyticsRequireDateField(historicalAfter, "updated_at", "historical replay updated_at")
	if err != nil {
		return err
	}
	if !updatedAfter.After(updatedBefore) {
		return fmt.Errorf("historical replay did not refresh updated_at: before %s after %s", updatedBefore, updatedAfter)
	}
	exists, err := s.Redis.Exists(ctx, streamAnalyticsLockKey).Result()
	if err != nil {
		return fmt.Errorf("check historical lock: %w", err)
	}
	if exists != 0 {
		return errors.New("stream-analytics historical fixture left the worker lock behind")
	}
	return nil
}

func streamAnalyticsDomainLiveSessionReplayCase(ctx context.Context, s *lab.Suite) error {
	const (
		channelID   = "910050"
		streamID    = "910050001"
		adminID     = "910051"
		adminName   = "LiveMod😀é"
		login       = "LiveLogin😀漢字"
		displayName = "Live Streamer 漢字 😀"
	)
	userID := bson.NewObjectID()
	eventID := bson.NewObjectID()
	ownerID := userID.Hex()
	eventKey := "twitch:stream.started:fixture-live-😀-é:1"
	sourceEventID := "evt-live-😀-1"
	now := time.Now().UTC().Truncate(time.Millisecond)
	startedISO := now.Format("2006-01-02T15:04:05.000Z")
	expiresAt := now.Add(24 * time.Hour)
	if err := streamInsert(ctx, s, streamUsersCollection, bson.M{
		"_id":       userID,
		"name":      displayName,
		"plan_tier": "premium",
		"accounts": bson.A{bson.M{
			"type":            "twitch",
			"id":              channelID,
			"name":            displayName,
			"account_role":    "broadcaster",
			"actived":         false,
			"has_permissions": false,
			"chat_enabled":    false,
		}},
	}, "seed live session user"); err != nil {
		return err
	}
	if err := streamInsert(ctx, s, streamAdminsCollection, bson.M{
		"channelID":   channelID,
		"adminID":     adminID,
		"adminName":   adminName,
		"actived":     true,
		"permissions": bson.A{"*"},
	}, "seed live session admin"); err != nil {
		return err
	}
	payload := bson.M{
		"subscription": bson.M{
			"id":      "sub-live-😀",
			"type":    "stream.online",
			"version": "1",
			"condition": bson.M{
				"broadcaster_user_id": channelID,
			},
		},
		"event": bson.M{
			"id":                     streamID,
			"broadcaster_user_id":    channelID,
			"broadcaster_user_login": login,
			"broadcaster_user_name":  displayName,
			"started_at":             startedISO,
		},
	}
	metadata := bson.M{
		"originalEventType":   "stream.online",
		"messageTimestamp":    startedISO,
		"subscriptionID":      "sub-live-😀",
		"subscriptionVersion": "1",
	}
	document := streamDomainEventDocument(eventID, ownerID, channelID, streamID, eventKey, sourceEventID,
		"stream.started", "channel", now, now, expiresAt, payload, metadata)
	document["subject"] = bson.M{
		"provider": "twitch",
		"kind":     "streaming-account",
		"id":       channelID,
	}
	if err := streamInsert(ctx, s, streamDomainEventsCollection, document, "seed live session domain event"); err != nil {
		return err
	}
	env := map[string]string{
		"GROWTH_HMAC_KEY":               "stream-fixture-hmac-key-00000000000000000000",
		"DOMAIN_EVENTS_WAKEUPS_ENABLED": "false",
	}
	run := func(label string) (lab.Result, error) {
		res, err := s.RunWorkerWithTimeout(ctx, "domain-events", env, 30*time.Second)
		if err != nil {
			return res, fmt.Errorf("%s: framework error: %w", label, err)
		}
		if err := streamRequireOK(res, nil, label); err != nil {
			return res, err
		}
		if err := streamRequireUTF8(res.Stdout, label+" stdout"); err != nil {
			return res, err
		}
		if err := streamRequireUTF8(res.Stderr, label+" stderr"); err != nil {
			return res, err
		}
		if err := streamAnalyticsRequireNoTwitchAttempt(res.Stderr, label); err != nil {
			return res, err
		}
		return res, nil
	}
	firstStarted := time.Now().UTC()
	if _, err := run("domain-events live session insert"); err != nil {
		return err
	}
	firstFinished := time.Now().UTC()
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, 1, "live session inserted count"); err != nil {
		return err
	}
	session, err := streamRequireFound(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, "inserted live session")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(session, "stream_id", streamID, "live session stream_id"); err != nil {
		return err
	}
	if err := streamRequireStringField(session, "status", "live", "live session status"); err != nil {
		return err
	}
	if err := streamRequireNilField(session, "ended_at", "live session ended_at"); err != nil {
		return err
	}
	if err := streamRequireStringField(session, "channel", login, "live session channel UTF-8"); err != nil {
		return err
	}
	if err := streamRequireUTF8(streamStringValue(session["channel"]), "live session channel UTF-8"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(session["started_at"], now, "live session started_at"); err != nil {
		return err
	}
	for _, field := range []string{"peak_viewers", "average_viewers", "sample_count", "sample_total_viewers", "duration_minutes", "follows", "subs", "bits", "donations", "messages", "commands"} {
		if err := streamAnalyticsRequireBSONInt32Field(session, field, 0, "live session "+field); err != nil {
			return err
		}
	}
	if err := streamAnalyticsRequireBSONInt32Field(session, "consecutive_offline_checks", 0, "live session consecutive_offline_checks"); err != nil {
		return err
	}
	applied := streamArray(session["applied_domain_event_keys"])
	if len(applied) != 1 || streamStringValue(applied[0]) != eventKey {
		return fmt.Errorf("live session applied_domain_event_keys = %#v, want [%q]", applied, eventKey)
	}
	if err := streamRequireUTF8(streamStringValue(applied[0]), "live session applied key UTF-8"); err != nil {
		return err
	}
	createdBefore, err := streamAnalyticsRequireDateField(session, "created_at", "live session created_at")
	if err != nil {
		return err
	}
	updatedBefore, err := streamAnalyticsRequireDateField(session, "updated_at", "live session updated_at")
	if err != nil {
		return err
	}
	if !createdBefore.Equal(updatedBefore) {
		return fmt.Errorf("live session insert timestamps differ: created_at %s updated_at %s", createdBefore, updatedBefore)
	}
	if createdBefore.Before(firstStarted.Add(-500*time.Millisecond)) || createdBefore.After(firstFinished.Add(500*time.Millisecond)) {
		return fmt.Errorf("live session created_at = %s outside run window %s..%s", createdBefore, firstStarted, firstFinished)
	}
	delivery, err := streamRequireFound(ctx, s, streamDomainDeliveriesCollection, bson.M{
		"consumer": "stream-analytics-v1",
		"eventKey": eventKey,
	}, "live session stream-analytics delivery")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(delivery, "status", "succeeded", "live session delivery status"); err != nil {
		return err
	}

	if _, err := s.DB.Collection(streamDomainDeliveriesCollection).UpdateOne(ctx,
		bson.M{"consumer": "stream-analytics-v1", "eventKey": eventKey},
		bson.M{"$set": bson.M{
			"status":               "pending",
			"attempts":             int64(0),
			"nextAttemptAt":        nil,
			"lockedUntil":          nil,
			"leaseToken":           nil,
			"completedAt":          nil,
			"lastError":            "",
			"lastErrorCode":        "",
			"lastPrerequisiteKind": "",
			"lastDeadLetterError":  "",
			"deadLetteredAt":       nil,
		}}); err != nil {
		return fmt.Errorf("reset live session delivery: %w", err)
	}
	if _, err := s.DB.Collection(streamDomainEventsCollection).UpdateOne(ctx,
		bson.M{"_id": eventID},
		bson.M{"$set": bson.M{"dispatchPending": true}}); err != nil {
		return fmt.Errorf("reset live session event dispatch: %w", err)
	}
	if _, err := run("domain-events live session replay"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, 1, "live session replay count"); err != nil {
		return err
	}
	sessionAfter, err := streamRequireFound(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, "replayed live session")
	if err != nil {
		return err
	}
	createdAfter, err := streamAnalyticsRequireDateField(sessionAfter, "created_at", "live replay created_at")
	if err != nil {
		return err
	}
	if !createdAfter.Equal(createdBefore) {
		return fmt.Errorf("live session replay rewrote created_at: before %s after %s", createdBefore, createdAfter)
	}
	updatedAfter, err := streamAnalyticsRequireDateField(sessionAfter, "updated_at", "live replay updated_at")
	if err != nil {
		return err
	}
	if !updatedAfter.Equal(updatedBefore) {
		return fmt.Errorf("live session replay rewrote updated_at: before %s after %s", updatedBefore, updatedAfter)
	}
	appliedAfter := streamArray(sessionAfter["applied_domain_event_keys"])
	if len(appliedAfter) != 1 || streamStringValue(appliedAfter[0]) != eventKey {
		return fmt.Errorf("live session replay applied_domain_event_keys = %#v, want [%q]", appliedAfter, eventKey)
	}
	deliveryAfter, err := streamRequireFound(ctx, s, streamDomainDeliveriesCollection, bson.M{
		"consumer": "stream-analytics-v1",
		"eventKey": eventKey,
	}, "replayed live session delivery")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(deliveryAfter, "status", "succeeded", "replayed live session delivery status"); err != nil {
		return err
	}
	return nil
}
