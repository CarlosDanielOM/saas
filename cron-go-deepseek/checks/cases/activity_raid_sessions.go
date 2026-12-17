package main

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("raid-sessions", activityRaidSessionsCase)
}

func activityRaidSessionsCase(ctx context.Context, s *lab.Suite) error {
	return activityRunCase(ctx, s, activityRaidSessionsBody)
}

func activityRaidSessionDoc(id, channel, eventID, raiderID, raiderLogin, raiderName string, startedAt time.Time, retentionHours float64, backfillUntil time.Time) bson.M {
	expiresAt := startedAt.Add(24 * time.Hour)
	if retentionHours == 72 {
		expiresAt = startedAt.Add(72 * time.Hour)
	}
	purgeAt := expiresAt.Add(time.Hour)
	return bson.M{
		"_id": id, "channelID": channel, "eventID": eventID,
		"raiderID": raiderID, "raiderLogin": raiderLogin, "raiderName": raiderName,
		"viewers": 50, "startedAt": startedAt, "endedAt": nil,
		"captureUntil": startedAt.Add(30 * time.Minute), "retentionHours": retentionHours,
		"expiresAt": expiresAt, "purgeAt": purgeAt, "backfillUntil": backfillUntil,
		"backfillCursor": "", "backfillDone": false, "manualRequestID": "",
	}
}

func activityRaidSessionsBody(a *activityCase) {
	activityAssertDryRun(a, activityDryRunRaidSessionsString)

	now := time.Now().UTC().Truncate(time.Millisecond)
	channelA := "900000021"
	channelB := "900000022"
	startedA := now.Add(-2 * time.Hour)
	startedB := now.Add(-1 * time.Hour)
	eventID := bson.NewObjectID()
	eventOccurredAt := startedB.Add(time.Minute)

	activityInsertMany(a, activityRaidSessionCollection,
		activityRaidSessionDoc("fixture-raid-session-a", channelA, "fixture-raid-a", "900000091", "raider-a", "Raider😀", startedA, 24, startedA.Add(30*time.Minute)),
		activityRaidSessionDoc("fixture-raid-session-b", channelB, "fixture-raid-b", "900000092", "raider-b", "Raider2", startedB, 24, startedB.Add(30*time.Minute)),
	)
	activityInsertMany(a, activityDomainEventsCollection, bson.M{
		"_id": eventID, "channelID": channelB, "source": "twitch-eventsub", "type": "channel.follow.received",
		"occurredAt": eventOccurredAt, "journaledAt": eventOccurredAt.Add(time.Minute),
		"eventKey": "follow-b😀", "expiresAt": now.Add(24 * time.Hour),
		"payload": bson.M{"event": bson.M{
			"user_id": "900000093", "user_login": "followerñ", "user_name": "Fóllower😀",
		}},
	})

	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics := activityCollectTelemetry(a)
	if got := activityCount(a, activityRaidSessionCollection, bson.M{
		"retentionHours": bson.M{"$lt": 72},
		"expiresAt":      bson.M{"$gt": now},
		"startedAt":      bson.M{"$gt": now.Add(-72 * time.Hour)},
	}); got != 1 {
		a.fail("sessions pending retention widen after first tick = %d, want 1", got)
	}
	sessionA := activityRequireDoc(a, activityRaidSessionCollection, bson.M{"_id": "fixture-raid-session-a"})
	sessionB := activityRequireDoc(a, activityRaidSessionCollection, bson.M{"_id": "fixture-raid-session-b"})
	if !activityBool(sessionA["backfillDone"]) {
		a.fail("earliest session backfillDone = false after first tick")
	}
	if activityBool(sessionB["backfillDone"]) {
		a.fail("second session backfillDone = true after one bounded tick")
	}
	widened := 0
	for _, session := range []bson.M{sessionA, sessionB} {
		startedAt := activityRequireTime(a, session["startedAt"], "session startedAt")
		expiresAt := activityRequireTime(a, session["expiresAt"], "session expiresAt")
		purgeAt := activityRequireTime(a, session["purgeAt"], "session purgeAt")
		if activityNumber(session["retentionHours"]) == 72 {
			widened++
			if expiresAt.UnixMilli() != startedAt.Add(72*time.Hour).UnixMilli() {
				a.fail("widened session expiresAt = %v, want startedAt+72h", expiresAt)
			}
			if purgeAt.UnixMilli() != startedAt.Add(73*time.Hour).UnixMilli() {
				a.fail("widened session purgeAt = %v, want startedAt+73h", purgeAt)
			}
		} else {
			if expiresAt.UnixMilli() != startedAt.Add(24*time.Hour).UnixMilli() {
				a.fail("unwidened session expiresAt = %v, want startedAt+24h", expiresAt)
			}
			if purgeAt.UnixMilli() != startedAt.Add(25*time.Hour).UnixMilli() {
				a.fail("unwidened session purgeAt = %v, want startedAt+25h", purgeAt)
			}
		}
	}
	if widened != 1 {
		a.fail("sessions widened after first tick = %d, want 1", widened)
	}
	activityRequireMetric(a, metrics, "worker", "raid_sessions.batch_items", "ok", 1)
	activityRequireNoMetric(a, metrics, "worker", "raid_sessions.health_query", "ok")
	activityRequireNoMetric(a, metrics, "worker", "raid_sessions.health_query", "error")

	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	sessionA = activityRequireDoc(a, activityRaidSessionCollection, bson.M{"_id": "fixture-raid-session-a"})
	sessionB = activityRequireDoc(a, activityRaidSessionCollection, bson.M{"_id": "fixture-raid-session-b"})
	for _, session := range []bson.M{sessionA, sessionB} {
		startedAt := activityRequireTime(a, session["startedAt"], "session startedAt")
		if got := activityNumber(session["retentionHours"]); got != 72 {
			a.fail("session retentionHours = %v, want 72", got)
		}
		if got := activityRequireTime(a, session["expiresAt"], "session expiresAt"); got.UnixMilli() != startedAt.Add(72*time.Hour).UnixMilli() {
			a.fail("session expiresAt = %v, want startedAt+72h", got)
		}
		if got := activityRequireTime(a, session["purgeAt"], "session purgeAt"); got.UnixMilli() != startedAt.Add(73*time.Hour).UnixMilli() {
			a.fail("session purgeAt = %v, want startedAt+73h", got)
		}
		if !activityBool(session["backfillDone"]) {
			a.fail("session %v backfillDone = false after second tick", session["_id"])
		}
	}
	if cursor := activityString(sessionB["backfillCursor"]); cursor != eventID.Hex() {
		a.fail("session B backfillCursor = %q, want %q", cursor, eventID.Hex())
	}
	if cursor := activityString(sessionA["backfillCursor"]); cursor != "" {
		a.fail("empty backfill session A cursor = %q, want empty", cursor)
	}
	follower := activityRequireDoc(a, activityRaidFollowerCollection, bson.M{
		"sessionID": "fixture-raid-session-b",
		"userID":    "900000093",
	})
	if got := activityString(follower["channelID"]); got != channelB {
		a.fail("follower channelID = %q, want %q", got, channelB)
	}
	if got := activityString(follower["eventID"]); got != "follow-b😀" {
		a.fail("follower eventID = %q, want UTF-8 follow-b😀", got)
	}
	if got := activityString(follower["login"]); got != "followerñ" {
		a.fail("follower login = %q, want UTF-8 followerñ", got)
	}
	if got := activityString(follower["name"]); got != "Fóllower😀" {
		a.fail("follower name = %q, want UTF-8 Fóllower😀", got)
	}
	if got := activityRequireTime(a, follower["purgeAt"], "follower purgeAt"); got.UnixMilli() != startedB.Add(73*time.Hour).UnixMilli() {
		a.fail("follower purgeAt = %v, want startedAt+73h", got)
	}
	if got := activityRequireTime(a, follower["followedAt"], "follower followedAt"); got.UnixMilli() != eventOccurredAt.UnixMilli() {
		a.fail("follower followedAt = %v, want event occurredAt %v", got, eventOccurredAt)
	}
	activityRequireMetric(a, metrics, "worker", "raid_sessions.batch_items", "ok", 2)
	activityRequireNoMetric(a, metrics, "worker", "raid_sessions.health_query", "ok")

	// A rejected retention update fails the pass; retrying after the validation
	// conflict clears completes the same session.
	activityDropCollections(a, activityRaidSessionCollection, activityRaidFollowerCollection)
	err := a.s.DB.CreateCollection(a.ctx, activityRaidSessionCollection, options.CreateCollection().SetValidator(bson.M{
		"retentionHours": bson.M{"$lte": 24},
	}))
	if err != nil {
		a.fail("create validated raid_sessions collection: %v", err)
	}
	channelC := "900000023"
	startedC := now.Add(-90 * time.Minute)
	activityInsertMany(a, activityRaidSessionCollection,
		activityRaidSessionDoc("fixture-raid-session-c", channelC, "fixture-raid-c", "900000094", "raider-c", "Raider3", startedC, 24, startedC.Add(30*time.Minute)),
	)
	activityClearTelemetry(a)
	activityRunOnceExit(a, 1)
	metrics = activityCollectTelemetry(a)
	failedSession := activityRequireDoc(a, activityRaidSessionCollection, bson.M{"_id": "fixture-raid-session-c"})
	if got := activityNumber(failedSession["retentionHours"]); got != 24 {
		a.fail("failed retention update changed retentionHours to %v", got)
	}
	if activityBool(failedSession["backfillDone"]) {
		a.fail("failed retention update must not run backfill")
	}
	activityRequireMetric(a, metrics, "worker", "raid_sessions.batch_items", "error", 0)
	activityRequireNoMetric(a, metrics, "worker", "raid_sessions.health_query", "ok")

	if err := a.s.DB.RunCommand(a.ctx, bson.D{
		{Key: "collMod", Value: activityRaidSessionCollection},
		{Key: "validationLevel", Value: "off"},
	}).Err(); err != nil {
		a.fail("disable raid_sessions validator: %v", err)
	}
	activityClearTelemetry(a)
	activityRunOnceExit(a, 0)
	metrics = activityCollectTelemetry(a)
	recovered := activityRequireDoc(a, activityRaidSessionCollection, bson.M{"_id": "fixture-raid-session-c"})
	if got := activityNumber(recovered["retentionHours"]); got != 72 {
		a.fail("recovered retentionHours = %v, want 72", got)
	}
	if !activityBool(recovered["backfillDone"]) {
		a.fail("recovered empty backfill not closed")
	}
	if got := activityRequireTime(a, recovered["expiresAt"], "recovered expiresAt"); got.UnixMilli() != startedC.Add(72*time.Hour).UnixMilli() {
		a.fail("recovered expiresAt = %v, want startedAt+72h", got)
	}
	if got := activityRequireTime(a, recovered["purgeAt"], "recovered purgeAt"); got.UnixMilli() != startedC.Add(73*time.Hour).UnixMilli() {
		a.fail("recovered purgeAt = %v, want startedAt+73h", got)
	}
	activityRequireMetric(a, metrics, "worker", "raid_sessions.batch_items", "ok", 1)
	activityRequireNoMetric(a, metrics, "worker", "raid_sessions.health_query", "ok")
}
