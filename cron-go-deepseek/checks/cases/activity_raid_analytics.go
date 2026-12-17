package main

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("raid-analytics", activityRaidAnalyticsCase)
}

func activityRaidAnalyticsCase(ctx context.Context, s *lab.Suite) error {
	return activityRunCase(ctx, s, activityRaidAnalyticsBody)
}

func activityRaidHistoryDoc(id, channel, direction, peerID, peerLogin, peerName string, viewers float64, occurredAt, expiresAt time.Time) bson.M {
	return bson.M{
		"_id": id, "channelID": channel, "direction": direction,
		"peerID": peerID, "peerLogin": peerLogin, "peerName": peerName,
		"viewers": viewers, "occurredAt": occurredAt, "expiresAt": expiresAt,
		"followsAfter": nil, "followsComputedAt": nil,
	}
}

func activityRaidSummarySeed(channel string, dirtyAt, nextRefreshAt, leaseUntil time.Time) bson.M {
	return bson.M{
		"_id": channel, "dirtyAt": dirtyAt, "nextRefreshAt": nextRefreshAt,
		"leaseUntil": leaseUntil, "error": false, "rustPending": false,
	}
}

func activityRaidPeriod(a *activityCase, payload map[string]any, key string) map[string]any {
	return activityRequireMap(a, payload[key], "raid payload."+key)
}

func activityRaidFindIndex(a *activityCase, collection, name string) (bson.M, bool) {
	cursor, err := a.s.DB.Collection(collection).Indexes().List(a.ctx)
	if err != nil {
		a.fail("list %s indexes: %v", collection, err)
	}
	defer func() { _ = cursor.Close(context.Background()) }()
	var indexes []bson.M
	if err := cursor.All(a.ctx, &indexes); err != nil {
		a.fail("decode %s indexes: %v", collection, err)
	}
	for _, index := range indexes {
		if activityString(index["name"]) == name {
			return index, true
		}
	}
	return nil, false
}

func activityRaidRequireHealthIndex(a *activityCase, summaryColl string) {
	index, found := activityRaidFindIndex(a, summaryColl, activityRaidHealthIndexName)
	if !found {
		a.fail("%s missing worker-created index %s", summaryColl, activityRaidHealthIndexName)
	}
	keys := activityRequireMap(a, index["key"], "raid health index key")
	if got := activityNumber(keys["nextRefreshAt"]); got != 1 || len(keys) != 2 {
		a.fail("raid health index key = %#v, want nextRefreshAt:1 + leaseUntil:1", keys)
	}
	if got := activityNumber(keys["leaseUntil"]); got != 1 {
		a.fail("raid health index key = %#v, want nextRefreshAt:1 + leaseUntil:1", keys)
	}
	if unique, _ := index["unique"].(bool); unique {
		a.fail("raid health index unexpectedly unique: %#v", index)
	}
	if _, hasTTL := index["expireAfterSeconds"]; hasTTL {
		a.fail("raid health index unexpectedly has TTL: %#v", index)
	}
	if _, hasPartial := index["partialFilterExpression"]; hasPartial {
		a.fail("raid health index unexpectedly partial: %#v", index)
	}
}

func activityRaidTotal(a *activityCase, payload map[string]any, periodKey, direction string) map[string]any {
	period := activityRaidPeriod(a, payload, periodKey)
	totals := activityRequireArray(a, period["totals"], "raid payload."+periodKey+".totals")
	for _, raw := range totals {
		row := activityRequireMap(a, raw, "raid total row")
		if activityString(row["_id"]) == direction {
			return row
		}
	}
	a.fail("raid payload.%s totals missing direction %q: %v", periodKey, direction, totals)
	return nil
}

func activityRaidRecentByPeer(a *activityCase, payload map[string]any, periodKey, field, peerID string) (map[string]any, bool) {
	period := activityRaidPeriod(a, payload, periodKey)
	rows := activityRequireArray(a, period[field], "raid payload."+periodKey+"."+field)
	for _, raw := range rows {
		row := activityRequireMap(a, raw, "raid recent row")
		if activityString(row["peerID"]) == peerID {
			return row, true
		}
	}
	return nil, false
}

func activityRaidAnalyticsBody(a *activityCase) {
	activityAssertDryRun(a, activityDryRunRaidAnalyticsString)

	now := time.Now().UTC().Truncate(time.Millisecond)
	channel := "900000031"
	historyColl := activityRaidHistoryCollection
	summaryColl := activityRaidSummaryCollection

	expires := now.Add(30 * 24 * time.Hour)
	incomingAAt := now.Add(-600 * time.Minute)
	incomingBAt := now.Add(-480 * time.Minute)
	outgoingAt := now.Add(-300 * time.Minute)
	activityInsertMany(a, historyColl,
		activityRaidHistoryDoc("fixture-in-1001", channel, "incoming", "1001", "peer1001", "Peer😀", 40, incomingAAt, expires),
		activityRaidHistoryDoc("fixture-in-1002", channel, "incoming", "1002", "peer1002", "Peer2", 25, incomingBAt, expires),
		activityRaidHistoryDoc("fixture-out-1001", channel, "outgoing", "1001", "peer1001", "Peer😀", 60, outgoingAt, expires),
	)
	due := now.Add(-5 * time.Second)
	activityInsertMany(a, summaryColl, activityRaidSummarySeed(channel, due, due, time.UnixMilli(0).UTC()))
	if _, found := activityRaidFindIndex(a, summaryColl, activityRaidHealthIndexName); found {
		a.fail("raid health index unexpectedly existed before worker startup")
	}

	activityClearTelemetry(a)
	before := time.Now().UTC()
	activityRunOnceExit(a, 0)
	metrics := activityCollectTelemetry(a)

	summary := activityRequireDoc(a, summaryColl, bson.M{"_id": channel})
	if activityBool(summary["error"]) {
		a.fail("raid summary error=true")
	}
	if lease := activityRequireTime(a, summary["leaseUntil"], "raid summary leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("raid summary leaseUntil = %v, want epoch", lease)
	}
	if summary["payload"] == nil {
		a.fail("raid summary missing payload: %v", summary)
	}
	updatedAt := activityRequireTime(a, summary["updatedAt"], "raid summary updatedAt")
	if updatedAt.Before(before.Add(-time.Minute)) || updatedAt.After(time.Now().UTC().Add(time.Minute)) {
		a.fail("raid summary updatedAt = %v, outside run window", updatedAt)
	}
	payload := activityRequireMap(a, summary["payload"], "raid summary payload")
	for _, periodKey := range []string{"7", "30"} {
		incoming := activityRaidTotal(a, payload, periodKey, "incoming")
		if got := activityNumber(incoming["raids"]); got != 2 {
			a.fail("raid %s incoming raids = %v, want 2", periodKey, got)
		}
		if got := activityNumber(incoming["biggest"]); got != 40 {
			a.fail("raid %s incoming biggest = %v, want 40", periodKey, got)
		}
		outgoing := activityRaidTotal(a, payload, periodKey, "outgoing")
		if got := activityNumber(outgoing["raids"]); got != 1 {
			a.fail("raid %s outgoing raids = %v, want 1", periodKey, got)
		}
		recent, found := activityRaidRecentByPeer(a, payload, periodKey, "incoming", "1001")
		if !found {
			a.fail("raid %s incoming recent missing peer 1001", periodKey)
		}
		if got := activityString(recent["peerName"]); got != "Peer😀" {
			a.fail("raid %s peerName = %q, want UTF-8 Peer😀", periodKey, got)
		}
		lastOutgoing := activityRequireTime(a, recent["lastOutgoingAt"], "raid incoming lastOutgoingAt")
		if lastOutgoing.UnixMilli() != outgoingAt.UnixMilli() {
			a.fail("raid %s lastOutgoingAt = %v, want %v", periodKey, lastOutgoing, outgoingAt)
		}
	}
	refresh := activityRequireMap(a, summary["rustRefresh"], "raid rustRefresh")
	if got := activityNumber(refresh["version"]); got != 1 {
		a.fail("raid rustRefresh.version = %v, want 1", got)
	}
	if got := activityString(refresh["fingerprint"]); len(got) != 64 {
		a.fail("raid rustRefresh.fingerprint = %q, want 64-char hash", got)
	}

	activityRequireMetric(a, metrics, "worker", "raid_analytics.batch_channels", "ok", 1)
	activityRequireMetricPresent(a, metrics, "queue_run", "raid_analytics.phase.claimMs", "ok")
	activityRequireMetricPresent(a, metrics, "queue_run", "raid_analytics.phase.publishMs", "ok")
	activityRequireMetric(a, metrics, "worker", "raid_analytics.health_query", "ok", 1)
	activityRequireMetric(a, metrics, "worker", "raid_analytics.backlog_channels", "ok", 1)
	oldestAge := activityRequireMetricPresent(a, metrics, "worker", "raid_analytics.oldest_due_age_ms", "ok")
	if oldestAge <= 0 {
		a.fail("raid oldest_due_age_ms = %v, want positive", oldestAge)
	}
	activityRequireNoMetric(a, metrics, "worker", "raid_analytics.health_errors", "error")
	activityRaidRequireHealthIndex(a, summaryColl)

	// Requeueing an unchanged source must not rewrite payload or updatedAt.
	payloadBefore := activityJSON(a, summary["payload"])
	requeueAt := time.Now().UTC()
	activityUpdateOne(a, summaryColl, bson.M{"_id": channel}, bson.M{"$set": bson.M{
		"dirtyAt": requeueAt, "nextRefreshAt": requeueAt, "leaseUntil": time.UnixMilli(0).UTC(),
	}})
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	summary = activityRequireDoc(a, summaryColl, bson.M{"_id": channel})
	if activityBool(summary["error"]) {
		a.fail("duplicate queue set summary error=true")
	}
	if lease := activityRequireTime(a, summary["leaseUntil"], "duplicate queue leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("duplicate queue leaseUntil = %v, want epoch", lease)
	}
	if got := activityRequireTime(a, summary["updatedAt"], "duplicate queue updatedAt"); !got.Equal(updatedAt) {
		a.fail("duplicate queue rewrote updatedAt: got %v want %v", got, updatedAt)
	}
	if got := activityJSON(a, summary["payload"]); got != payloadBefore {
		a.fail("duplicate queue rewrote payload")
	}
	activityRequireMetric(a, metrics, "worker", "raid_analytics.batch_channels", "idle", 0)
	activityRequireMetricPresent(a, metrics, "queue_run", "raid_analytics.phase.claimMs", "idle")
	activityRequireNoMetric(a, metrics, "worker", "raid_analytics.health_errors", "error")

	// A new raid updates the aggregate counts and biggest raid.
	newRaidAt := time.Now().UTC().Truncate(time.Millisecond).Add(-4 * time.Minute)
	activityInsertMany(a, historyColl,
		activityRaidHistoryDoc("fixture-in-1003", channel, "incoming", "1003", "peer1003", "Peer3", 90, newRaidAt, expires),
	)
	requeueAt = time.Now().UTC()
	activityUpdateOne(a, summaryColl, bson.M{"_id": channel}, bson.M{"$set": bson.M{
		"dirtyAt": requeueAt, "nextRefreshAt": requeueAt, "leaseUntil": time.UnixMilli(0).UTC(),
	}})
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	summary = activityRequireDoc(a, summaryColl, bson.M{"_id": channel})
	payload = activityRequireMap(a, summary["payload"], "updated raid payload")
	incoming := activityRaidTotal(a, payload, "7", "incoming")
	if got := activityNumber(incoming["raids"]); got != 3 {
		a.fail("new raid 7 incoming raids = %v, want 3", got)
	}
	if got := activityNumber(incoming["biggest"]); got != 90 {
		a.fail("new raid 7 incoming biggest = %v, want 90", got)
	}
	incoming30 := activityRaidTotal(a, payload, "30", "incoming")
	if got := activityNumber(incoming30["raids"]); got != 3 {
		a.fail("new raid 30 incoming raids = %v, want 3", got)
	}
	newUpdatedAt := activityRequireTime(a, summary["updatedAt"], "new raid updatedAt")
	if !newUpdatedAt.After(updatedAt) {
		a.fail("new raid updatedAt = %v, want after %v", newUpdatedAt, updatedAt)
	}
	activityRequireMetric(a, metrics, "worker", "raid_analytics.batch_channels", "ok", 1)
	activityRequireMetricPresent(a, metrics, "queue_run", "raid_analytics.phase.publishMs", "ok")

	// Keep the completed channel quiet while later scenarios exercise other rows.
	activityUpdateOne(a, summaryColl, bson.M{"_id": channel}, bson.M{"$set": bson.M{
		"nextRefreshAt": time.Now().UTC().Add(24 * time.Hour),
	}})

	// A live lease blocks the claim; an expired lease is accepted by a fresh process.
	leasedChannel := "900000032"
	leasedDue := time.Now().UTC().Truncate(time.Millisecond).Add(-2 * time.Second)
	leasedFuture := time.Now().UTC().Add(time.Hour)
	activityInsertMany(a, summaryColl, activityRaidSummarySeed(leasedChannel, leasedDue, leasedDue, leasedFuture))
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	leased := activityRequireDoc(a, summaryColl, bson.M{"_id": leasedChannel})
	if _, present := leased["payload"]; present {
		a.fail("live lease should block raid summary publish: %v", leased)
	}
	if lease := activityRequireTime(a, leased["leaseUntil"], "live lease leaseUntil"); !lease.After(time.Now().UTC()) {
		a.fail("live lease leaseUntil = %v, want in the future", lease)
	}
	activityRequireMetric(a, metrics, "worker", "raid_analytics.batch_channels", "idle", 0)

	activityUpdateOne(a, summaryColl, bson.M{"_id": leasedChannel}, bson.M{"$set": bson.M{
		"leaseUntil": time.UnixMilli(0).UTC(),
	}})
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	leased = activityRequireDoc(a, summaryColl, bson.M{"_id": leasedChannel})
	if activityBool(leased["error"]) {
		a.fail("expired lease retry set error=true")
	}
	if lease := activityRequireTime(a, leased["leaseUntil"], "expired lease released"); lease.UnixMilli() != 0 {
		a.fail("expired lease retry leaseUntil = %v, want epoch", lease)
	}
	leasedPayload := activityRequireMap(a, leased["payload"], "expired lease payload")
	leasedTotals := activityRequireArray(a, activityRaidPeriod(a, leasedPayload, "7")["totals"], "expired lease totals")
	if len(leasedTotals) != 0 {
		a.fail("empty channel totals = %v, want empty", leasedTotals)
	}
	activityRequireMetric(a, metrics, "worker", "raid_analytics.batch_channels", "ok", 1)

	// A malformed history row fails the pass, retains the error state/phases and retries later.
	failChannel := "900000033"
	failDue := time.Now().UTC().Truncate(time.Millisecond).Add(-2 * time.Second)
	activityInsertMany(a, summaryColl, activityRaidSummarySeed(failChannel, failDue, failDue, time.UnixMilli(0).UTC()))
	activityInsertMany(a, historyColl, bson.M{
		"_id": "fixture-rogue", "channelID": failChannel, "direction": "incoming",
		"peerID": "1", "peerLogin": "bad", "peerName": "Bad", "viewers": 1,
		"occurredAt": "not-a-date", "expiresAt": activityRaidExpiry(failDue),
		"followsAfter": nil, "followsComputedAt": time.Now().UTC(),
	})
	activityClearTelemetry(a)
	beforeFail := time.Now().UTC()
	activityRunOnceExit(a, 1)
	metrics = activityCollectTelemetry(a)
	failed := activityRequireDoc(a, summaryColl, bson.M{"_id": failChannel})
	if !activityBool(failed["error"]) {
		a.fail("failed raid summary error = false, want true: %v", failed)
	}
	failedNext := activityRequireTime(a, failed["nextRefreshAt"], "failed summary nextRefreshAt")
	if !failedNext.After(beforeFail) {
		a.fail("failed summary nextRefreshAt = %v, want future after %v", failedNext, beforeFail)
	}
	if lease := activityRequireTime(a, failed["leaseUntil"], "failed summary leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("failed summary leaseUntil = %v, want epoch", lease)
	}
	if _, present := failed["payload"]; present {
		a.fail("failed summary must not publish payload: %v", failed)
	}
	activityRequireMetric(a, metrics, "worker", "raid_analytics.batch_channels", "error", 0)
	activityRequireMetricPresent(a, metrics, "queue_run", "raid_analytics.phase.claimMs", "error")
	activityRequireMetricPresent(a, metrics, "queue_run", "raid_analytics.phase.releaseMs", "error")

	activityDeleteMany(a, historyColl, bson.M{"_id": "fixture-rogue"})
	retryDue := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Second)
	activityUpdateOne(a, summaryColl, bson.M{"_id": failChannel}, bson.M{"$set": bson.M{
		"nextRefreshAt": retryDue, "leaseUntil": time.UnixMilli(0).UTC(),
	}})
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	retried := activityRequireDoc(a, summaryColl, bson.M{"_id": failChannel})
	if activityBool(retried["error"]) {
		a.fail("retried raid summary error=true")
	}
	if lease := activityRequireTime(a, retried["leaseUntil"], "retried summary leaseUntil"); lease.UnixMilli() != 0 {
		a.fail("retried summary leaseUntil = %v, want epoch", lease)
	}
	if retried["payload"] == nil {
		a.fail("retried raid summary missing payload: %v", retried)
	}
	activityRequireMetric(a, metrics, "worker", "raid_analytics.batch_channels", "ok", 1)

	// A conflicting health index makes worker startup fail before any pass;
	// dropping it lets a fresh process recreate the exact index and recover.
	if err := a.s.DB.Collection(summaryColl).Indexes().DropOne(a.ctx, activityRaidHealthIndexName); err != nil {
		a.fail("drop raid summary health index: %v", err)
	}
	if _, err := a.s.DB.Collection(summaryColl).Indexes().CreateOne(a.ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "nextRefreshAt", Value: 1}},
		Options: options.Index().SetName(activityRaidHealthIndexName),
	}); err != nil {
		a.fail("create conflicting raid summary health index: %v", err)
	}
	activityClearTelemetry(a)
	activityRunOnceExit(a, 1)
	if err := a.s.DB.Collection(summaryColl).Indexes().DropOne(a.ctx, activityRaidHealthIndexName); err != nil {
		a.fail("drop conflicting raid summary health index: %v", err)
	}
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	activityRequireMetric(a, metrics, "worker", "raid_analytics.health_query", "ok", 1)
	activityRequireNoMetric(a, metrics, "worker", "raid_analytics.health_errors", "error")
	activityRaidRequireHealthIndex(a, summaryColl)
}

func activityRaidExpiry(at time.Time) time.Time {
	return at.Add(30 * 24 * time.Hour)
}
