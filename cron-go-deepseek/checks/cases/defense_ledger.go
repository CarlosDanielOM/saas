package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("follow-ledger", defenseTestFollowLedger)
}

func defenseLedgerAccount(id string, active, permissions, withRefresh bool) bson.M {
	account := bson.M{
		"type":                    "twitch",
		"id":                      id,
		"name":                    "Canal " + strings.TrimSpace(id),
		"actived":                 active,
		"has_permissions":         permissions,
		"up_to_date_permissions":  permissions,
		"access_token_expires_at": int64(0),
	}
	if withRefresh {
		account["refresh_token"] = bson.M{"content": "refresh-ñ😀", "iv": "iv-ñ"}
	}
	return account
}

func defenseLedgerDryCheck(decoded map[string]any, want map[string]any, label string) error {
	if decoded["mode"] != want["mode"] || decoded["dryRun"] != true {
		return fmt.Errorf("%s mode/dryRun = %#v/%#v", label, decoded["mode"], decoded["dryRun"])
	}
	flags, err := defenseStringMap(decoded["flags"], label+" flags")
	if err != nil {
		return err
	}
	wantFlags := want["flags"].(map[string]any)
	for key, value := range wantFlags {
		if flags[key] != value {
			return fmt.Errorf("%s flags.%s = %#v, want %#v", label, key, flags[key], value)
		}
	}
	intervals, err := defenseStringMap(decoded["intervals"], label+" intervals")
	if err != nil {
		return err
	}
	wantIntervals := want["intervals"].(map[string]any)
	for key, value := range wantIntervals {
		got, ok := defenseJSONNumber(intervals[key])
		if !ok || got != value.(float64) {
			return fmt.Errorf("%s intervals.%s = %#v, want %v", label, key, intervals[key], value)
		}
	}
	keys, err := defenseStringMap(decoded["keys"], label+" keys")
	if err != nil {
		return err
	}
	wantKeys := map[string]any{
		"LOCK_KEY":                  "worker:follow-ledger:daily:lock",
		"CHANNEL_LOCK_PREFIX":       "cron:follow-ledger:running",
		"CRON_JOBS_QUEUE_KEY":       "cron:jobs:queue",
		"CRON_JOBS_DEAD_LETTER_KEY": "cron:jobs:dead-letter",
		"FOLLOW_LEDGER_JOB_NAME":    "follow-ledger-sync",
	}
	for key, value := range wantKeys {
		if keys[key] != value {
			return fmt.Errorf("%s keys.%s = %#v, want %v", label, key, keys[key], value)
		}
	}
	environment, err := defenseStringMap(decoded["environment"], label+" environment")
	if err != nil {
		return err
	}
	wantEnvironment := want["environment"].(map[string]any)
	for key, value := range wantEnvironment {
		if environment[key] != value {
			return fmt.Errorf("%s environment.%s = %#v, want %v", label, key, environment[key], value)
		}
	}
	return nil
}

func defenseTestFollowLedger(ctx context.Context, s *lab.Suite) error {
	sentinelKey := "defense:ledger:sentinel"
	// Dry-run must not connect or create keys.
	keyCount, err := s.Redis.DBSize(ctx).Result()
	if err != nil {
		return err
	}
	if keyCount != 0 {
		return fmt.Errorf("follow-ledger fresh redis not empty: %d", keyCount)
	}
	defaultDryResult, err := defenseRunDry(ctx, s, nil, "follow-ledger default dry-run")
	if err != nil {
		return err
	}
	defaultDecoded, err := defenseDecodeJSON(defaultDryResult.Stdout)
	if err != nil {
		return fmt.Errorf("default dry-run JSON: %w", err)
	}
	if err := defenseLedgerDryCheck(defaultDecoded, map[string]any{
		"mode": "once",
		"flags": map[string]any{
			"RUN_ONCE":     true,
			"RUN_ON_START": false,
			"DRY_RUN":      true,
		},
		"intervals": map[string]any{
			"LOCK_TTL_SECONDS":            float64(86400),
			"REQUEST_DELAY_MS":            float64(1000),
			"WRITE_BATCH_SIZE":            float64(250),
			"CHANNEL_LOCK_SECONDS":        float64(3600),
			"QUEUE_BLOCK_TIMEOUT_SECONDS": float64(5),
		},
		"environment": map[string]any{
			"NODE_ENV":                                  "production",
			"FOLLOW_LEDGER_LOCK_TTL_SECONDS":            "86400 (default)",
			"FOLLOW_LEDGER_REQUEST_DELAY_MS":            "1000 (default)",
			"FOLLOW_LEDGER_WRITE_BATCH_SIZE":            "250 (default)",
			"FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS":        "3600 (default)",
			"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS": "5 (default)",
			"FOLLOW_LEDGER_RUN_ON_START":                "false (default)",
		},
	}, "default dry-run"); err != nil {
		return err
	}

	customEnv := map[string]string{
		"FOLLOW_LEDGER_LOCK_TTL_SECONDS":            "120",
		"FOLLOW_LEDGER_REQUEST_DELAY_MS":            "1500",
		"FOLLOW_LEDGER_WRITE_BATCH_SIZE":            "7",
		"FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS":        "600",
		"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS": "3",
		"FOLLOW_LEDGER_RUN_ON_START":                "true",
	}
	customDryResult, err := defenseRunDry(ctx, s, customEnv, "follow-ledger custom dry-run")
	if err != nil {
		return err
	}
	customDecoded, err := defenseDecodeJSON(customDryResult.Stdout)
	if err != nil {
		return fmt.Errorf("custom dry-run JSON: %w", err)
	}
	if err := defenseLedgerDryCheck(customDecoded, map[string]any{
		"mode": "once",
		"flags": map[string]any{
			"RUN_ONCE":     true,
			"RUN_ON_START": true,
			"DRY_RUN":      true,
		},
		"intervals": map[string]any{
			"LOCK_TTL_SECONDS":            float64(120),
			"REQUEST_DELAY_MS":            float64(1500),
			"WRITE_BATCH_SIZE":            float64(7),
			"CHANNEL_LOCK_SECONDS":        float64(600),
			"QUEUE_BLOCK_TIMEOUT_SECONDS": float64(3),
		},
		"environment": map[string]any{
			"NODE_ENV":                                  "production",
			"FOLLOW_LEDGER_LOCK_TTL_SECONDS":            "120",
			"FOLLOW_LEDGER_REQUEST_DELAY_MS":            "1500",
			"FOLLOW_LEDGER_WRITE_BATCH_SIZE":            "7",
			"FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS":        "600",
			"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS": "3",
			"FOLLOW_LEDGER_RUN_ON_START":                "true",
		},
	}, "custom dry-run"); err != nil {
		return err
	}
	keyCount, err = s.Redis.DBSize(ctx).Result()
	if err != nil {
		return err
	}
	if keyCount != 0 {
		return fmt.Errorf("follow-ledger dry-run created redis keys: %d", keyCount)
	}

	// Seed invalid config failure check sentinel/queued work.
	if err := s.Redis.Set(ctx, sentinelKey, "keep-ñ😀", 0).Err(); err != nil {
		return err
	}
	queuePayloads := []string{
		"{invalid-queue-json",
		`{"id":"defense-job-other","job":"other-job","requestedAt":"2026-01-01T00:00:00.000Z","userID":"user-ñ😀","data":{"reason":"x"},"dedupeKey":"cron:jobs:dedupe:defense-other"}`,
		`{"id":"defense-job-ledger","job":"follow-ledger-sync","requestedAt":"2026-01-02T00:00:00.000Z","channelID":"defense-ledger-busy-ñ","accountID":"acc-1","data":{"reason":"manual"},"dedupeKey":"cron:jobs:dedupe:follow-ledger-sync:busy"}`,
	}
	if err := s.Redis.RPush(ctx, "cron:jobs:queue", queuePayloads[0], queuePayloads[1], queuePayloads[2]).Err(); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, "cron:jobs:dead-letter", "existing-dead-ñ").Err(); err != nil {
		return err
	}
	dedupeOther := "cron:jobs:dedupe:defense-other"
	dedupeLedger := "cron:jobs:dedupe:follow-ledger-sync:busy"
	if err := s.Redis.Set(ctx, dedupeOther, "1", time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, dedupeLedger, "1", time.Hour).Err(); err != nil {
		return err
	}
	if _, err := defenseRunExpectExit(ctx, s, map[string]string{"FOLLOW_LEDGER_LOCK_TTL_SECONDS": "abc"}, "follow-ledger invalid config"); err != nil {
		return err
	}
	if got, err := s.Redis.Get(ctx, sentinelKey).Result(); err != nil || got != "keep-ñ😀" {
		return fmt.Errorf("invalid follow-ledger config changed sentinel: %q err=%v", got, err)
	}
	if exists, err := s.Redis.Exists(ctx, "worker:follow-ledger:daily:lock").Result(); err != nil || exists != 0 {
		return fmt.Errorf("invalid config acquired daily lock: exists=%d err=%v", exists, err)
	}

	// Daily lock contention skips the sweep without touching channels.
	dailyLockKey := "worker:follow-ledger:daily:lock"
	if err := s.Redis.Set(ctx, dailyLockKey, "other-run-ñ", time.Hour).Err(); err != nil {
		return err
	}
	busyResult, err := defenseRunOK(ctx, s, customEnv, "follow-ledger daily lock contention")
	if err != nil {
		return err
	}
	if err := defenseRequireStringContains(busyResult.Stdout+busyResult.Stderr, "Daily follow-ledger sync already running. Skipping duplicate run.", "follow-ledger contention"); err != nil {
		return err
	}
	if got, err := s.Redis.Get(ctx, dailyLockKey).Result(); err != nil || got != "other-run-ñ" {
		return fmt.Errorf("daily contention changed lock: %q err=%v", got, err)
	}
	if exists, err := s.Redis.Exists(ctx, "cron:follow-ledger:running:defense-ledger-ch-ñ😀").Result(); err != nil || exists != 0 {
		return fmt.Errorf("contention acquired channel lock: exists=%d err=%v", exists, err)
	}
	if err := s.Redis.Del(ctx, dailyLockKey).Err(); err != nil {
		return err
	}

	// Eligible users, a locked channel, and ineligible account variants.
	users := s.DB.Collection("users")
	channelA := "defense-ledger-ch-ñ😀"
	channelBusy := "defense-ledger-busy-ñ"
	channelInactive := "defense-ledger-inactive"
	channelNoRefresh := "defense-ledger-no-refresh"
	channelNoPermission := "defense-ledger-no-perm"
	userDocs := []any{
		bson.M{
			"_id":       "defense-user-a",
			"accounts":  bson.A{defenseLedgerAccount("  "+channelA+"  ", true, true, true)},
			"plan_tier": "premium",
		},
		bson.M{
			"_id":       "defense-user-b",
			"accounts":  bson.A{defenseLedgerAccount(channelBusy, true, true, true)},
			"plan_tier": "free",
		},
		bson.M{
			"_id":      "defense-user-c",
			"accounts": bson.A{defenseLedgerAccount(channelInactive, false, true, true)},
		},
		bson.M{
			"_id":      "defense-user-d",
			"accounts": bson.A{defenseLedgerAccount(channelNoRefresh, true, true, false)},
		},
		bson.M{
			"_id":      "defense-user-e",
			"accounts": bson.A{defenseLedgerAccount(channelNoPermission, true, false, true)},
		},
	}
	if _, err := users.InsertMany(ctx, userDocs); err != nil {
		return fmt.Errorf("seed ledger users: %w", err)
	}
	// Seed the account cache hash directly so account resolution succeeds
	// without decrypting tokens; the missing access token fails before Helix
	// and never makes a provider request.
	if err := s.Redis.HSet(ctx, "accounts:twitch:"+channelA+":data", map[string]any{
		"id":              channelA,
		"name":            "  Canal Ñandú 😀  ",
		"actived":         "true",
		"has_permissions": "true",
		"chat_enabled":    "true",
	}).Err(); err != nil {
		return fmt.Errorf("seed account cache hash: %w", err)
	}
	if err := s.Redis.HSet(ctx, "accounts:twitch:"+channelBusy+":data", map[string]any{
		"id": channelBusy, "name": "Busy", "has_permissions": "true", "actived": "true",
	}).Err(); err != nil {
		return err
	}

	busyLockKey := "cron:follow-ledger:running:" + channelBusy
	busyLockValue := "held-by-other-ñ😀"
	if err := s.Redis.Set(ctx, busyLockKey, busyLockValue, time.Hour).Err(); err != nil {
		return err
	}
	sentinelLedger := bson.M{
		"_id":         bson.NewObjectID(),
		"platform":    "twitch",
		"follower_id": "defense-ledger-viewer",
		"followed_id": "defense-ledger-other",
		"status":      "active",
		"followed_at": time.Now().UTC().Add(-time.Hour),
		"created_at":  time.Now().UTC().Add(-time.Hour),
		"updated_at":  time.Now().UTC().Add(-time.Hour),
	}
	if _, err := s.DB.Collection("follow_relationship_ledgers").InsertOne(ctx, sentinelLedger); err != nil {
		return fmt.Errorf("seed sentinel ledger: %w", err)
	}

	mainResult, err := defenseRunOK(ctx, s, customEnv, "follow-ledger daily sweep")
	if err != nil {
		return err
	}
	output := mainResult.Stdout + mainResult.Stderr
	for _, phrase := range []string{
		"Follow-ledger worker initialized",
		"Starting daily follow-ledger sync queue",
		"Channel follow-ledger sync failed",
		"Skipping daily follow-ledger sync because channel lock is busy",
		"Daily follow-ledger sync queue finished",
		"Streamer does not have valid permissions token",
		channelA,
	} {
		if err := defenseRequireStringContains(output, phrase, "follow-ledger sweep output"); err != nil {
			return err
		}
	}
	if strings.Contains(output, channelInactive) || strings.Contains(output, channelNoRefresh) || strings.Contains(output, channelNoPermission) {
		return fmt.Errorf("ineligible channel appeared in sweep output: %q", output)
	}
	if exists, err := s.Redis.Exists(ctx, dailyLockKey).Result(); err != nil || exists != 0 {
		return fmt.Errorf("daily lock was not released: exists=%d err=%v", exists, err)
	}
	if exists, err := s.Redis.Exists(ctx, "cron:follow-ledger:running:"+channelA).Result(); err != nil || exists != 0 {
		return fmt.Errorf("channel A lock was not released: exists=%d err=%v", exists, err)
	}
	if got, err := s.Redis.Get(ctx, busyLockKey).Result(); err != nil || got != busyLockValue {
		return fmt.Errorf("busy channel lock changed: %q err=%v", got, err)
	}
	for _, channel := range []string{channelInactive, channelNoRefresh, channelNoPermission} {
		if exists, err := s.Redis.Exists(ctx, "cron:follow-ledger:running:"+channel).Result(); err != nil || exists != 0 {
			return fmt.Errorf("ineligible channel %q got lock: exists=%d err=%v", channel, exists, err)
		}
	}

	// --once never consumes the shared queue or its dedupe/dead-letter state.
	queueAfter, err := s.Redis.LRange(ctx, "cron:jobs:queue", 0, -1).Result()
	if err != nil {
		return err
	}
	if len(queueAfter) != len(queuePayloads) {
		return fmt.Errorf("queue length changed during --once sweep: %d -> %d (%v)", len(queuePayloads), len(queueAfter), queueAfter)
	}
	for index := range queuePayloads {
		if queueAfter[index] != queuePayloads[index] {
			return fmt.Errorf("queue payload %d changed: %q -> %q", index, queuePayloads[index], queueAfter[index])
		}
	}
	deadAfter, err := s.Redis.LRange(ctx, "cron:jobs:dead-letter", 0, -1).Result()
	if err != nil {
		return err
	}
	if len(deadAfter) != 1 || deadAfter[0] != "existing-dead-ñ" {
		return fmt.Errorf("dead-letter changed during --once sweep: %v", deadAfter)
	}
	for _, key := range []string{dedupeOther, dedupeLedger} {
		if exists, err := s.Redis.Exists(ctx, key).Result(); err != nil || exists != 1 {
			return fmt.Errorf("dedupe key %q changed during --once sweep: exists=%d err=%v", key, exists, err)
		}
	}
	ledgerCount, err := s.DB.Collection("follow_relationship_ledgers").CountDocuments(ctx, bson.M{})
	if err != nil || ledgerCount != 1 {
		return fmt.Errorf("ledger collection changed unexpectedly: count=%d err=%v", ledgerCount, err)
	}
	if got, err := s.Redis.Get(ctx, sentinelKey).Result(); err != nil || got != "keep-ñ😀" {
		return fmt.Errorf("sweep changed sentinel: %q err=%v", got, err)
	}
	return nil
}
