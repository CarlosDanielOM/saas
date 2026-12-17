package main

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("dashboard-activity", activityDashboardActivityCase)
}

func activityDashboardActivityCase(ctx context.Context, s *lab.Suite) error {
	return activityRunCase(ctx, s, activityDashboardActivityBody)
}

func activityDashboardActivityBody(a *activityCase) {
	activityAssertDryRun(a, activityDryRunDashboardActivityString)

	now := time.Now().UTC()
	channel := "900000001"
	sessionID := bson.NewObjectID()
	base := now.Add(-time.Minute)
	expires := now.Add(24 * time.Hour)
	expectedDay := time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, time.UTC)

	activityInsertMany(a, activityStreamActivitiesCollection,
		bson.M{
			"_id": "dashboard-1", "channelID": channel, "session_id": sessionID,
			"occurredAt": base, "offset": 10, "kind": "message", "actor": "viewer-a", "actorLabel": "viewer-a",
			"key": "", "label": "", "value": 1, "outcome": "ok",
			"emotes":    []any{bson.M{"key": "twitch:25", "label": "Kappa😀", "count": 2}},
			"processed": true, "dashboardProcessed": nil, "expiresAt": expires,
		},
		bson.M{
			"_id": "dashboard-2", "channelID": channel, "session_id": sessionID,
			"occurredAt": base.Add(time.Millisecond), "offset": 10, "kind": "message", "actor": "viewer-b", "actorLabel": "viewer-b",
			"key": "", "label": "", "value": 1, "outcome": "ok",
			"emotes": []any{}, "processed": true, "dashboardProcessed": nil, "expiresAt": expires,
		},
		bson.M{
			"_id": "dashboard-3", "channelID": channel, "session_id": sessionID,
			"occurredAt": base.Add(2 * time.Millisecond), "offset": 10, "kind": "message", "actor": "viewer-a", "actorLabel": "viewer-a",
			"key": "", "label": "", "value": 1, "outcome": "ok",
			"emotes": []any{}, "processed": true, "dashboardProcessed": nil, "expiresAt": expires,
		},
		bson.M{
			"_id": "dashboard-4", "channelID": channel, "session_id": sessionID,
			"occurredAt": base.Add(3 * time.Millisecond), "offset": 10, "kind": "command", "actor": "viewer-b", "actorLabel": "viewer-b",
			"key": "!hello", "label": "!hello", "value": 1, "outcome": "ok",
			"emotes": []any{}, "processed": true, "dashboardProcessed": nil, "expiresAt": expires,
		},
	)

	checkedAt := now.Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	catalogValue, err := json.Marshal(map[string]any{
		"emotes":    []any{map[string]any{"id": "25", "name": "Kappa"}},
		"checkedAt": checkedAt,
		"retryAt":   now.Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		a.fail("marshal emote catalog: %v", err)
	}
	if err := a.s.Redis.Set(a.ctx, "twitch:"+channel+":emote-catalog:v1", string(catalogValue), 10*time.Minute).Err(); err != nil {
		a.fail("seed emote catalog: %v", err)
	}

	insightSessionID := bson.NewObjectID()
	insightStart := now.Add(-3 * time.Hour)
	insightEnd := insightStart.Add(10 * time.Minute)
	activityInsertMany(a, activityStreamSessionsCollection, bson.M{
		"_id": insightSessionID, "channelID": channel, "channel": "fixture", "stream_id": "stream-fixture",
		"started_at": insightStart, "ended_at": insightEnd, "status": "offline", "follows": 2,
		"subs": 0, "bits": 0, "donations": 0, "messages": 0, "commands": 0,
	})
	activityInsertMany(a, activityStreamSnapshotsCollection,
		bson.M{
			"_id": bson.NewObjectID(), "channelID": channel, "session_id": insightSessionID, "stream_id": "stream-fixture",
			"captured_at": insightStart, "viewers": 10, "game_name": "Game😀",
		},
		bson.M{
			"_id": bson.NewObjectID(), "channelID": channel, "session_id": insightSessionID, "stream_id": "stream-fixture",
			"captured_at": insightStart.Add(5 * time.Minute), "viewers": 30, "game_name": "Game😀",
		},
	)
	activityInsertMany(a, activityDomainEventsCollection, bson.M{
		"_id": bson.NewObjectID(), "channelID": channel, "source": "twitch-eventsub", "type": "channel.follow.received",
		"occurredAt": insightStart.Add(2 * time.Minute), "expiresAt": expires, "eventKey": "follow-fixture",
	})
	activityInsertMany(a, activityDashboardInsightsCollection, bson.M{
		"_id": channel, "nextRefreshAt": time.UnixMilli(0).UTC(), "leaseUntil": time.UnixMilli(0).UTC(),
		"expiresAt": expires, "error": false,
	})

	activityClearTelemetry(a)
	before := time.Now().UTC()
	activityRunOnceExit(a, 0)
	after := time.Now().UTC()
	metrics := activityCollectTelemetry(a)

	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{
		"channelID":          channel,
		"dashboardProcessed": true,
	}); got != 4 {
		a.fail("dashboardProcessed activities = %d, want 4", got)
	}

	commandDaily := activityRequireDoc(a, activityDashboardDailiesCollection, bson.M{
		"channelID": channel,
		"kind":      "command",
		"key":       "!hello",
	})
	if got := activityNumber(commandDaily["count"]); got != 1 {
		a.fail("command daily count = %v, want 1", got)
	}
	emoteDaily := activityRequireDoc(a, activityDashboardDailiesCollection, bson.M{
		"channelID": channel,
		"kind":      "emote",
		"key":       "twitch:25",
	})
	if got := activityNumber(emoteDaily["count"]); got != 2 {
		a.fail("emote daily count = %v, want 2", got)
	}
	if got := activityString(emoteDaily["label"]); got != "Kappa😀" {
		a.fail("emote daily label = %q, want UTF-8 Kappa😀", got)
	}
	coverageDaily := activityRequireDoc(a, activityDashboardDailiesCollection, bson.M{
		"channelID": channel,
		"kind":      "coverage",
	})
	if got := activityNumber(coverageDaily["count"]); got != 4 {
		a.fail("coverage daily count = %v, want 4", got)
	}
	for _, daily := range []bson.M{commandDaily, emoteDaily, coverageDaily} {
		day := activityRequireTime(a, daily["day"], "daily day")
		if day.UnixMilli() != expectedDay.UnixMilli() {
			a.fail("daily day = %v, want %v", day, expectedDay)
		}
		if got := activityString(daily["channelID"]); got != channel {
			a.fail("daily channelID = %q, want %q", got, channel)
		}
	}

	state := activityRequireDoc(a, activityDashboardStatesCollection, bson.M{"_id": activityDashboardStateID})
	if got := activityNumber(state["seq"]); got != 1 {
		a.fail("dashboard state seq = %v, want 1", got)
	}
	if lease := activityRequireTime(a, state["leaseUntil"], "dashboard state leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("dashboard state leaseUntil = %v, want epoch", lease)
	}
	if raw, exists := state["active"]; exists && raw != nil {
		active := activityRequireMap(a, raw, "dashboard state active")
		if ids := activityArray(active["ids"]); len(ids) != 0 {
			a.fail("dashboard state active ids not cleared: %v", ids)
		}
	}

	summary := activityRequireDoc(a, activityDashboardSummariesCollection, bson.M{"_id": channel})
	if activityBool(summary["error"]) {
		a.fail("dashboard summary error=true")
	}
	if lease := activityRequireTime(a, summary["leaseUntil"], "summary leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("summary leaseUntil = %v, want epoch", lease)
	}
	summaryNext := activityRequireTime(a, summary["nextRefreshAt"], "summary nextRefreshAt")
	if summaryNext.Before(before.Add(5*time.Minute-15*time.Second)) || summaryNext.After(after.Add(5*time.Minute+15*time.Second)) {
		a.fail("summary nextRefreshAt = %v, want about +5m", summaryNext)
	}
	summaryPayload := activityRequireMap(a, summary["payload"], "summary payload")
	period7 := activityRequireMap(a, summaryPayload["7"], "summary payload.7")
	commands := activityRequireArray(a, period7["commands"], "summary payload.7.commands")
	if len(commands) != 1 {
		a.fail("summary 7 commands = %v, want one", commands)
	}
	commandItem := activityRequireMap(a, commands[0], "summary command item")
	if got := activityString(commandItem["key"]); got != "!hello" {
		a.fail("summary command key = %q, want !hello", got)
	}
	if got := activityNumber(commandItem["count"]); got != 1 {
		a.fail("summary command count = %v, want 1", got)
	}
	period30 := activityRequireMap(a, summaryPayload["30"], "summary payload.30")
	streamerEmotes := activityRequireArray(a, period30["streamerEmotes"], "summary payload.30.streamerEmotes")
	if len(streamerEmotes) != 1 {
		a.fail("summary 30 streamerEmotes = %v, want one", streamerEmotes)
	}
	streamerEmote := activityRequireMap(a, streamerEmotes[0], "summary streamer emote")
	if got := activityString(streamerEmote["key"]); got != "twitch:25" {
		a.fail("summary streamer emote key = %q, want twitch:25", got)
	}
	if got := activityNumber(streamerEmote["count"]); got != 2 {
		a.fail("summary streamer emote count = %v, want 2", got)
	}
	if got := activityString(streamerEmote["label"]); got != "Kappa😀" {
		a.fail("summary streamer emote label = %q, want UTF-8 Kappa😀", got)
	}
	emoteCatalog := activityRequireMap(a, period7["emoteCatalog"], "summary emoteCatalog")
	if got := activityString(emoteCatalog["status"]); got != "ready" {
		a.fail("summary emoteCatalog.status = %q, want ready", got)
	}
	if got := activityString(emoteCatalog["checkedAt"]); got != checkedAt {
		a.fail("summary emoteCatalog.checkedAt = %q, want %q", got, checkedAt)
	}
	if activityBool(period7["pending"]) {
		a.fail("summary period 7 pending = true after full projection")
	}

	insights := activityRequireDoc(a, activityDashboardInsightsCollection, bson.M{"_id": channel})
	if activityBool(insights["error"]) {
		a.fail("dashboard insights error=true")
	}
	if lease := activityRequireTime(a, insights["leaseUntil"], "insights leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("insights leaseUntil = %v, want epoch", lease)
	}
	insightsNext := activityRequireTime(a, insights["nextRefreshAt"], "insights nextRefreshAt")
	if insightsNext.Before(before.Add(5*time.Minute-15*time.Second)) || insightsNext.After(after.Add(5*time.Minute+15*time.Second)) {
		a.fail("insights nextRefreshAt = %v, want about +5m", insightsNext)
	}
	insightsPayload := activityRequireMap(a, insights["payload"], "insights payload")
	insightKeys := make([]string, 0, len(insightsPayload))
	for key := range insightsPayload {
		insightKeys = append(insightKeys, key)
	}
	sort.Strings(insightKeys)
	wantKeys := []string{"30:exclude", "30:include", "7:exclude", "7:include"}
	if len(insightKeys) != len(wantKeys) {
		a.fail("insights payload keys = %v, want %v", insightKeys, wantKeys)
	}
	for index := range wantKeys {
		if insightKeys[index] != wantKeys[index] {
			a.fail("insights payload keys = %v, want %v", insightKeys, wantKeys)
		}
	}
	insight7 := activityRequireMap(a, insightsPayload["7:include"], "insights 7:include")
	if got := activityNumber(insight7["streams"]); got != 1 {
		a.fail("insights 7:include streams = %v, want 1", got)
	}
	if got := activityString(insight7["timeZone"]); got != "UTC" {
		a.fail("insights timeZone = %q, want UTC", got)
	}
	if activityBool(insight7["excludeRaids"]) {
		a.fail("insights 7:include excludeRaids = true")
	}
	games := activityRequireArray(a, insight7["games"], "insights 7:include games")
	if len(games) != 1 {
		a.fail("insights games = %v, want one Game😀 entry", games)
	}
	game := activityRequireMap(a, games[0], "insights game")
	if got := activityString(game["game"]); got != "Game😀" {
		a.fail("insights game name = %q, want UTF-8 Game😀", got)
	}

	activityRequireMetric(a, metrics, "worker", "dashboard_activity.batch_events", "ok", 6)
	activityRequireMetricPresent(a, metrics, "queue_run", "dashboard_activity.project_batch", "ok")

	// A second pass has nothing due and must not duplicate any projection.
	summaryUpdated := activityRequireTime(a, summary["updatedAt"], "summary updatedAt")
	insightsUpdated := activityRequireTime(a, insights["updatedAt"], "insights updatedAt")
	summaryBefore := activityJSON(a, summary["payload"])
	insightsBefore := activityJSON(a, insights["payload"])
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	if got := activityCount(a, activityDashboardDailiesCollection, bson.M{"channelID": channel, "kind": "coverage"}); got != 1 {
		a.fail("second pass changed coverage daily documents: %d, want 1", got)
	}
	coverageDailyAfter := activityRequireDoc(a, activityDashboardDailiesCollection, bson.M{
		"channelID": channel,
		"kind":      "coverage",
	})
	if got := activityNumber(coverageDailyAfter["count"]); got != 4 {
		a.fail("second pass changed coverage daily count: %v, want 4", got)
	}
	summaryAfter := activityRequireDoc(a, activityDashboardSummariesCollection, bson.M{"_id": channel})
	if updated := activityRequireTime(a, summaryAfter["updatedAt"], "summary updatedAt after idle"); !updated.Equal(summaryUpdated) {
		a.fail("second pass rewrote summary updatedAt: got %v want %v", updated, summaryUpdated)
	}
	if got := activityJSON(a, summaryAfter["payload"]); got != summaryBefore {
		a.fail("second pass rewrote summary payload")
	}
	insightsAfter := activityRequireDoc(a, activityDashboardInsightsCollection, bson.M{"_id": channel})
	if updated := activityRequireTime(a, insightsAfter["updatedAt"], "insights updatedAt after idle"); !updated.Equal(insightsUpdated) {
		a.fail("second pass rewrote insights updatedAt: got %v want %v", updated, insightsUpdated)
	}
	if got := activityJSON(a, insightsAfter["payload"]); got != insightsBefore {
		a.fail("second pass rewrote insights payload")
	}
	activityRequireMetric(a, metrics, "worker", "dashboard_activity.batch_events", "idle", 0)

	// A failing projection pass exits 1 and leaves the persisted active batch for retry.
	activityDropCollections(a,
		activityStreamActivitiesCollection,
		activityDashboardDailiesCollection,
		activityDashboardSummariesCollection,
		activityDashboardStatesCollection,
		activityDashboardInsightsCollection,
	)
	activityCreateWriteBlockingCollection(a, activityDashboardDailiesCollection)
	failAt := now.Add(-30 * time.Second)
	activityInsertMany(a, activityStreamActivitiesCollection, bson.M{
		"_id": "dashboard-fail", "channelID": channel, "session_id": sessionID,
		"occurredAt": failAt, "offset": 10, "kind": "command", "actor": "viewer-fail", "actorLabel": "viewer-fail",
		"key": "!hello", "label": "!hello", "value": 1, "outcome": "ok",
		"emotes": []any{}, "processed": true, "dashboardProcessed": nil, "expiresAt": expires,
	})
	activityClearTelemetry(a)
	activityRunOnceExit(a, 1)
	metrics = activityCollectTelemetry(a)
	if got := activityCount(a, activityDashboardDailiesCollection, bson.M{}); got != 0 {
		a.fail("daily rows after failed projection = %d, want 0", got)
	}
	state = activityRequireDoc(a, activityDashboardStatesCollection, bson.M{"_id": activityDashboardStateID})
	if got := activityNumber(state["seq"]); got != 1 {
		a.fail("failed projection state seq = %v, want 1", got)
	}
	if lease := activityRequireTime(a, state["leaseUntil"], "failed projection leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("failed projection leaseUntil = %v, want epoch", lease)
	}
	active := activityRequireMap(a, state["active"], "failed projection active")
	activeIDs := activityArray(active["ids"])
	if len(activeIDs) != 1 || activityString(activeIDs[0]) != "dashboard-fail" {
		a.fail("failed projection active ids = %v, want [dashboard-fail]", activeIDs)
	}
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{"_id": "dashboard-fail", "dashboardProcessed": true}); got != 0 {
		a.fail("failed projection must leave activity unprocessed")
	}
	activityRequireMetric(a, metrics, "worker", "dashboard_activity.batch_events", "error", 0)

	activityDropCollections(a, activityDashboardDailiesCollection)
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	retriedDaily := activityRequireDoc(a, activityDashboardDailiesCollection, bson.M{
		"channelID": channel,
		"kind":      "command",
		"key":       "!hello",
	})
	if got := activityNumber(retriedDaily["count"]); got != 1 {
		a.fail("retried command daily count = %v, want 1", got)
	}
	if got := activityCount(a, activityDashboardDailiesCollection, bson.M{"channelID": channel, "kind": "coverage"}); got != 1 {
		a.fail("retried coverage daily count = %d, want 1", got)
	}
	retriedCoverage := activityRequireDoc(a, activityDashboardDailiesCollection, bson.M{
		"channelID": channel,
		"kind":      "coverage",
	})
	if got := activityNumber(retriedCoverage["count"]); got != 1 {
		a.fail("retried coverage daily value = %v, want 1", got)
	}
	state = activityRequireDoc(a, activityDashboardStatesCollection, bson.M{"_id": activityDashboardStateID})
	if got := activityNumber(state["seq"]); got != 1 {
		a.fail("retried projection state seq = %v, want 1", got)
	}
	if lease := activityRequireTime(a, state["leaseUntil"], "retried projection leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("retried projection leaseUntil = %v, want epoch", lease)
	}
	if raw, exists := state["active"]; exists && raw != nil {
		activeDoc := activityRequireMap(a, raw, "retried projection active")
		if ids := activityArray(activeDoc["ids"]); len(ids) != 0 {
			a.fail("retried projection active ids not cleared: %v", ids)
		}
	}
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{"_id": "dashboard-fail", "dashboardProcessed": true}); got != 1 {
		a.fail("retried projection dashboardProcessed count = %d, want 1", got)
	}
	activityRequireMetric(a, metrics, "worker", "dashboard_activity.batch_events", "ok", 2)
}
