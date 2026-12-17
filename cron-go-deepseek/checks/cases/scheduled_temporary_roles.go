package main

import (
	"context"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

const scheduledRolesDryRunDefault = `{
  "worker": "temporary_roles",
  "mode": "once",
  "dryRun": true,
  "flags": {
    "RUN_ONCE": true,
    "RUN_ON_START": true,
    "DRY_RUN": true
  },
  "intervals": {
    "INTERVAL_MS": 60000,
    "BATCH_SIZE": 100,
    "LOCK_TTL_SECONDS": 900,
    "LOCK_RETRY_MS": 10000
  },
  "keys": {
    "LOCK_KEY": "worker:temporary-roles:lock"
  },
  "environment": {
    "NODE_ENV": "production",
    "DRAGONFLY_HOST": "(set)",
    "TEMPORARY_ROLES_INTERVAL_MS": "60000 (default)",
    "TEMPORARY_ROLES_BATCH_SIZE": "100 (default)",
    "TEMPORARY_ROLES_WORKER_LOCK_KEY": "worker:temporary-roles:lock (default)",
    "TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "900 (default)",
    "TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS": "10000 (default)",
    "TEMPORARY_ROLES_RUN_ON_START": "true (default)"
  }
}`

const scheduledRolesDryRunClamped = `{
  "worker": "temporary_roles",
  "mode": "once",
  "dryRun": true,
  "flags": {
    "RUN_ONCE": true,
    "RUN_ON_START": false,
    "DRY_RUN": true
  },
  "intervals": {
    "INTERVAL_MS": 30000,
    "BATCH_SIZE": 1,
    "LOCK_TTL_SECONDS": 120,
    "LOCK_RETRY_MS": 2000
  },
  "keys": {
    "LOCK_KEY": "lock:ñ😀"
  },
  "environment": {
    "NODE_ENV": "production",
    "DRAGONFLY_HOST": "(set)",
    "TEMPORARY_ROLES_INTERVAL_MS": "1000",
    "TEMPORARY_ROLES_BATCH_SIZE": "0",
    "TEMPORARY_ROLES_WORKER_LOCK_KEY": "lock:ñ😀",
    "TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "5",
    "TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS": "10",
    "TEMPORARY_ROLES_RUN_ON_START": "false"
  }
}`

func init() {
	lab.Register("temporary-roles", scheduledTemporaryRolesCase)
}

func scheduledTemporaryRolesCase(ctx context.Context, s *lab.Suite) error {
	return scheduledRunCase(ctx, s, func(c *scheduledCase) {
		scheduledTemporaryRolesDryRun(c)
		scheduledTemporaryRolesSkipsNonDue(c)
		scheduledTemporaryRolesRetainsFailedRemovals(c)
		scheduledTemporaryRolesLockRetryAndRelease(c)
		scheduledTemporaryRolesInvalidConfig(c)
		// Complementary in-process integration checks over lab.Suite's
		// disposable Mongo/Redis; the cases above stay compiled CLI checks.
		scheduledTemporaryRolesInProcess(c)
	})
}

func scheduledTemporaryRolesDryRun(c *scheduledCase) {
	scheduledReset(c)
	scheduledRunDryRunExact(c, scheduledEnv(map[string]string{"OBSERVABILITY_DISABLED": "true"}), scheduledRolesDryRunDefault)
	scheduledAssertDryRunClean(c)

	env := scheduledEnv(map[string]string{
		"OBSERVABILITY_DISABLED":                  "true",
		"TEMPORARY_ROLES_INTERVAL_MS":             "1000",
		"TEMPORARY_ROLES_BATCH_SIZE":              "0",
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         "lock:ñ😀",
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "5",
		"TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS":    "10",
		"TEMPORARY_ROLES_RUN_ON_START":            "false",
	})
	res := scheduledRunDryRunExact(c, env, scheduledRolesDryRunClamped)
	if strings.Contains(res.Stdout, `\u00f1`) || strings.Contains(res.Stdout, `\ud83d`) {
		c.scheduledFail("dry-run escaped UTF-8 key: %s", res.Stdout)
	}
	scheduledAssertDryRunClean(c)
}

func scheduledTemporaryRolesSkipsNonDue(c *scheduledCase) {
	scheduledReset(c)
	scheduledSeedActivityLogsSentinel(c)
	past := time.Now().UTC().Add(-24 * time.Hour)
	future := time.Now().UTC().Add(72 * time.Hour)
	channel := "scheduled-rol-canal-ñ😀"
	objectID := scheduledObjectID(c, "64b7a0f1c2d3e4f5a6b7c8d1")

	scheduledInsert(c, "vips",
		bson.D{
			{Key: "_id", Value: objectID},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "vip-future-ñ😀"},
			{Key: "username", Value: "Futuro😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(future.UnixMilli())},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-vip-legacy-future"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "vip-legacy-future"},
			{Key: "username", Value: "Legado e\u0301"},
			{Key: "expireDate", Value: bson.M{"year": int32(2099), "month": int32(11), "day": int32(31)}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-vip-no-date"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "vip-no-date"},
			{Key: "username", Value: "SinFecha"},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-vip-invalid-date"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "vip-invalid-date"},
			{Key: "username", Value: "FechaMala"},
			{Key: "expireDate", Value: bson.M{"year": "bad", "month": int32(0), "day": int32(1)}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-vip-off"},
			{Key: "vip", Value: false},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "vip-off"},
			{Key: "username", Value: "Apagado"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
	)
	scheduledInsert(c, "temporary_moderators",
		bson.D{
			{Key: "_id", Value: "scheduled-mod-future"},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "mod-future"},
			{Key: "username", Value: "ModFuturo😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(future.UnixMilli())},
		},
	)

	pendingKey := "twitch:temporary-roles:pending-announcements:" + channel
	pendingPayload := `{"role":"vip","username":"ñandú😀","userID":"pending-user","removedAt":"2026-12-01T00:00:00.000Z"}`
	if err := c.s.Redis.RPush(c.ctx, pendingKey, pendingPayload).Err(); err != nil {
		c.scheduledFail("seed pending announcements: %v", err)
	}
	pendingTTLBefore, err := c.s.Redis.TTL(c.ctx, pendingKey).Result()
	if err != nil {
		c.scheduledFail("read seeded pending TTL: %v", err)
	}

	res := scheduledRunOnce(c, nil, 0)
	logs := scheduledParseLogs(c, res)
	if len(scheduledMatchingLogs(logs, "info", "temporary_roles", "Processed expired temporary roles")) != 0 {
		c.scheduledFail("non-due roles were reported as processed: %+v", logs)
	}
	scheduledRedisRequireAbsent(c, "worker:temporary-roles:lock")
	if got := scheduledCount(c, "vips", bson.M{}); got != 5 {
		c.scheduledFail("non-due vips changed: count=%d", got)
	}
	if got := scheduledCount(c, "temporary_moderators", bson.M{}); got != 1 {
		c.scheduledFail("non-due moderators changed: count=%d", got)
	}
	scheduledRequireActivityLogsOnlySentinel(c, "temporary roles non-due")
	items, err := c.s.Redis.LRange(c.ctx, pendingKey, 0, -1).Result()
	if err != nil {
		c.scheduledFail("read pending announcements: %v", err)
	}
	if len(items) != 1 || items[0] != pendingPayload {
		c.scheduledFail("pending announcements changed: %v", items)
	}
	if ttl, err := c.s.Redis.TTL(c.ctx, pendingKey).Result(); err != nil || ttl != pendingTTLBefore {
		c.scheduledFail("untouched pending announcements TTL = %s want %s err=%v", ttl, pendingTTLBefore, err)
	}
}

func scheduledTemporaryRolesRetainsFailedRemovals(c *scheduledCase) {
	scheduledReset(c)
	scheduledSeedActivityLogsSentinel(c)
	past := time.Now().UTC().Add(-24 * time.Hour)
	channelVIP := "scheduled-rol-vip-ñ😀"
	channelMod := "scheduled-rol-mod-你好"
	lockKey := "scheduled:temporary-roles:lock:retry"

	scheduledInsert(c, "vips",
		bson.D{
			{Key: "_id", Value: scheduledObjectID(c, "64b7a0f1c2d3e4f5a6b7c8d2")},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channelVIP},
			{Key: "userID", Value: "vip-date"},
			{Key: "username", Value: "Ñandú😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-vip-due-legacy"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channelVIP},
			{Key: "userID", Value: "vip-legacy"},
			{Key: "username", Value: "Legado e\u0301 你好😀"},
			{Key: "expireDate", Value: bson.M{"year": int32(2020), "month": int32(0), "day": int32(2)}},
		},
	)
	scheduledInsert(c, "temporary_moderators",
		bson.D{
			{Key: "_id", Value: "scheduled-mod-due"},
			{Key: "channelID", Value: channelMod},
			{Key: "userID", Value: "mod-due"},
			{Key: "username", Value: "Mod😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
	)

	env := scheduledEnv(map[string]string{
		"TEMPORARY_ROLES_BATCH_SIZE":              "1",
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         lockKey,
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "120",
	})
	res := scheduledRunOnce(c, env, 0)
	logs := scheduledParseLogs(c, res)
	vipWarns := scheduledMatchingLogs(logs, "warn", "temporary_roles", "Failed removing expired VIP role; will retry")
	modWarns := scheduledMatchingLogs(logs, "warn", "temporary_roles", "Failed removing expired moderator role; will retry")
	if len(vipWarns) != 1 || len(modWarns) != 1 {
		c.scheduledFail("batch=1 warnings vip=%d mod=%d logs=%+v", len(vipWarns), len(modWarns), logs)
	}
	scheduledRedisRequireAbsent(c, lockKey)
	if got := scheduledCount(c, "vips", bson.M{}); got != 2 {
		c.scheduledFail("failed VIP removal deleted a record: count=%d", got)
	}
	if got := scheduledCount(c, "temporary_moderators", bson.M{}); got != 1 {
		c.scheduledFail("failed moderator removal deleted a record: count=%d", got)
	}
	scheduledRequireActivityLogsOnlySentinel(c, "temporary roles failed removal")

	env = scheduledEnv(map[string]string{
		"TEMPORARY_ROLES_BATCH_SIZE":              "100",
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         lockKey,
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "120",
	})
	res = scheduledRunOnce(c, env, 0)
	logs = scheduledParseLogs(c, res)
	vipWarns = scheduledMatchingLogs(logs, "warn", "temporary_roles", "Failed removing expired VIP role; will retry")
	modWarns = scheduledMatchingLogs(logs, "warn", "temporary_roles", "Failed removing expired moderator role; will retry")
	if len(vipWarns) != 2 || len(modWarns) != 1 {
		c.scheduledFail("full retry warnings vip=%d mod=%d logs=%+v", len(vipWarns), len(modWarns), logs)
	}
	vipUserIDs := make(map[string]bool)
	for _, entry := range vipWarns {
		scheduledRequireStringField(c, entry, "channelID", channelVIP)
		scheduledRequireStringContains(c, entry, "errorMessage", "Streamer not found for ID: "+channelVIP)
		scheduledRequireNumberField(c, entry, "status", 403)
		scheduledRequireStringField(c, entry, "type", "permission_error")
		vipUserIDs[scheduledLogString(entry, "userID")] = true
	}
	if !vipUserIDs["vip-date"] || !vipUserIDs["vip-legacy"] {
		c.scheduledFail("expected both BSON DateTime and legacy expireDate VIPs to be retried: %v", vipUserIDs)
	}
	for _, entry := range modWarns {
		scheduledRequireStringField(c, entry, "channelID", channelMod)
		scheduledRequireStringContains(c, entry, "errorMessage", "Streamer not found for ID: "+channelMod)
		scheduledRequireNumberField(c, entry, "status", 403)
		scheduledRequireStringField(c, entry, "type", "permission_error")
	}
	if len(scheduledMatchingLogs(logs, "info", "temporary_roles", "Processed expired temporary roles")) != 0 {
		c.scheduledFail("failed removals logged as processed: %+v", logs)
	}
	scheduledRedisRequireAbsent(c, lockKey)
	if got := scheduledCount(c, "vips", bson.M{}); got != 2 {
		c.scheduledFail("retry removed VIP records: count=%d", got)
	}
	if got := scheduledCount(c, "temporary_moderators", bson.M{}); got != 1 {
		c.scheduledFail("retry removed moderator records: count=%d", got)
	}
	scheduledRequireActivityLogsOnlySentinel(c, "temporary roles failed removal retry")
}

func scheduledTemporaryRolesLockRetryAndRelease(c *scheduledCase) {
	scheduledReset(c)
	lockKey := "scheduled:temporary-roles:lock:ñ😀"
	if err := c.s.Redis.Set(c.ctx, lockKey, "other-owner", 4000*time.Millisecond).Err(); err != nil {
		c.scheduledFail("seed contended lock: %v", err)
	}
	env := scheduledEnv(map[string]string{
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         lockKey,
		"TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS":    "2000",
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "120",
	})
	started := time.Now()
	res := scheduledRunOnce(c, env, 0)
	elapsed := time.Since(started)
	if elapsed < 1500*time.Millisecond {
		c.scheduledFail("lock contention returned too quickly: %s", elapsed)
	}
	logs := scheduledParseLogs(c, res)
	warns := scheduledMatchingLogs(logs, "warn", "temporary_roles", "Another temporary roles worker is active. Waiting for lock.")
	if len(warns) < 1 {
		c.scheduledFail("lock contention warnings=%d logs=%+v", len(warns), logs)
	}
	for _, enter := range warns {
		scheduledRequireStringField(c, enter, "lockKey", lockKey)
		scheduledRequireNumberField(c, enter, "retryInMs", 2000)
	}
	scheduledRedisRequireAbsent(c, lockKey)
}

func scheduledTemporaryRolesInvalidConfig(c *scheduledCase) {
	scheduledReset(c)
	env := scheduledEnv(map[string]string{"OBSERVABILITY_DISABLED": "true", "TEMPORARY_ROLES_BATCH_SIZE": "abc"})
	res := scheduledRunOnce(c, env, 1)
	if !strings.Contains(res.Stderr, "TEMPORARY_ROLES_BATCH_SIZE") {
		c.scheduledFail("invalid config stderr=%q", res.Stderr)
	}
	if res.Stdout != "" {
		c.scheduledFail("invalid config wrote stdout=%q", res.Stdout)
	}
	scheduledRequireNoCollections(c)
	scheduledRequireRedisEmpty(c)
}
