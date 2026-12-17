package main

import (
	"context"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

const scheduledTimerDryRunDefault = `{
  "mode": "once",
  "dryRun": true,
  "flags": {
    "RUN_ONCE": true,
    "RUN_ON_START": false,
    "DRY_RUN": true
  },
  "intervals": {
    "INTERVAL_MS": 60000,
    "LOCK_TTL_SECONDS": 900,
    "LOCK_RETRY_MS": 10000
  },
  "keys": {
    "LOCK_KEY": "worker:timer:lock",
    "TIMER_ACTIVE_KEY": "timer:active",
    "timerChannelPattern": "timer:channel:{channelID}:timers",
    "timerHeartbeatPattern": "timer:channel:{channelID}:heartbeat:{timerID}",
    "timerHeartbeatUnitPattern": "timer:channel:{channelID}:heartbeat-unit:{timerID}"
  },
  "environment": {
    "NODE_ENV": "production",
    "TIMER_WORKER_INTERVAL_MS": "60000 (default)",
    "TIMER_WORKER_RUN_ON_START": "false (default)",
    "TIMER_WORKER_LOCK_KEY": "worker:timer:lock (default)",
    "TIMER_WORKER_LOCK_TTL_SECONDS": "900 (default)",
    "TIMER_WORKER_LOCK_RETRY_MS": "10000 (default)",
    "DRAGONFLY_HOST": "redis"
  }
}`

const scheduledTimerDryRunClamped = `{
  "mode": "once",
  "dryRun": true,
  "flags": {
    "RUN_ONCE": true,
    "RUN_ON_START": false,
    "DRY_RUN": true
  },
  "intervals": {
    "INTERVAL_MS": 60000,
    "LOCK_TTL_SECONDS": 120,
    "LOCK_RETRY_MS": 2000
  },
  "keys": {
    "LOCK_KEY": "lock:ñ😀",
    "TIMER_ACTIVE_KEY": "timer:active",
    "timerChannelPattern": "timer:channel:{channelID}:timers",
    "timerHeartbeatPattern": "timer:channel:{channelID}:heartbeat:{timerID}",
    "timerHeartbeatUnitPattern": "timer:channel:{channelID}:heartbeat-unit:{timerID}"
  },
  "environment": {
    "NODE_ENV": "production",
    "TIMER_WORKER_INTERVAL_MS": "10",
    "TIMER_WORKER_RUN_ON_START": "TRUE",
    "TIMER_WORKER_LOCK_KEY": "lock:ñ😀",
    "TIMER_WORKER_LOCK_TTL_SECONDS": "1",
    "TIMER_WORKER_LOCK_RETRY_MS": "1",
    "DRAGONFLY_HOST": "redis"
  }
}`

func init() {
	lab.Register("timer", scheduledTimerCase)
}

func scheduledTimerCase(ctx context.Context, s *lab.Suite) error {
	return scheduledRunCase(ctx, s, func(c *scheduledCase) {
		scheduledTimerDryRuns(c)
		scheduledTimerOfflineTickAndReplay(c)
		scheduledTimerSendFailureActivity(c)
		scheduledTimerAvailabilityRecovery(c)
		scheduledTimerLockRetryAndRelease(c)
		// Complementary in-process integration checks over lab.Suite's
		// disposable Mongo/Redis; the cases above stay compiled CLI checks.
		scheduledTimerInProcess(c)
		scheduledTimerInProcessReferences(c)
	})
}

func scheduledTimerDryRuns(c *scheduledCase) {
	scheduledReset(c)
	scheduledRunDryRunExact(c, scheduledEnv(map[string]string{"OBSERVABILITY_DISABLED": "true"}), scheduledTimerDryRunDefault)
	scheduledAssertDryRunClean(c)

	env := scheduledEnv(map[string]string{
		"OBSERVABILITY_DISABLED":        "true",
		"TIMER_WORKER_INTERVAL_MS":      "10",
		"TIMER_WORKER_RUN_ON_START":     "TRUE",
		"TIMER_WORKER_LOCK_KEY":         "lock:ñ😀",
		"TIMER_WORKER_LOCK_TTL_SECONDS": "1",
		"TIMER_WORKER_LOCK_RETRY_MS":    "1",
	})
	res := scheduledRunDryRunExact(c, env, scheduledTimerDryRunClamped)
	if strings.Contains(res.Stdout, `\u00f1`) || strings.Contains(res.Stdout, `\ud83d`) {
		c.scheduledFail("dry-run escaped UTF-8 lock key: %s", res.Stdout)
	}
	scheduledAssertDryRunClean(c)
}

func scheduledTimerOfflineTickAndReplay(c *scheduledCase) {
	scheduledReset(c)
	channel := "canal-ñ😀"
	missingChannel := "canal-sin-streamer"
	deletedChannel := "canal-borrado-ñ😀"
	streamerName := "Streamer Ñandú😀 你好"
	timerName := "Hidratación😀 你好 e\u0301"
	emptyMessage := " \t\uFEFF \u00A0"

	// Activity rows are written only for channels that still have a Twitch
	// account (activity_log.dropRowsWithoutAccount). Seed the account for the
	// asserted row; deletedChannel intentionally has only the cached streamer
	// data so its firing still advances heartbeats while its row is dropped.
	scheduledInsert(c, "users", bson.D{
		{Key: "_id", Value: "scheduled-timer-user"},
		{Key: "accounts", Value: bson.A{
			bson.M{"type": "twitch", "id": channel, "name": streamerName},
		}},
	})

	if err := c.s.Redis.HSet(c.ctx, "accounts:twitch:"+channel+":data",
		"id", channel,
		"name", streamerName,
		"plan_tier", "pro",
		"actived", "true",
		"has_permissions", "true",
		"chat_enabled", "true",
	).Err(); err != nil {
		c.scheduledFail("seed streamer cache: %v", err)
	}
	if err := c.s.Redis.HSet(c.ctx, "accounts:twitch:"+deletedChannel+":data",
		"id", deletedChannel,
		"name", "Borrado ñ😀",
		"plan_tier", "pro",
		"actived", "true",
		"has_permissions", "true",
		"chat_enabled", "true",
	).Err(); err != nil {
		c.scheduledFail("seed deleted channel streamer cache: %v", err)
	}
	if err := c.s.Redis.SAdd(c.ctx, "timer:active", channel, missingChannel, deletedChannel).Err(); err != nil {
		c.scheduledFail("seed timer:active: %v", err)
	}
	timers := map[string]string{
		"later":     scheduledJSON(c, map[string]any{"_id": "later", "name": "socials", "frequency": 5, "frequencyUnit": "minutes", "message": "Follow", "active": true}),
		"legacy":    scheduledJSON(c, map[string]any{"_id": "legacy", "name": "legacy", "frequency": 15, "message": "Legacy", "active": true}),
		"off":       scheduledJSON(c, map[string]any{"_id": "off", "name": "old", "frequency": 1, "frequencyUnit": "minutes", "message": "Switched off", "active": false}),
		"due":       scheduledJSON(c, map[string]any{"_id": "due", "name": timerName, "frequency": 1, "frequencyUnit": "minutes", "message": emptyMessage, "active": true}),
		"bad":       "{not json",
		"nullTimer": "null",
		"listTimer": "[]",
	}
	fields := make([]any, 0, len(timers)*2)
	for id, raw := range timers {
		fields = append(fields, id, raw)
	}
	if err := c.s.Redis.HSet(c.ctx, "timer:channel:"+channel+":timers", fields...).Err(); err != nil {
		c.scheduledFail("seed timer hash: %v", err)
	}
	if err := c.s.Redis.Set(c.ctx, "timer:channel:"+channel+":heartbeat:legacy", "14", 0).Err(); err != nil {
		c.scheduledFail("seed legacy heartbeat: %v", err)
	}
	missingTimer := scheduledJSON(c, map[string]any{"_id": "missingDue", "name": "missing", "frequency": 1, "frequencyUnit": "minutes", "message": "Missing", "active": true})
	if err := c.s.Redis.HSet(c.ctx, "timer:channel:"+missingChannel+":timers", "missingDue", missingTimer).Err(); err != nil {
		c.scheduledFail("seed missing channel timer: %v", err)
	}
	deletedTimer := scheduledJSON(c, map[string]any{"_id": "deletedDue", "name": "Borrado😀", "frequency": 1, "frequencyUnit": "minutes", "message": emptyMessage, "active": true})
	if err := c.s.Redis.HSet(c.ctx, "timer:channel:"+deletedChannel+":timers", "deletedDue", deletedTimer).Err(); err != nil {
		c.scheduledFail("seed deleted channel timer: %v", err)
	}

	res := scheduledRunOnce(c, nil, 0)
	logs := scheduledParseLogs(c, res)
	parseErrors := scheduledMatchingLogs(logs, "error", "timer", "Error parsing timer from cache")
	if len(parseErrors) != 2 {
		c.scheduledFail("parse error logs=%d want2: %+v", len(parseErrors), logs)
	}
	parseIDs := make(map[string]bool)
	for _, entry := range parseErrors {
		scheduledRequireStringField(c, entry, "channelID", channel)
		errorText := scheduledLogString(entry, "error")
		if errorText == "" {
			c.scheduledFail("parse error log missing error field: %+v", entry)
		}
		id := scheduledLogString(entry, "timerID")
		if id == "" {
			c.scheduledFail("parse error log missing timerID: %+v", entry)
		}
		parseIDs[id] = true
	}
	if !parseIDs["bad"] || !parseIDs["nullTimer"] {
		c.scheduledFail("unexpected parse error timer IDs: %v", parseIDs)
	}
	if len(scheduledMatchingLogs(logs, "error", "timer", "Error processing timer")) != 0 {
		c.scheduledFail("unexpected timer processing error: %+v", logs)
	}

	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:later", "1")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat-unit:later", "minutes")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:legacy", "71")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat-unit:legacy", "minutes")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:due", "0")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat-unit:due", "minutes")
	for _, id := range []string{"off", "bad", "nullTimer", "listTimer"} {
		scheduledRedisRequireAbsent(c, "timer:channel:"+channel+":heartbeat:"+id)
		scheduledRedisRequireAbsent(c, "timer:channel:"+channel+":heartbeat-unit:"+id)
	}
	scheduledRedisRequireAbsent(c, "timer:channel:"+missingChannel+":heartbeat:missingDue")
	scheduledRedisRequireAbsent(c, "timer:channel:"+missingChannel+":heartbeat-unit:missingDue")
	scheduledRedisRequireString(c, "timer:channel:"+deletedChannel+":heartbeat:deletedDue", "0")
	scheduledRedisRequireString(c, "timer:channel:"+deletedChannel+":heartbeat-unit:deletedDue", "minutes")
	scheduledRedisRequireAbsent(c, "worker:timer:lock")

	commandRows := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "command"})
	if commandRows != 1 {
		c.scheduledFail("command activity rows=%d want1", commandRows)
	}
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": deletedChannel, "kind": "command"}); got != 0 {
		c.scheduledFail("deleted channel command activity rows=%d want0", got)
	}
	row := scheduledRequireDoc(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "command"})
	if row["name"] != timerName {
		c.scheduledFail("activity name=%v want %q", row["name"], timerName)
	}
	if row["outcome"] != "ok" || row["reason"] != "" || row["service"] != "cron" {
		c.scheduledFail("unexpected activity fields: %+v", row)
	}
	for _, key := range []string{"actorID", "actorLogin", "actorName", "text", "ref"} {
		if value, ok := row[key].(string); !ok || value != "" {
			c.scheduledFail("activity %s=%#v want empty string", key, row[key])
		}
	}
	data := scheduledDocMap(c, row["data"], "activity data")
	if data["func"] != "timer" || data["trigger"] != "timer" {
		c.scheduledFail("activity data=%+v", data)
	}
	if _, exists := data["error"]; exists {
		c.scheduledFail("ok activity row has error field: %+v", data)
	}
	expiresAt := scheduledTimeValue(c, row["expiresAt"], "activity expiresAt")
	if !expiresAt.After(time.Now().UTC().Add(24 * time.Hour)) {
		c.scheduledFail("activity expiresAt too soon: %s", expiresAt)
	}
	scheduledRequireActivityLogsCount(c, "timer offline tick", 1)
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"kind": "bot_message"}); got != 0 {
		c.scheduledFail("empty timer message created bot_message rows: %d", got)
	}
	if got := scheduledCount(c, "growth_outbox", bson.M{}); got != 0 {
		c.scheduledFail("empty timer message queued growth runtime event: %d", got)
	}
	if got := scheduledCount(c, "growth_product_outbox", bson.M{}); got != 0 {
		c.scheduledFail("empty timer message queued growth product event: %d", got)
	}

	res = scheduledRunOnce(c, nil, 0)
	logs = scheduledParseLogs(c, res)
	if got := len(scheduledMatchingLogs(logs, "error", "timer", "Error parsing timer from cache")); got != 2 {
		c.scheduledFail("replay parse error logs=%d want2", got)
	}
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:later", "2")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:legacy", "72")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:due", "0")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat-unit:due", "minutes")
	scheduledRedisRequireAbsent(c, "timer:channel:"+channel+":heartbeat:off")
	scheduledRedisRequireAbsent(c, "worker:timer:lock")
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "command"}); got != 2 {
		c.scheduledFail("replay command activity rows=%d want2", got)
	}
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": deletedChannel, "kind": "command"}); got != 0 {
		c.scheduledFail("replay deleted channel command activity rows=%d want0", got)
	}
	scheduledRequireActivityLogsCount(c, "timer offline tick replay", 2)
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"kind": "bot_message"}); got != 0 {
		c.scheduledFail("replay created bot_message rows: %d", got)
	}
}

func scheduledTimerSendFailureActivity(c *scheduledCase) {
	scheduledReset(c)
	channel := "canal-fallo-ñ😀"
	streamerName := "Streamer Ñandú😀 你好"
	timerName := "Hidratación enviada😀 你好 e\u0301"
	timerMessage := "\uFEFF  Recuerda beber agua, ñandú😀 e\u0301 你好 \u00A0"
	trimmedMessage := "Recuerda beber agua, ñandú😀 e\u0301 你好"
	lockKey := "scheduled:timer:lock:send-failure"

	scheduledInsert(c, "users", bson.D{
		{Key: "_id", Value: "scheduled-timer-failure-user"},
		{Key: "accounts", Value: bson.A{
			bson.M{"type": "twitch", "id": channel, "name": streamerName},
		}},
	})
	if err := c.s.Redis.HSet(c.ctx, "accounts:twitch:"+channel+":data",
		"id", channel,
		"name", streamerName,
		"plan_tier", "pro",
		"actived", "true",
		"has_permissions", "true",
		"chat_enabled", "true",
	).Err(); err != nil {
		c.scheduledFail("seed failure streamer cache: %v", err)
	}
	// A non-string app token key makes the baseline token lookup return null
	// before any OAuth or Helix request. The child env also carries no Twitch
	// credentials, so this exercises the exact no_token failure without
	// contacting a provider.
	if err := c.s.Redis.HSet(c.ctx, "app:twitch:token", "unusable", "1").Err(); err != nil {
		c.scheduledFail("seed unusable app token cache: %v", err)
	}
	if err := c.s.Redis.SAdd(c.ctx, "timer:active", channel).Err(); err != nil {
		c.scheduledFail("seed failure timer:active: %v", err)
	}
	dueTimer := scheduledJSON(c, map[string]any{
		"_id": "due", "name": timerName, "frequency": 1, "frequencyUnit": "minutes",
		"message": timerMessage, "active": true,
	})
	if err := c.s.Redis.HSet(c.ctx, "timer:channel:"+channel+":timers", "due", dueTimer).Err(); err != nil {
		c.scheduledFail("seed failure timer hash: %v", err)
	}

	started := time.Now().UTC()
	res := scheduledRunOnce(c, map[string]string{"TIMER_WORKER_LOCK_KEY": lockKey}, 0)
	ended := time.Now().UTC()
	logs := scheduledParseLogs(c, res)
	if got := len(scheduledMatchingLogs(logs, "error", "timer", "Error processing timer")); got != 0 {
		c.scheduledFail("send-failure processing error logs=%d: %+v", got, logs)
	}
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:due", "0")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat-unit:due", "minutes")
	scheduledRedisRequireAbsent(c, lockKey)
	scheduledRequireActivityLogsCount(c, "timer send failure", 2)

	commandRow := scheduledRequireDoc(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "command"})
	if commandRow["name"] != timerName || commandRow["outcome"] != "failed" ||
		commandRow["reason"] != "send_failed" || commandRow["service"] != "cron" {
		c.scheduledFail("unexpected failed command activity fields: %+v", commandRow)
	}
	for _, key := range []string{"actorID", "actorLogin", "actorName", "text", "ref"} {
		if value, ok := commandRow[key].(string); !ok || value != "" {
			c.scheduledFail("failed command activity %s=%#v want empty string", key, commandRow[key])
		}
	}
	commandData := scheduledDocMap(c, commandRow["data"], "failed command activity data")
	if len(commandData) != 3 || commandData["func"] != "timer" || commandData["trigger"] != "timer" ||
		commandData["error"] != "Failed to get Twitch app token" {
		c.scheduledFail("unexpected failed command activity data=%+v", commandData)
	}
	commandAt := scheduledTimeValue(c, commandRow["at"], "failed command at")
	if commandAt.Before(started.Add(-2*time.Second)) || commandAt.After(ended.Add(2*time.Second)) {
		c.scheduledFail("failed command at=%s outside run window %s..%s", commandAt, started, ended)
	}
	commandExpires := scheduledTimeValue(c, commandRow["expiresAt"], "failed command expiresAt")
	if !commandExpires.Equal(commandAt.Add(30 * 24 * time.Hour)) {
		c.scheduledFail("failed command expiresAt=%s want %s", commandExpires, commandAt.Add(30*24*time.Hour))
	}

	botRow := scheduledRequireDoc(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "bot_message"})
	if botRow["name"] != "timer" || botRow["outcome"] != "failed" ||
		botRow["reason"] != "no_token" || botRow["service"] != "cron" {
		c.scheduledFail("unexpected failed bot_message fields: %+v", botRow)
	}
	if botRow["text"] != trimmedMessage {
		c.scheduledFail("failed bot_message text=%q want %q", botRow["text"], trimmedMessage)
	}
	if botRow["ref"] != "" {
		c.scheduledFail("failed bot_message ref=%#v want empty", botRow["ref"])
	}
	for _, key := range []string{"actorID", "actorLogin", "actorName"} {
		if value, ok := botRow[key].(string); !ok || value != "" {
			c.scheduledFail("failed bot_message %s=%#v want empty string", key, botRow[key])
		}
	}
	botData := scheduledDocMap(c, botRow["data"], "failed bot_message data")
	if len(botData) != 1 || botData["origin"] != "timer" {
		c.scheduledFail("unexpected failed bot_message data=%+v", botData)
	}
	botAt := scheduledTimeValue(c, botRow["at"], "failed bot_message at")
	if botAt.Before(started.Add(-2*time.Second)) || botAt.After(ended.Add(2*time.Second)) {
		c.scheduledFail("failed bot_message at=%s outside run window %s..%s", botAt, started, ended)
	}
	botExpires := scheduledTimeValue(c, botRow["expiresAt"], "failed bot_message expiresAt")
	if !botExpires.Equal(botAt.Add(30 * 24 * time.Hour)) {
		c.scheduledFail("failed bot_message expiresAt=%s want %s", botExpires, botAt.Add(30*24*time.Hour))
	}
	if got := scheduledCount(c, "growth_outbox", bson.M{}); got != 0 {
		c.scheduledFail("failed timer message queued growth runtime event: %d", got)
	}
	if got := scheduledCount(c, "growth_product_outbox", bson.M{}); got != 0 {
		c.scheduledFail("failed timer message queued growth product event: %d", got)
	}
}

func scheduledTimerAvailabilityRecovery(c *scheduledCase) {
	scheduledReset(c)
	lockKey := "scheduled:timer:lock:availability"
	now := time.Now().UTC()
	past := now.Add(-10 * time.Minute)
	future := now.Add(2 * time.Hour)
	commandID := scheduledObjectID(c, "64b7a0f1c2d3e4f5a6b7c8da")
	channel := "canal-avail-ñ😀"
	futureChannel := "canal-avail-future"
	cmd := "drop"
	futureCmd := "stay"
	pastMillis := past.UnixMilli()
	futureMillis := future.UnixMilli()

	scheduledInsert(c, "commands",
		bson.D{
			{Key: "_id", Value: commandID},
			{Key: "channelID", Value: channel},
			{Key: "cmd", Value: cmd},
			{Key: "activation", Value: "chat"},
			{Key: "enabled", Value: false},
			{Key: "availability", Value: bson.D{
				{Key: "token", Value: "tok-old-ñ😀"},
				{Key: "previousEnabled", Value: true},
				{Key: "restoreAt", Value: bson.DateTime(pastMillis)},
				{Key: "pending", Value: true},
				{Key: "nextAt", Value: bson.DateTime(pastMillis)},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-avail-future"},
			{Key: "channelID", Value: futureChannel},
			{Key: "cmd", Value: futureCmd},
			{Key: "activation", Value: "chat"},
			{Key: "enabled", Value: false},
			{Key: "availability", Value: bson.D{
				{Key: "token", Value: "tok-future"},
				{Key: "previousEnabled", Value: false},
				{Key: "restoreAt", Value: nil},
				{Key: "pending", Value: true},
				{Key: "nextAt", Value: bson.DateTime(futureMillis)},
			}},
		},
	)
	cacheKey := channel + ":commands:" + cmd
	futureCacheKey := futureChannel + ":commands:" + futureCmd
	if err := c.s.Redis.Set(c.ctx, cacheKey, "cached-command-value", 0).Err(); err != nil {
		c.scheduledFail("seed command cache: %v", err)
	}
	if err := c.s.Redis.Set(c.ctx, futureCacheKey, "cached-future-value", 0).Err(); err != nil {
		c.scheduledFail("seed future command cache: %v", err)
	}
	env := scheduledEnv(map[string]string{
		"TIMER_WORKER_LOCK_KEY":         lockKey,
		"TIMER_WORKER_LOCK_TTL_SECONDS": "120",
	})

	res := scheduledRunOnce(c, env, 0)
	logs := scheduledParseLogs(c, res)
	if len(scheduledMatchingLogs(logs, "error", "timer", "Availability recovery failed")) != 0 {
		c.scheduledFail("availability recovery logged failure: %+v", logs)
	}
	scheduledRedisRequireAbsent(c, cacheKey)
	scheduledRedisRequireString(c, futureCacheKey, "cached-future-value")
	scheduledRedisRequireAbsent(c, lockKey)

	restored := scheduledRequireDoc(c, "commands", bson.M{"_id": commandID})
	if restored["enabled"] != true {
		c.scheduledFail("availability restore did not enable command: %+v", restored)
	}
	if _, exists := restored["availability"]; exists {
		c.scheduledFail("restored availability state was not cleared: %+v", restored)
	}
	if _, exists := restored["availabilityLease"]; exists {
		c.scheduledFail("availability lease was not released: %+v", restored)
	}
	futureDoc := scheduledRequireDoc(c, "commands", bson.M{"_id": "scheduled-avail-future"})
	if futureDoc["enabled"] != false {
		c.scheduledFail("future availability doc changed enabled: %+v", futureDoc)
	}
	state := scheduledDocMap(c, futureDoc["availability"], "future availability")
	if state["token"] != "tok-future" || state["pending"] != true || state["previousEnabled"] != false {
		c.scheduledFail("future availability doc changed state: %+v", state)
	}
	if got := scheduledTimeMillis(c, state["nextAt"], "future.nextAt"); got != futureMillis {
		c.scheduledFail("future nextAt=%d want %d", got, futureMillis)
	}

	res = scheduledRunOnce(c, env, 0)
	logs = scheduledParseLogs(c, res)
	if len(scheduledMatchingLogs(logs, "error", "timer", "Availability recovery failed")) != 0 {
		c.scheduledFail("availability replay logged failure: %+v", logs)
	}
	scheduledRedisRequireAbsent(c, cacheKey)
	scheduledRedisRequireString(c, futureCacheKey, "cached-future-value")
	scheduledRedisRequireAbsent(c, lockKey)
	repeated := scheduledRequireDoc(c, "commands", bson.M{"_id": commandID})
	if repeated["enabled"] != true {
		c.scheduledFail("availability replay changed enabled: %+v", repeated)
	}
	if _, exists := repeated["availability"]; exists {
		c.scheduledFail("availability replay recreated state: %+v", repeated)
	}
	if _, exists := repeated["availabilityLease"]; exists {
		c.scheduledFail("availability replay left lease: %+v", repeated)
	}
	repeatedFuture := scheduledRequireDoc(c, "commands", bson.M{"_id": "scheduled-avail-future"})
	repeatedState := scheduledDocMap(c, repeatedFuture["availability"], "repeated future availability")
	if repeatedState["token"] != "tok-future" {
		c.scheduledFail("availability replay changed future state: %+v", repeatedState)
	}
}

func scheduledTimerLockRetryAndRelease(c *scheduledCase) {
	scheduledReset(c)
	scheduledSeedActivityLogsSentinel(c)
	lockKey := "scheduled:timer:lock:ñ😀"
	if err := c.s.Redis.Set(c.ctx, lockKey, "other-owner", 4000*time.Millisecond).Err(); err != nil {
		c.scheduledFail("seed contended timer lock: %v", err)
	}
	env := scheduledEnv(map[string]string{
		"TIMER_WORKER_LOCK_KEY":      lockKey,
		"TIMER_WORKER_LOCK_RETRY_MS": "2000",
	})
	started := time.Now()
	res := scheduledRunOnce(c, env, 0)
	elapsed := time.Since(started)
	if elapsed < 1500*time.Millisecond {
		c.scheduledFail("timer lock contention returned too quickly: %s", elapsed)
	}
	logs := scheduledParseLogs(c, res)
	warns := scheduledMatchingLogs(logs, "warn", "timer", "Another timer worker is active. Waiting for lock.")
	if len(warns) != 1 {
		c.scheduledFail("timer contention warnings=%d logs=%+v", len(warns), logs)
	}
	scheduledRequireStringField(c, warns[0], "lockKey", lockKey)
	scheduledRequireNumberField(c, warns[0], "retryInMs", 2000)
	scheduledRedisRequireAbsent(c, lockKey)
	scheduledRequireActivityLogsOnlySentinel(c, "timer lock retry empty tick")
}

func scheduledDocMap(c *scheduledCase, value any, label string) map[string]any {
	switch typed := value.(type) {
	case bson.M:
		return map[string]any(typed)
	case map[string]any:
		return typed
	case bson.D:
		out := make(map[string]any, len(typed))
		for _, entry := range typed {
			out[entry.Key] = entry.Value
		}
		return out
	default:
		c.scheduledFail("%s is not a map: %#v", label, value)
		return nil
	}
}
