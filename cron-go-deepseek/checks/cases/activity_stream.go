package main

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("stream-activity", activityStreamActivityCase)
}

func activityStreamActivityCase(ctx context.Context, s *lab.Suite) error {
	return activityRunCase(ctx, s, activityStreamActivityBody)
}

func activityStreamRow(id, channel string, sessionID bson.ObjectID, occurredAt, expiresAt time.Time, kind, actor, key, label string, emotes []any) bson.M {
	if emotes == nil {
		emotes = []any{}
	}
	return bson.M{
		"_id":                id,
		"channelID":          channel,
		"session_id":         sessionID,
		"occurredAt":         occurredAt,
		"offset":             10,
		"kind":               kind,
		"actor":              actor,
		"actorLabel":         actor,
		"key":                key,
		"label":              label,
		"value":              1,
		"outcome":            "ok",
		"emotes":             emotes,
		"processed":          false,
		"dashboardProcessed": nil,
		"expiresAt":          expiresAt,
	}
}

func activityStreamActivityBody(a *activityCase) {
	activityAssertDryRun(a, activityDryRunStreamActivityString)

	now := time.Now().UTC()
	channel := "900000001"
	sessionID := bson.NewObjectID()
	base := now.Add(-90 * time.Second)
	expires := now.Add(24 * time.Hour)

	rows := []any{
		activityStreamRow("fixture-1", channel, sessionID, base, expires, "message", "viewer-a", "", "",
			[]any{bson.M{"key": "twitch:25", "label": "Kappa😀", "count": 2}}),
		activityStreamRow("fixture-2", channel, sessionID, base.Add(time.Millisecond), expires, "message", "viewer-b", "", "", nil),
		activityStreamRow("fixture-3", channel, sessionID, base.Add(2*time.Millisecond), expires, "message", "viewer-a", "", "", nil),
		activityStreamRow("fixture-4", channel, sessionID, base.Add(3*time.Millisecond), expires, "command", "viewer-b", "!hello", "!hello", nil),
		activityStreamRow("fixture-5", channel, sessionID, base.Add(4*time.Millisecond), expires, "follow", "viewer-c", "", "", nil),
	}
	activityInsertMany(a, activityStreamActivitiesCollection, rows...)

	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics := activityCollectTelemetry(a)

	summary := activityRequireDoc(a, activityStreamAggregatesCollection, bson.M{
		"channelID":  channel,
		"session_id": sessionID,
		"scope":      "summary",
	})
	if got := activityNumber(summary["messages"]); got != 3 {
		a.fail("summary messages = %v, want 3", got)
	}
	if got := activityNumber(summary["commands"]); got != 1 {
		a.fail("summary commands = %v, want 1", got)
	}
	if got := activityNumber(summary["emotes"]); got != 2 {
		a.fail("summary emotes = %v, want 2", got)
	}
	if got := activityNumber(summary["emoteMessages"]); got != 1 {
		a.fail("summary emoteMessages = %v, want 1", got)
	}
	if got := activityNumber(summary["follows"]); got != 1 {
		a.fail("summary follows = %v, want 1", got)
	}

	chart := activityRequireDoc(a, activityStreamAggregatesCollection, bson.M{
		"channelID":  channel,
		"session_id": sessionID,
		"scope":      "chart",
		"bucket":     0,
	})
	if got := activityNumber(chart["chatters"]); got != 2 {
		a.fail("chart chatters = %v, want 2", got)
	}
	if got := activityNumber(chart["messages"]); got != 3 {
		a.fail("chart messages = %v, want 3", got)
	}

	rankCommand := activityRequireDoc(a, activityStreamAggregatesCollection, bson.M{
		"channelID":  channel,
		"session_id": sessionID,
		"scope":      "rank",
		"kind":       "command",
		"key":        "!hello",
	})
	if got := activityNumber(rankCommand["count"]); got != 1 {
		a.fail("rank command count = %v, want 1", got)
	}
	rankEmote := activityRequireDoc(a, activityStreamAggregatesCollection, bson.M{
		"channelID":  channel,
		"session_id": sessionID,
		"scope":      "rank",
		"kind":       "emote",
		"key":        "twitch:25",
	})
	if got := activityNumber(rankEmote["count"]); got != 2 {
		a.fail("rank emote count = %v, want 2", got)
	}
	if got := activityString(rankEmote["label"]); got != "Kappa😀" {
		a.fail("rank emote label = %q, want UTF-8 Kappa😀", got)
	}

	state := activityRequireDoc(a, activityStreamStatesCollection, bson.M{"_id": activityStreamStateID})
	if got := activityNumber(state["seq"]); got != 1 {
		a.fail("checkpoint seq = %v, want 1", got)
	}
	if lease := activityRequireTime(a, state["leaseUntil"], "state leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("state leaseUntil = %v, want epoch", lease)
	}
	if raw, exists := state["active"]; exists && raw != nil {
		active := activityRequireMap(a, raw, "state active")
		if ids := activityArray(active["ids"]); len(ids) != 0 {
			a.fail("state active ids not cleared: %v", ids)
		}
	}
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{
		"_id":       bson.M{"$in": bson.A{"fixture-1", "fixture-2", "fixture-3", "fixture-4", "fixture-5"}},
		"processed": true,
	}); got != 5 {
		a.fail("processed events = %d, want 5", got)
	}

	activityRequireMetric(a, metrics, "worker", "stream_activity.batch_events", "ok", 5)
	activityRequireMetric(a, metrics, "worker", "stream_activity.health_query", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.pending_work", "ok", 1)
	oldestAge := activityRequireMetricPresent(a, metrics, "worker", "stream_activity.oldest_pending_age_ms", "ok")
	if oldestAge <= 0 {
		a.fail("oldest_pending_age_ms = %v, want positive", oldestAge)
	}
	activityRequireNoMetric(a, metrics, "worker", "stream_activity.health_errors", "error")

	// A replayed active batch under the same sequence must not double count.
	activityUpdateOne(a, activityStreamStatesCollection, bson.M{"_id": activityStreamStateID}, bson.M{
		"$set": bson.M{
			"leaseUntil": time.UnixMilli(0).UTC(),
			"active":     bson.M{"seq": 1, "ids": bson.A{"fixture-1", "fixture-2"}},
		},
	})
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	replayedSummary := activityRequireDoc(a, activityStreamAggregatesCollection, bson.M{
		"channelID":  channel,
		"session_id": sessionID,
		"scope":      "summary",
	})
	for _, field := range []string{"messages", "commands", "emotes", "emoteMessages", "follows"} {
		if got, want := activityNumber(replayedSummary[field]), activityNumber(summary[field]); got != want {
			a.fail("replay changed summary %s: got %v want %v", field, got, want)
		}
	}
	state = activityRequireDoc(a, activityStreamStatesCollection, bson.M{"_id": activityStreamStateID})
	if got := activityNumber(state["seq"]); got != 1 {
		a.fail("replay checkpoint seq = %v, want 1", got)
	}
	if lease := activityRequireTime(a, state["leaseUntil"], "replay leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("replay leaseUntil = %v, want epoch", lease)
	}
	if raw, exists := state["active"]; exists && raw != nil {
		active := activityRequireMap(a, raw, "replay active")
		if ids := activityArray(active["ids"]); len(ids) != 0 {
			a.fail("replay active ids not cleared: %v", ids)
		}
	}
	activityRequireMetric(a, metrics, "worker", "stream_activity.batch_events", "ok", 2)
	activityRequireMetric(a, metrics, "worker", "stream_activity.health_query", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.pending_work", "ok", 0)
	activityRequireMetric(a, metrics, "worker", "stream_activity.checkpoint_seq", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.active_batch_events", "ok", 2)
	activityRequireNoMetric(a, metrics, "worker", "stream_activity.health_errors", "error")

	// 501 pending events requires two bounded 500-event passes.
	bulk := make([]any, 0, 501)
	bulkBase := now.Add(-30 * time.Second)
	for index := 0; index < 501; index++ {
		bulk = append(bulk, activityStreamRow(
			fmt.Sprintf("fixture-bulk-%03d", index),
			channel,
			sessionID,
			bulkBase.Add(time.Duration(index)*time.Millisecond),
			expires,
			"message",
			"",
			"",
			"",
			nil,
		))
	}
	activityInsertMany(a, activityStreamActivitiesCollection, bulk...)

	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{
		"_id":       bson.M{"$regex": "^fixture-bulk-"},
		"processed": true,
	}); got != 500 {
		a.fail("first bounded pass processed %d bulk events, want 500", got)
	}
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{
		"_id":       bson.M{"$regex": "^fixture-bulk-"},
		"processed": false,
	}); got != 1 {
		a.fail("remaining bulk events after first pass = %d, want 1", got)
	}
	state = activityRequireDoc(a, activityStreamStatesCollection, bson.M{"_id": activityStreamStateID})
	if got := activityNumber(state["seq"]); got != 2 {
		a.fail("bounded pass checkpoint seq = %v, want 2", got)
	}
	activityRequireMetric(a, metrics, "worker", "stream_activity.batch_events", "ok", 500)
	activityRequireMetric(a, metrics, "worker", "stream_activity.health_query", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.pending_work", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.checkpoint_seq", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.active_batch_events", "ok", 0)
	activityRequireNoMetric(a, metrics, "worker", "stream_activity.health_errors", "error")

	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{
		"_id":       bson.M{"$regex": "^fixture-bulk-"},
		"processed": true,
	}); got != 501 {
		a.fail("resumed pass processed total %d bulk events, want 501", got)
	}
	state = activityRequireDoc(a, activityStreamStatesCollection, bson.M{"_id": activityStreamStateID})
	if got := activityNumber(state["seq"]); got != 3 {
		a.fail("resumed pass checkpoint seq = %v, want 3", got)
	}
	activityRequireMetric(a, metrics, "worker", "stream_activity.batch_events", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.health_query", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.pending_work", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.checkpoint_seq", "ok", 2)
	activityRequireNoMetric(a, metrics, "worker", "stream_activity.health_errors", "error")

	// A failed aggregate write keeps the checkpoint so a fresh process replays it.
	activityDropCollections(a, activityStreamAggregatesCollection, activityStreamStatesCollection, activityStreamActivitiesCollection)
	activityCreateWriteBlockingCollection(a, activityStreamAggregatesCollection)
	failAt := now.Add(-60 * time.Second)
	activityInsertMany(a, activityStreamActivitiesCollection,
		activityStreamRow("fixture-fail", channel, sessionID, failAt, expires, "message", "viewer-fail", "", "", nil),
	)

	activityClearTelemetry(a)
	activityRunOnceExit(a, 1)
	metrics = activityCollectTelemetry(a)
	if got := activityCount(a, activityStreamAggregatesCollection, bson.M{}); got != 0 {
		a.fail("aggregate documents after failed write = %d, want 0", got)
	}
	state = activityRequireDoc(a, activityStreamStatesCollection, bson.M{"_id": activityStreamStateID})
	if got := activityNumber(state["seq"]); got != 1 {
		a.fail("failed pass checkpoint seq = %v, want 1", got)
	}
	if lease := activityRequireTime(a, state["leaseUntil"], "failed pass leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("failed pass leaseUntil = %v, want epoch", lease)
	}
	active := activityRequireMap(a, state["active"], "failed pass active")
	activeIDs := activityArray(active["ids"])
	if len(activeIDs) != 1 || activityString(activeIDs[0]) != "fixture-fail" {
		a.fail("failed pass active ids = %v, want [fixture-fail]", activeIDs)
	}
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{"_id": "fixture-fail", "processed": true}); got != 0 {
		a.fail("failed write must leave activity unprocessed")
	}
	activityRequireMetric(a, metrics, "worker", "stream_activity.batch_events", "error", 0)
	activityRequireMetric(a, metrics, "worker", "stream_activity.health_query", "ok", 1)
	activityRequireNoMetric(a, metrics, "worker", "stream_activity.health_errors", "error")

	activityDropCollections(a, activityStreamAggregatesCollection)
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	recovered := activityRequireDoc(a, activityStreamAggregatesCollection, bson.M{
		"channelID":  channel,
		"session_id": sessionID,
		"scope":      "summary",
	})
	if got := activityNumber(recovered["messages"]); got != 1 {
		a.fail("recovered summary messages = %v, want 1", got)
	}
	state = activityRequireDoc(a, activityStreamStatesCollection, bson.M{"_id": activityStreamStateID})
	if got := activityNumber(state["seq"]); got != 1 {
		a.fail("recovered checkpoint seq = %v, want 1", got)
	}
	if lease := activityRequireTime(a, state["leaseUntil"], "recovered leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("recovered leaseUntil = %v, want epoch", lease)
	}
	if raw, exists := state["active"]; exists && raw != nil {
		activeDoc := activityRequireMap(a, raw, "recovered active")
		if ids := activityArray(activeDoc["ids"]); len(ids) != 0 {
			a.fail("recovered active ids not cleared: %v", ids)
		}
	}
	if got := activityCount(a, activityStreamActivitiesCollection, bson.M{"_id": "fixture-fail", "processed": true}); got != 1 {
		a.fail("recovered activity processed count = %d, want 1", got)
	}
	activityRequireMetric(a, metrics, "worker", "stream_activity.batch_events", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "stream_activity.health_query", "ok", 1)
	activityRequireNoMetric(a, metrics, "worker", "stream_activity.health_errors", "error")
}
