package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/jobs/temporaryroles"
	"dimacron/internal/platform"
)

func scheduledTemporaryRolesInProcess(c *scheduledCase) {
	scheduledTemporaryRolesInProcessSuccess(c)
	scheduledTemporaryRolesInProcessDefinitiveDiscard(c)
	scheduledTemporaryRolesInProcessLiveRetry(c)
}

func scheduledTemporaryRolesInProcessSuccess(c *scheduledCase) {
	scheduledReset(c)
	label := "temporary-roles success/live flush"
	now := scheduledInProcNow()
	past := now.Add(-2 * time.Hour)
	clock := &scheduledInProcClock{now: now}
	logger := &scheduledInProcLogger{}
	doer := &scheduledInProcHTTPDoer{}
	liveChannel := "scheduled-inproc-live-ñ😀"
	offlineChannel := "scheduled-inproc-offline-你好"
	lockKey := "scheduled:inproc:roles:lock:success"

	// Bot-message activity rows are kept only for channels that still have a
	// Twitch account (activity_log.dropRowsWithoutAccount).
	scheduledInsert(c, "users", bson.D{
		{Key: "_id", Value: "scheduled-inproc-roles-live-user"},
		{Key: "accounts", Value: bson.A{
			bson.M{"type": "twitch", "id": liveChannel},
		}},
	})
	scheduledInsert(c, "vips",
		bson.D{
			{Key: "_id", Value: "scheduled-inproc-vip-live"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: liveChannel},
			{Key: "userID", Value: "vip-live-ñ😀"},
			{Key: "username", Value: "@Ñandú😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-inproc-vip-offline"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: offlineChannel},
			{Key: "userID", Value: "vip-offline-1"},
			{Key: "username", Value: "Apagado e\u0301"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
	)
	scheduledInsert(c, "temporary_moderators",
		bson.D{
			{Key: "_id", Value: "scheduled-inproc-mod-live"},
			{Key: "channelID", Value: liveChannel},
			{Key: "userID", Value: "mod-live-1"},
			{Key: "username", Value: "Mod_Ñ😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
	)

	idsKey := "twitch:" + liveChannel + ":moderators:ids"
	loginsKey := "twitch:" + liveChannel + ":moderators:logins"
	mappingKey := "twitch:" + liveChannel + ":moderators:mapping"
	if err := c.s.Redis.SAdd(c.ctx, idsKey, "mod-live-1", "other-mod-id").Err(); err != nil {
		c.scheduledFail("in-process %s: seed moderator ids cache: %v", label, err)
	}
	if err := c.s.Redis.SAdd(c.ctx, loginsKey, "mod_ñ😀", "otro").Err(); err != nil {
		c.scheduledFail("in-process %s: seed moderator logins cache: %v", label, err)
	}
	if err := c.s.Redis.HSet(c.ctx, mappingKey, "mod_ñ😀", "mod-live-1", "otro", "other-mod-id").Err(); err != nil {
		c.scheduledFail("in-process %s: seed moderator mapping cache: %v", label, err)
	}
	liveBoard := scheduledJSON(c, []any{map[string]any{
		"channelID": liveChannel,
		"title":     "Synthetic ñ😀",
		"gameName":  "Test",
		"viewers":   42,
		"startedAt": "2026-12-17T11:00:00.000Z",
		"fetchedAt": "2026-12-17T12:00:00.000Z",
	}})
	if err := c.s.Redis.Set(c.ctx, "site:analytics:live:channels", liveBoard, 0).Err(); err != nil {
		c.scheduledFail("in-process %s: seed live board: %v", label, err)
	}

	fake := newScheduledInProcTwitch(func(_ context.Context, call scheduledInProcTwitchCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "channels/vips":
			return scheduledInProcHelix(http.StatusNoContent, ""), nil
		case "moderation/moderators":
			return scheduledInProcHelix(http.StatusNoContent, ""), nil
		case "chat/messages":
			return scheduledInProcHelix(http.StatusOK, `{"data":[{"message_id":"sched-role-msg-1","is_sent":true}]}`), nil
		default:
			return platform.HelixResponse{}, fmt.Errorf("unexpected Twitch path %s", call.Path)
		}
	})
	vars := map[string]string{
		"NODE_ENV":                                "production",
		"TEMPORARY_ROLES_BATCH_SIZE":              "100",
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         lockKey,
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "120",
		"TEMPORARY_ROLES_RUN_ON_START":            "true",
	}
	env := scheduledInProcEnv(c, "temporary-roles", vars, clock, fake, doer, logger)
	scheduledInProcRun(c, label, func(ctx context.Context) error {
		return temporaryroles.Run(ctx, env)
	})
	scheduledInProcRequireNoHTTP(c, label, doer)

	if got := scheduledCount(c, "vips", bson.M{}); got != 0 {
		c.scheduledFail("in-process %s: vips remaining=%d", label, got)
	}
	if got := scheduledCount(c, "temporary_moderators", bson.M{}); got != 0 {
		c.scheduledFail("in-process %s: temporary moderators remaining=%d", label, got)
	}
	scheduledRedisRequireAbsent(c, "twitch:temporary-roles:pending-announcements:"+liveChannel)
	offlinePendingKey := "twitch:temporary-roles:pending-announcements:" + offlineChannel
	items, err := c.s.Redis.LRange(c.ctx, offlinePendingKey, 0, -1).Result()
	if err != nil {
		c.scheduledFail("in-process %s: read offline pending announcements: %v", label, err)
	}
	wantOffline := "{\"role\":\"vip\",\"username\":\"apagado e\u0301\",\"userID\":\"vip-offline-1\",\"removedAt\":\"2026-12-17T12:00:00.000Z\"}"
	if len(items) != 1 || items[0] != wantOffline {
		c.scheduledFail("in-process %s: offline pending=%v want=[%s]", label, items, wantOffline)
	}
	if ttl, err := c.s.Redis.TTL(c.ctx, offlinePendingKey).Result(); err != nil || ttl <= 13*24*time.Hour || ttl > 14*24*time.Hour {
		c.scheduledFail("in-process %s: offline pending ttl=%s err=%v", label, ttl, err)
	}

	ids, err := c.s.Redis.SMembers(c.ctx, idsKey).Result()
	if err != nil {
		c.scheduledFail("in-process %s: read moderator ids cache: %v", label, err)
	}
	scheduledInProcRequireStringSet(c, label+" moderator ids cache", ids, []string{"other-mod-id"})
	logins, err := c.s.Redis.SMembers(c.ctx, loginsKey).Result()
	if err != nil {
		c.scheduledFail("in-process %s: read moderator logins cache: %v", label, err)
	}
	scheduledInProcRequireStringSet(c, label+" moderator logins cache", logins, []string{"otro"})
	mapping, err := c.s.Redis.HGetAll(c.ctx, mappingKey).Result()
	if err != nil {
		c.scheduledFail("in-process %s: read moderator mapping cache: %v", label, err)
	}
	scheduledInProcRequireStringMap(c, label+" moderator mapping cache", mapping, map[string]string{"otro": "other-mod-id"})

	// Both expired VIP records are removed with one direct DELETE each
	// (including the offline channel); only the live channel's pending
	// announcements are flushed, to two chat messages. No retry wrapper runs.
	calls := fake.scheduledCalls()
	if len(calls) != 5 {
		c.scheduledFail("in-process %s: Twitch calls=%d want=5 calls=%+v", label, len(calls), calls)
	}
	authStreamer := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: liveChannel}
	authStreamerOffline := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: offlineChannel}
	authApp := platform.TwitchAuth{Kind: platform.TwitchAuthApp}
	deleteVips := scheduledInProcCallsForPath(calls, "channels/vips")
	scheduledInProcRequireTwitchCallsAnyOrder(c, label+" VIP removal calls", deleteVips, []scheduledExpectedHelixCall{
		{
			Auth:   authStreamer,
			Method: http.MethodDelete,
			Path:   "channels/vips",
			Query:  url.Values{"user_id": {"vip-live-ñ😀"}, "broadcaster_id": {liveChannel}},
			Body:   nil,
		},
		{
			Auth:   authStreamerOffline,
			Method: http.MethodDelete,
			Path:   "channels/vips",
			Query:  url.Values{"user_id": {"vip-offline-1"}, "broadcaster_id": {offlineChannel}},
			Body:   nil,
		},
	})
	deleteMods := scheduledInProcCallsForPath(calls, "moderation/moderators")
	scheduledInProcRequireTwitchCalls(c, label+" moderator removal call", deleteMods, []scheduledExpectedHelixCall{{
		Auth:   authStreamer,
		Method: http.MethodDelete,
		Path:   "moderation/moderators",
		Query:  url.Values{"user_id": {"mod-live-1"}, "broadcaster_id": {liveChannel}},
		Body:   nil,
	}})
	vipText := "@ñandú😀 has been removed from VIP"
	modText := "@mod_ñ😀 has been removed from moderator"
	chats := scheduledInProcCallsForPath(calls, "chat/messages")
	scheduledInProcRequireTwitchCalls(c, label+" announcement calls", chats, []scheduledExpectedHelixCall{
		{
			Auth:   authApp,
			Method: http.MethodPost,
			Path:   "chat/messages",
			Query:  nil,
			Body: map[string]any{
				"broadcaster_id":  liveChannel,
				"sender_id":       "698614112",
				"message":         vipText,
				"for_source_only": true,
			},
		},
		{
			Auth:   authApp,
			Method: http.MethodPost,
			Path:   "chat/messages",
			Query:  nil,
			Body: map[string]any{
				"broadcaster_id":  liveChannel,
				"sender_id":       "698614112",
				"message":         modText,
				"for_source_only": true,
			},
		},
	})
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": liveChannel, "kind": "bot_message"}); got != 2 {
		c.scheduledFail("in-process %s: bot_message rows=%d want=2", label, got)
	}
	scheduledRolesInProcRequireBotMessage(c, label, liveChannel, vipText, now)
	scheduledRolesInProcRequireBotMessage(c, label, liveChannel, modText, now)
	scheduledRequireActivityLogsCount(c, "in-process "+label, 2)
	scheduledRedisRequireAbsent(c, lockKey)
	scheduledInProcRequireNoLog(c, label, logger, "warn", "temporary_roles", "Failed removing expired VIP role; will retry")
	scheduledInProcRequireNoLog(c, label, logger, "warn", "temporary_roles", "Failed removing expired moderator role; will retry")
	scheduledInProcRequireNoLog(c, label, logger, "warn", "temporary_roles", "Failed flushing pending role removal announcements for live channel")
	processed := scheduledInProcRequireLog(c, label, logger, "info", "temporary_roles", "Processed expired temporary roles")
	scheduledInProcRequireLogString(c, label, processed, "reason", "run_once")
	scheduledInProcRequireLogNumber(c, label, processed, "removedVips", 2)
	scheduledInProcRequireLogNumber(c, label, processed, "removedModerators", 1)
	scheduledInProcPass("temporary-roles", "successful VIP/moderator removal and live/offline announcements")
}

func scheduledTemporaryRolesInProcessDefinitiveDiscard(c *scheduledCase) {
	scheduledReset(c)
	scheduledSeedActivityLogsSentinel(c)
	label := "temporary-roles definitive API error discard"
	now := scheduledInProcNow()
	past := now.Add(-2 * time.Hour)
	clock := &scheduledInProcClock{now: now}
	logger := &scheduledInProcLogger{}
	doer := &scheduledInProcHTTPDoer{}
	channel := "scheduled-inproc-def-ñ😀"
	lockKey := "scheduled:inproc:roles:lock:definitive"

	scheduledInsert(c, "vips",
		bson.D{
			{Key: "_id", Value: "scheduled-inproc-def-vip"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "def-vip"},
			{Key: "username", Value: "@Definitivo😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-inproc-retry-vip"},
			{Key: "vip", Value: true},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "retry-vip"},
			{Key: "username", Value: "Retry😀"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
	)
	scheduledInsert(c, "temporary_moderators",
		bson.D{
			{Key: "_id", Value: "scheduled-inproc-def-mod"},
			{Key: "channelID", Value: channel},
			{Key: "userID", Value: "def-mod"},
			{Key: "username", Value: "ModDef"},
			{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
		},
	)

	fake := newScheduledInProcTwitch(func(_ context.Context, call scheduledInProcTwitchCall) (platform.HelixResponse, error) {
		userID := ""
		if call.Query != nil {
			userID = call.Query.Get("user_id")
		}
		switch call.Path {
		case "channels/vips":
			switch userID {
			case "def-vip":
				return scheduledInProcHelix(http.StatusNotFound, `{"error":"NotFound","status":404,"message":"The user is not a VIP"}`), nil
			case "retry-vip":
				return scheduledInProcHelix(http.StatusInternalServerError, `{"error":"InternalServerError","status":500,"message":"synthetic transient failure"}`), nil
			}
		case "moderation/moderators":
			if userID == "def-mod" {
				return scheduledInProcHelix(http.StatusNotFound, `{"error":"NotFound","status":404,"message":"The user is not a moderator"}`), nil
			}
		}
		return platform.HelixResponse{}, fmt.Errorf("unexpected Twitch call %s user_id=%q", call.Path, userID)
	})
	vars := map[string]string{
		"NODE_ENV":                                "production",
		"TEMPORARY_ROLES_BATCH_SIZE":              "100",
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         lockKey,
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "120",
		"TEMPORARY_ROLES_RUN_ON_START":            "true",
	}
	env := scheduledInProcEnv(c, "temporary-roles", vars, clock, fake, doer, logger)
	scheduledInProcRun(c, label, func(ctx context.Context) error {
		return temporaryroles.Run(ctx, env)
	})
	scheduledInProcRequireNoHTTP(c, label, doer)

	if got := scheduledCount(c, "vips", bson.M{}); got != 1 {
		c.scheduledFail("in-process %s: vips remaining=%d want=1", label, got)
	}
	scheduledRequireDoc(c, "vips", bson.M{"_id": "scheduled-inproc-retry-vip"})
	if got := scheduledCount(c, "temporary_moderators", bson.M{}); got != 0 {
		c.scheduledFail("in-process %s: temporary moderators remaining=%d want=0", label, got)
	}
	pendingKey := "twitch:temporary-roles:pending-announcements:" + channel
	items, err := c.s.Redis.LRange(c.ctx, pendingKey, 0, -1).Result()
	if err != nil {
		c.scheduledFail("in-process %s: read pending announcements: %v", label, err)
	}
	wantItems := []string{
		`{"role":"vip","username":"definitivo😀","userID":"def-vip","removedAt":"2026-12-17T12:00:00.000Z"}`,
		`{"role":"moderator","username":"moddef","userID":"def-mod","removedAt":"2026-12-17T12:00:00.000Z"}`,
	}
	if len(items) != len(wantItems) || items[0] != wantItems[0] || items[1] != wantItems[1] {
		c.scheduledFail("in-process %s: pending=%v want=%v", label, items, wantItems)
	}
	if ttl, err := c.s.Redis.TTL(c.ctx, pendingKey).Result(); err != nil || ttl <= 13*24*time.Hour || ttl > 14*24*time.Hour {
		c.scheduledFail("in-process %s: pending ttl=%s err=%v", label, ttl, err)
	}

	calls := fake.scheduledCalls()
	if len(calls) != 3 {
		c.scheduledFail("in-process %s: Twitch calls=%d want=3 calls=%+v", label, len(calls), calls)
	}
	authStreamer := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channel}
	deleteVips := scheduledInProcCallsForPath(calls, "channels/vips")
	scheduledInProcRequireTwitchCallsAnyOrder(c, label+" VIP discard/retry calls", deleteVips, []scheduledExpectedHelixCall{
		{
			Auth:   authStreamer,
			Method: http.MethodDelete,
			Path:   "channels/vips",
			Query:  url.Values{"user_id": {"def-vip"}, "broadcaster_id": {channel}},
			Body:   nil,
		},
		{
			Auth:   authStreamer,
			Method: http.MethodDelete,
			Path:   "channels/vips",
			Query:  url.Values{"user_id": {"retry-vip"}, "broadcaster_id": {channel}},
			Body:   nil,
		},
	})
	deleteMods := scheduledInProcCallsForPath(calls, "moderation/moderators")
	scheduledInProcRequireTwitchCalls(c, label+" moderator discard call", deleteMods, []scheduledExpectedHelixCall{{
		Auth:   authStreamer,
		Method: http.MethodDelete,
		Path:   "moderation/moderators",
		Query:  url.Values{"user_id": {"def-mod"}, "broadcaster_id": {channel}},
		Body:   nil,
	}})
	if chats := scheduledInProcCallsForPath(calls, "chat/messages"); len(chats) != 0 {
		c.scheduledFail("in-process %s: offline channel produced chat calls: %+v", label, chats)
	}
	scheduledRequireActivityLogsOnlySentinel(c, "in-process "+label)
	vipWarns := logger.scheduledMatching("warn", "temporary_roles", "Failed removing expired VIP role; will retry")
	if len(vipWarns) != 1 {
		c.scheduledFail("in-process %s: VIP retry warnings=%d want=1 logs=%+v", label, len(vipWarns), logger.scheduledEntries())
	}
	scheduledInProcRequireLogString(c, label, vipWarns[0], "channelID", channel)
	scheduledInProcRequireLogString(c, label, vipWarns[0], "userID", "retry-vip")
	scheduledInProcRequireLogString(c, label, vipWarns[0], "errorMessage", "synthetic transient failure")
	scheduledInProcRequireLogNumber(c, label, vipWarns[0], "status", 500)
	scheduledInProcRequireLogString(c, label, vipWarns[0], "type", "InternalServerError")
	scheduledInProcRequireNoLog(c, label, logger, "warn", "temporary_roles", "Failed removing expired moderator role; will retry")
	scheduledInProcRequireNoLog(c, label, logger, "warn", "temporary_roles", "Failed flushing pending role removal announcements for live channel")
	processed := scheduledInProcRequireLog(c, label, logger, "info", "temporary_roles", "Processed expired temporary roles")
	scheduledInProcRequireLogNumber(c, label, processed, "removedVips", 1)
	scheduledInProcRequireLogNumber(c, label, processed, "removedModerators", 1)
	scheduledRedisRequireAbsent(c, lockKey)
	scheduledInProcPass("temporary-roles", "definitive API errors discard records while transient errors retain them")
}

func scheduledTemporaryRolesInProcessLiveRetry(c *scheduledCase) {
	scheduledReset(c)
	label := "temporary-roles live announcement retry"
	now := scheduledInProcNow()
	past := now.Add(-2 * time.Hour)
	clock := &scheduledInProcClock{now: now}
	channel := "scheduled-inproc-live-retry-ñ😀"
	lockKey := "scheduled:inproc:roles:lock:live-retry"
	vipText := "@retryuser😀 has been removed from VIP"
	modText := "@retrymod has been removed from moderator"

	scheduledInsert(c, "users", bson.D{
		{Key: "_id", Value: "scheduled-inproc-roles-live-retry-user"},
		{Key: "accounts", Value: bson.A{
			bson.M{"type": "twitch", "id": channel},
		}},
	})
	liveBoard := scheduledJSON(c, []any{map[string]any{
		"channelID": channel,
		"title":     "Retry live ñ😀",
		"gameName":  "Test",
		"viewers":   7,
		"startedAt": "2026-12-17T11:00:00.000Z",
		"fetchedAt": "2026-12-17T12:00:00.000Z",
	}})
	if err := c.s.Redis.Set(c.ctx, "site:analytics:live:channels", liveBoard, 0).Err(); err != nil {
		c.scheduledFail("in-process %s: seed live board: %v", label, err)
	}
	scheduledInsert(c, "vips", bson.D{
		{Key: "_id", Value: "scheduled-inproc-retry-vip-1"},
		{Key: "vip", Value: true},
		{Key: "channelID", Value: channel},
		{Key: "userID", Value: "vip-retry-1"},
		{Key: "username", Value: "RetryUser😀"},
		{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
	})
	vars := map[string]string{
		"NODE_ENV":                                "production",
		"TEMPORARY_ROLES_BATCH_SIZE":              "100",
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         lockKey,
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "120",
		"TEMPORARY_ROLES_RUN_ON_START":            "true",
	}

	fake1 := newScheduledInProcTwitch(func(_ context.Context, call scheduledInProcTwitchCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "channels/vips":
			return scheduledInProcHelix(http.StatusNoContent, ""), nil
		case "chat/messages":
			return scheduledInProcHelix(http.StatusInternalServerError, `{"error":"InternalServerError","status":500,"message":"synthetic chat outage"}`), nil
		default:
			return platform.HelixResponse{}, fmt.Errorf("unexpected Twitch path %s", call.Path)
		}
	})
	logger1 := &scheduledInProcLogger{}
	doer1 := &scheduledInProcHTTPDoer{}
	env1 := scheduledInProcEnv(c, "temporary-roles", vars, clock, fake1, doer1, logger1)
	scheduledInProcRun(c, label+" first run", func(ctx context.Context) error {
		return temporaryroles.Run(ctx, env1)
	})
	scheduledInProcRequireNoHTTP(c, label, doer1)

	if got := scheduledCount(c, "vips", bson.M{}); got != 0 {
		c.scheduledFail("in-process %s: first run vips remaining=%d", label, got)
	}
	pendingKey := "twitch:temporary-roles:pending-announcements:" + channel
	items, err := c.s.Redis.LRange(c.ctx, pendingKey, 0, -1).Result()
	if err != nil {
		c.scheduledFail("in-process %s: read pending after failure: %v", label, err)
	}
	wantVipPayload := `{"role":"vip","username":"retryuser😀","userID":"vip-retry-1","removedAt":"2026-12-17T12:00:00.000Z"}`
	if len(items) != 1 || items[0] != wantVipPayload {
		c.scheduledFail("in-process %s: pending after failure=%v want=[%s]", label, items, wantVipPayload)
	}
	authApp := platform.TwitchAuth{Kind: platform.TwitchAuthApp}
	authStreamer := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channel}
	calls1 := fake1.scheduledCalls()
	if len(calls1) != 2 {
		c.scheduledFail("in-process %s: first run Twitch calls=%d want=2 calls=%+v", label, len(calls1), calls1)
	}
	scheduledInProcRequireTwitchCalls(c, label+" first run VIP delete", scheduledInProcCallsForPath(calls1, "channels/vips"), []scheduledExpectedHelixCall{{
		Auth:   authStreamer,
		Method: http.MethodDelete,
		Path:   "channels/vips",
		Query:  url.Values{"user_id": {"vip-retry-1"}, "broadcaster_id": {channel}},
		Body:   nil,
	}})
	scheduledInProcRequireTwitchCalls(c, label+" first run failed chat", scheduledInProcCallsForPath(calls1, "chat/messages"), []scheduledExpectedHelixCall{{
		Auth:   authApp,
		Method: http.MethodPost,
		Path:   "chat/messages",
		Query:  nil,
		Body: map[string]any{
			"broadcaster_id":  channel,
			"sender_id":       "698614112",
			"message":         vipText,
			"for_source_only": true,
		},
	}})
	flushWarn := scheduledInProcRequireLog(c, label+" first run", logger1, "warn", "temporary_roles", "Failed flushing pending role removal announcements for live channel")
	scheduledInProcRequireLogString(c, label+" first run", flushWarn, "channelID", channel)
	scheduledInProcRequireLogString(c, label+" first run", flushWarn, "error", "synthetic chat outage")
	processed1 := scheduledInProcRequireLog(c, label+" first run", logger1, "info", "temporary_roles", "Processed expired temporary roles")
	scheduledInProcRequireLogNumber(c, label+" first run", processed1, "removedVips", 1)
	scheduledInProcRequireLogNumber(c, label+" first run", processed1, "removedModerators", 0)
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "bot_message", "outcome": "failed", "reason": "twitch_rejected", "text": vipText}); got != 1 {
		c.scheduledFail("in-process %s: failed bot_message rows=%d want=1", label, got)
	}
	scheduledRequireActivityLogsCount(c, "in-process "+label+" first run", 1)
	scheduledRedisRequireAbsent(c, lockKey)

	scheduledInsert(c, "temporary_moderators", bson.D{
		{Key: "_id", Value: "scheduled-inproc-retry-mod-1"},
		{Key: "channelID", Value: channel},
		{Key: "userID", Value: "mod-retry-1"},
		{Key: "username", Value: "RetryMod"},
		{Key: "expireTimestamp", Value: bson.DateTime(past.UnixMilli())},
	})
	fake2 := newScheduledInProcTwitch(func(_ context.Context, call scheduledInProcTwitchCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "moderation/moderators":
			return scheduledInProcHelix(http.StatusNoContent, ""), nil
		case "chat/messages":
			return scheduledInProcHelix(http.StatusOK, `{"data":[{"message_id":"sched-role-msg-retry","is_sent":true}]}`), nil
		default:
			return platform.HelixResponse{}, fmt.Errorf("unexpected Twitch path %s", call.Path)
		}
	})
	logger2 := &scheduledInProcLogger{}
	doer2 := &scheduledInProcHTTPDoer{}
	env2 := scheduledInProcEnv(c, "temporary-roles", vars, clock, fake2, doer2, logger2)
	scheduledInProcRun(c, label+" retry run", func(ctx context.Context) error {
		return temporaryroles.Run(ctx, env2)
	})
	scheduledInProcRequireNoHTTP(c, label+" retry run", doer2)

	if got := scheduledCount(c, "temporary_moderators", bson.M{}); got != 0 {
		c.scheduledFail("in-process %s: retry run moderators remaining=%d", label, got)
	}
	scheduledRedisRequireAbsent(c, pendingKey)
	calls2 := fake2.scheduledCalls()
	if len(calls2) != 3 {
		c.scheduledFail("in-process %s: retry run Twitch calls=%d want=3 calls=%+v", label, len(calls2), calls2)
	}
	scheduledInProcRequireTwitchCalls(c, label+" retry run moderator delete", scheduledInProcCallsForPath(calls2, "moderation/moderators"), []scheduledExpectedHelixCall{{
		Auth:   authStreamer,
		Method: http.MethodDelete,
		Path:   "moderation/moderators",
		Query:  url.Values{"user_id": {"mod-retry-1"}, "broadcaster_id": {channel}},
		Body:   nil,
	}})
	scheduledInProcRequireTwitchCalls(c, label+" retry run chat flush", scheduledInProcCallsForPath(calls2, "chat/messages"), []scheduledExpectedHelixCall{
		{
			Auth:   authApp,
			Method: http.MethodPost,
			Path:   "chat/messages",
			Query:  nil,
			Body: map[string]any{
				"broadcaster_id":  channel,
				"sender_id":       "698614112",
				"message":         vipText,
				"for_source_only": true,
			},
		},
		{
			Auth:   authApp,
			Method: http.MethodPost,
			Path:   "chat/messages",
			Query:  nil,
			Body: map[string]any{
				"broadcaster_id":  channel,
				"sender_id":       "698614112",
				"message":         modText,
				"for_source_only": true,
			},
		},
	})
	scheduledInProcRequireNoLog(c, label+" retry run", logger2, "warn", "temporary_roles", "Failed flushing pending role removal announcements for live channel")
	processed2 := scheduledInProcRequireLog(c, label+" retry run", logger2, "info", "temporary_roles", "Processed expired temporary roles")
	scheduledInProcRequireLogNumber(c, label+" retry run", processed2, "removedVips", 0)
	scheduledInProcRequireLogNumber(c, label+" retry run", processed2, "removedModerators", 1)
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "bot_message", "outcome": "ok"}); got != 2 {
		c.scheduledFail("in-process %s: ok bot_message rows=%d want=2", label, got)
	}
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{"channelID": channel, "kind": "bot_message", "outcome": "failed"}); got != 1 {
		c.scheduledFail("in-process %s: failed bot_message rows=%d want=1", label, got)
	}
	scheduledRequireActivityLogsCount(c, "in-process "+label+" retry run", 3)
	scheduledRedisRequireAbsent(c, lockKey)
	scheduledInProcPass("temporary-roles", "live announcement flush failure retries pending items")
}

func scheduledRolesInProcRequireBotMessage(c *scheduledCase, label, channelID, text string, now time.Time) {
	filter := bson.M{"channelID": channelID, "kind": "bot_message", "text": text}
	if got := scheduledCount(c, scheduledActivityLogsCollection, filter); got != 1 {
		c.scheduledFail("in-process %s: bot_message rows for %q=%d want=1", label, text, got)
	}
	doc := scheduledRequireDoc(c, scheduledActivityLogsCollection, filter)
	if doc["name"] != "system" || doc["outcome"] != "ok" || doc["reason"] != "" || doc["service"] != "cron" {
		c.scheduledFail("in-process %s: unexpected bot_message row=%+v", label, doc)
	}
	if doc["ref"] != "sched-role-msg-1" {
		c.scheduledFail("in-process %s: bot_message ref=%v want sched-role-msg-1", label, doc["ref"])
	}
	data := scheduledDocMap(c, doc["data"], "bot_message data")
	if data["origin"] != "system" || data["messageId"] != "sched-role-msg-1" {
		c.scheduledFail("in-process %s: bot_message data=%+v", label, data)
	}
	if at := scheduledTimeMillis(c, doc["at"], "bot_message at"); at != now.UnixMilli() {
		c.scheduledFail("in-process %s: bot_message at=%d want=%d", label, at, now.UnixMilli())
	}
}
