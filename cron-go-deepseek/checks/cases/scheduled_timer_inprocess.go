package main

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	timerworker "dimacron/internal/jobs/timer"
	"dimacron/internal/platform"
)

func scheduledTimerInProcess(c *scheduledCase) {
	scheduledReset(c)
	label := "timer non-empty chat delivery"
	now := scheduledInProcNow()
	clock := &scheduledInProcClock{now: now}
	logger := &scheduledInProcLogger{}
	doer := &scheduledInProcHTTPDoer{}
	channel := "scheduled-inproc-timer-ñ😀"
	streamerName := "Streamer Ñandú😀 你好"
	timerName := "Hidratación😀 你好 e\u0301"
	timerMessage := "Recuerda beber agua, ñandú😀 e\u0301 你好"
	lockKey := "scheduled:inproc:timer:lock:delivery"

	scheduledInsert(c, "users", bson.D{
		{Key: "_id", Value: "scheduled-inproc-timer-user"},
		{Key: "plan_tier", Value: "pro"},
		{Key: "accounts", Value: bson.A{
			bson.M{
				"type":                   "twitch",
				"id":                     channel,
				"name":                   streamerName,
				"actived":                true,
				"chat_enabled":           true,
				"has_permissions":        true,
				"up_to_date_permissions": true,
			},
		}},
	})
	if err := c.s.Redis.SAdd(c.ctx, "timer:active", channel).Err(); err != nil {
		c.scheduledFail("in-process %s: seed timer:active: %v", label, err)
	}
	timersHash := "timer:channel:" + channel + ":timers"
	dueRaw := scheduledJSON(c, map[string]any{
		"_id":           "due",
		"name":          timerName,
		"frequency":     1,
		"frequencyUnit": "minutes",
		"message":       timerMessage,
		"active":        true,
	})
	laterRaw := scheduledJSON(c, map[string]any{
		"_id":           "later",
		"name":          "later",
		"frequency":     5,
		"frequencyUnit": "minutes",
		"message":       "Later message",
		"active":        true,
	})
	offRaw := scheduledJSON(c, map[string]any{
		"_id":           "off",
		"name":          "off",
		"frequency":     1,
		"frequencyUnit": "minutes",
		"message":       "Off message",
		"active":        false,
	})
	if err := c.s.Redis.HSet(c.ctx, timersHash, "due", dueRaw, "later", laterRaw, "off", offRaw).Err(); err != nil {
		c.scheduledFail("in-process %s: seed timer hash: %v", label, err)
	}

	fake := newScheduledInProcTwitch(func(_ context.Context, call scheduledInProcTwitchCall) (platform.HelixResponse, error) {
		if call.Path == "chat/messages" {
			return scheduledInProcHelix(http.StatusOK, `{"data":[{"message_id":"sched-timer-msg-1","is_sent":true}]}`), nil
		}
		return platform.HelixResponse{}, fmt.Errorf("in-process %s: unexpected Twitch call %s %s", label, call.Method, call.Path)
	})
	vars := map[string]string{
		"NODE_ENV":                      "production",
		"TIMER_WORKER_INTERVAL_MS":      "60000",
		"TIMER_WORKER_RUN_ON_START":     "true",
		"TIMER_WORKER_LOCK_KEY":         lockKey,
		"TIMER_WORKER_LOCK_TTL_SECONDS": "120",
		"TIMER_WORKER_LOCK_RETRY_MS":    "2000",
	}
	env := scheduledInProcEnv(c, "timer", vars, clock, fake, doer, logger)
	scheduledInProcRun(c, label, func(ctx context.Context) error {
		return timerworker.Run(ctx, env)
	})
	scheduledInProcRequireNoHTTP(c, label, doer)

	calls := fake.scheduledCalls()
	if len(calls) != 1 {
		c.scheduledFail("in-process %s: Twitch calls=%d want=1 calls=%+v", label, len(calls), calls)
	}
	scheduledInProcRequireTwitchCalls(c, label, calls, []scheduledExpectedHelixCall{{
		Auth:   platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		Method: http.MethodPost,
		Path:   "chat/messages",
		Query:  nil,
		Body: map[string]any{
			"broadcaster_id":  channel,
			"sender_id":       "698614112",
			"message":         timerMessage,
			"for_source_only": true,
		},
	}})

	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:due", "0")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat-unit:due", "minutes")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat:later", "1")
	scheduledRedisRequireString(c, "timer:channel:"+channel+":heartbeat-unit:later", "minutes")
	scheduledRedisRequireAbsent(c, "timer:channel:"+channel+":heartbeat:off")
	scheduledRedisRequireAbsent(c, "timer:channel:"+channel+":heartbeat-unit:off")
	scheduledRedisRequireAbsent(c, lockKey)

	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "command"}); got != 1 {
		c.scheduledFail("in-process %s: command activity rows=%d want=1", label, got)
	}
	commandRow := scheduledRequireDoc(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "command"})
	if commandRow["name"] != timerName || commandRow["outcome"] != "ok" || commandRow["reason"] != "" || commandRow["service"] != "cron" {
		c.scheduledFail("in-process %s: unexpected command activity row=%+v", label, commandRow)
	}
	for _, key := range []string{"actorID", "actorLogin", "actorName", "text", "ref"} {
		if value, ok := commandRow[key].(string); !ok || value != "" {
			c.scheduledFail("in-process %s: command activity %s=%#v want empty string", label, key, commandRow[key])
		}
	}
	commandData := scheduledDocMap(c, commandRow["data"], "timer command data")
	if commandData["func"] != "timer" || commandData["trigger"] != "timer" {
		c.scheduledFail("in-process %s: command activity data=%+v", label, commandData)
	}
	if _, exists := commandData["error"]; exists {
		c.scheduledFail("in-process %s: ok command activity has error=%+v", label, commandData)
	}
	if at := scheduledTimeMillis(c, commandRow["at"], "command at"); at != now.UnixMilli() {
		c.scheduledFail("in-process %s: command at=%d want=%d", label, at, now.UnixMilli())
	}
	if expiresAt := scheduledTimeMillis(c, commandRow["expiresAt"], "command expiresAt"); expiresAt != now.Add(30*24*time.Hour).UnixMilli() {
		c.scheduledFail("in-process %s: command expiresAt=%d want=%d", label, expiresAt, now.Add(30*24*time.Hour).UnixMilli())
	}

	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "bot_message"}); got != 1 {
		c.scheduledFail("in-process %s: bot_message rows=%d want=1", label, got)
	}
	botRow := scheduledRequireDoc(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "bot_message"})
	if botRow["name"] != "timer" || botRow["outcome"] != "ok" || botRow["reason"] != "" || botRow["service"] != "cron" {
		c.scheduledFail("in-process %s: unexpected bot_message row=%+v", label, botRow)
	}
	if botRow["text"] != timerMessage {
		c.scheduledFail("in-process %s: bot_message text=%q want=%q", label, botRow["text"], timerMessage)
	}
	if botRow["ref"] != "sched-timer-msg-1" {
		c.scheduledFail("in-process %s: bot_message ref=%v want sched-timer-msg-1", label, botRow["ref"])
	}
	if botRow["actorID"] != "" || botRow["actorLogin"] != "" || botRow["actorName"] != "" {
		c.scheduledFail("in-process %s: bot_message actor fields=%+v", label, botRow)
	}
	botData := scheduledDocMap(c, botRow["data"], "timer bot_message data")
	if len(botData) != 2 || botData["origin"] != "timer" || botData["messageId"] != "sched-timer-msg-1" {
		c.scheduledFail("in-process %s: bot_message data=%+v", label, botData)
	}
	if at := scheduledTimeMillis(c, botRow["at"], "bot_message at"); at != now.UnixMilli() {
		c.scheduledFail("in-process %s: bot_message at=%d want=%d", label, at, now.UnixMilli())
	}
	if expiresAt := scheduledTimeMillis(c, botRow["expiresAt"], "bot_message expiresAt"); expiresAt != now.Add(30*24*time.Hour).UnixMilli() {
		c.scheduledFail("in-process %s: bot_message expiresAt=%d want=%d", label, expiresAt, now.Add(30*24*time.Hour).UnixMilli())
	}
	scheduledRequireActivityLogsCount(c, "in-process "+label, 2)

	if got := scheduledCount(c, "growth_outbox", bson.M{}); got != 0 {
		c.scheduledFail("in-process %s: growth_outbox rows=%d want=0", label, got)
	}
	if got := scheduledCount(c, "growth_product_outbox", bson.M{}); got != 0 {
		c.scheduledFail("in-process %s: growth_product_outbox rows=%d want=0", label, got)
	}
	scheduledInProcRequireNoLogsAtLevel(c, label, logger, "warn", "error", "fatal")
	scheduledInProcPass("timer", "non-empty timer chat delivery with exact outbound call and activity state")
}
