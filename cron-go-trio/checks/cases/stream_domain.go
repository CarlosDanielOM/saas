package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/registry"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func init() { lab.Register("domain-events", streamDomain) }

const streamConsumer = "stream-analytics-v1"

func streamBitsEvent(now time.Time, name string, bits int, offset time.Duration) bson.M {
	return bson.M{
		"_id":      bson.NewObjectIDFromTimestamp(now.Add(offset)),
		"eventKey": "twitch-eventsub:" + name + ":channel.bits.received", "sourceEventId": name,
		"source": "twitch-eventsub", "type": "channel.bits.received", "topic": "channel", "schemaVersion": 1,
		"subject": bson.M{"provider": "twitch", "kind": "streaming-account", "id": "771"}, "channelID": "771",
		"occurredAt": now.Add(-10 * time.Minute), "journaledAt": now, "expiresAt": now.Add(24 * time.Hour), "dispatchPending": true,
		"payload": bson.M{
			"subscription": bson.M{"type": "channel.bits.use", "version": "1"},
			"event":        bson.M{"broadcaster_user_id": "771", "user_name": "Lúa 🌙", "bits": bits},
		},
		"metadata": bson.M{"originalEventType": "channel.bits.use"},
	}
}

func streamFollowEvent(at time.Time, name string) bson.M {
	return bson.M{
		"_id": bson.NewObjectIDFromTimestamp(at), "sourceEventId": name,
		"eventKey": "twitch-eventsub:" + name + ":channel.follow.received",
		"source":   "twitch-eventsub", "type": "channel.follow.received", "topic": "channel", "schemaVersion": 1,
		"subject": bson.M{"provider": "twitch", "kind": "streaming-account", "id": "771"}, "channelID": "771",
		"occurredAt": at, "journaledAt": at, "expiresAt": at.Add(24 * time.Hour), "dispatchPending": true,
		"payload": bson.M{
			"subscription": bson.M{"type": "channel.follow", "version": "2"},
			"event":        bson.M{"broadcaster_user_id": "771", "user_id": "882", "followed_at": at.Format(time.RFC3339Nano)},
		},
		"metadata": bson.M{"originalEventType": "channel.follow"},
	}
}

func streamDomain(ctx context.Context, s *lab.Suite) error {
	_, err := s.Exec(ctx, nil, "--once", "--consumer="+streamConsumer)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return errors.New("unsupervised domain consumer should exit 1")
	}
	journal := s.DB.Collection("domain_events")
	deliveries := s.DB.Collection("domain_event_deliveries")
	checkpoints := s.DB.Collection("domain_event_checkpoints")
	sessions := s.DB.Collection("streamsessions")
	now := time.Now().UTC().Truncate(time.Millisecond)
	offline := streamFollowEvent(now.Add(-2*time.Hour), "offline")
	follow := streamFollowEvent(now.Add(-40*time.Second), "before-start-arrived")
	missing := streamBitsEvent(now, "recover", 11, -2*time.Second)
	bad := streamBitsEvent(now, "malformed", 0, -time.Second)
	future := streamBitsEvent(now, "future", 99, 0)
	future["schemaVersion"] = 2
	if _, err := journal.InsertMany(ctx, []bson.M{offline, follow, missing, bad, future}); err != nil {
		return err
	}
	if _, err := deliveries.InsertOne(ctx, bson.M{
		"consumer": streamConsumer, "topic": "channel", "eventID": bson.NewObjectID(), "eventKey": "lost",
		"status": "processing", "leaseToken": "expired", "lockedUntil": now.Add(-time.Minute), "attempts": 1,
		"expiresAt": now.Add(time.Hour),
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	zero := int32(0)
	if err := streamIndexes(ctx, journal, map[string]streamIndex{
		"dispatchPending_1__id_1":         {Key: streamKeys("dispatchPending", "_id"), Filter: bson.D{{Key: "dispatchPending", Value: true}}},
		"eventKey_1":                      {Key: streamKeys("eventKey"), Unique: true},
		"source_1_sourceEventId_1_type_1": {Key: streamKeys("source", "sourceEventId", "type"), Unique: true},
		"expiresAt_1":                     {Key: streamKeys("expiresAt"), Expiry: &zero},
	}); err != nil {
		return err
	}
	if err := streamIndexes(ctx, deliveries, map[string]streamIndex{
		"consumer_1_eventKey_1":               {Key: streamKeys("consumer", "eventKey"), Unique: true},
		"expiresAt_1":                         {Key: streamKeys("expiresAt"), Expiry: &zero},
		"consumer_1_status_1_nextAttemptAt_1": {Key: streamKeys("consumer", "status", "nextAttemptAt")},
	}); err != nil {
		return err
	}
	if err := streamIndexes(ctx, checkpoints, map[string]streamIndex{
		"consumer_1_topic_1": {Key: streamKeys("consumer", "topic"), Unique: true},
	}); err != nil {
		return err
	}
	checkpoint := bson.M{"consumer": streamConsumer, "topic": "channel", "lastEventID": bad["_id"], "updatedAt": streamType("date")}
	if err := streamCount(ctx, checkpoints, checkpoint, 1, "checkpoint advances past scheduled recovery, excludes unsupported schema"); err != nil {
		return err
	}
	if err := streamCount(ctx, journal, bson.M{"dispatchPending": false}, 5, "acknowledged dispatch"); err != nil {
		return err
	}
	if err := streamCount(ctx, deliveries, bson.M{
		"consumer": streamConsumer, "eventID": offline["_id"], "status": "skipped", "attempts": 0,
		"lastErrorCode": "", "lastError": "", "lastPrerequisiteKind": "", "skipReason": "Offline follow: no stream session at follow time",
		"completedAt": streamType("date"), "nextAttemptAt": streamType("null"),
	}, 1, "offline follow retained without a stream metric or failure"); err != nil {
		return err
	}
	wait := bson.M{
		"consumer": streamConsumer, "eventID": follow["_id"], "status": "retry", "attempts": 0,
		"lastErrorCode": "", "lastError": "", "lastPrerequisiteKind": "metric", "nextAttemptAt": now.Add(50 * time.Second),
	}
	if err := streamCount(ctx, deliveries, wait, 1, "late stream check scheduled without an error"); err != nil {
		return err
	}
	if err := streamCount(ctx, deliveries, bson.M{"eventID": future["_id"]}, 0, "no future schema deliveries"); err != nil {
		return err
	}
	if err := streamCount(ctx, deliveries, bson.M{
		"eventKey": "lost", "status": "dead", "lastErrorCode": "journal_missing",
		"leaseToken": streamType("null"), "lockedUntil": streamType("null"),
	}, 1, "expired claim without journal"); err != nil {
		return err
	}
	if err := streamCount(ctx, deliveries, bson.M{
		"eventID": bad["_id"], "consumer": streamConsumer, "status": "dead",
		"lastErrorCode": "contract_invalid", "attempts": 0, "deadLetteredAt": streamType("date"),
	}, 1, "invalid event isolated without consuming retries"); err != nil {
		return err
	}
	if err := streamCount(ctx, deliveries, bson.M{
		"eventID": missing["_id"], "consumer": "widget-actions-v1", "status": "skipped", "attempts": 0,
		"skipReason": "Event exceeds maxEventAgeMs 300000 for widget-actions-v1",
	}, 1, "stale widget effect suppressed"); err != nil {
		return err
	}
	retry := bson.M{
		"consumer": streamConsumer, "eventID": missing["_id"], "eventKey": missing["eventKey"],
		"status": "retry", "attempts": bson.M{"$type": "int", "$eq": 0},
		"lastErrorCode": "prerequisite_missing", "lastPrerequisiteKind": "metric",
		"leaseToken": streamType("null"), "lockedUntil": streamType("null"),
		"nextAttemptAt": now.Add(30 * time.Second), "expiresAt": missing["expiresAt"],
	}
	if err := streamCount(ctx, deliveries, retry, 1, "session prerequisite retries at journal +30s"); err != nil {
		return err
	}

	// Restore the missing session and make the retry eligible. A different,
	// newly committed event sorts behind the checkpoint and needs dispatchPending.
	id := bson.NewObjectID()
	if _, err := sessions.InsertOne(ctx, bson.M{
		"_id": id, "channelID": "771", "stream_id": "880", "started_at": now.Add(-time.Hour), "ended_at": nil,
		"status": "live", "bits": 2,
	}); err != nil {
		return err
	}
	if _, err := deliveries.UpdateOne(ctx, retry, bson.M{"$set": bson.M{"nextAttemptAt": now}}); err != nil {
		return err
	}
	if _, err := deliveries.UpdateOne(ctx, wait, bson.M{"$set": bson.M{"nextAttemptAt": now}}); err != nil {
		return err
	}
	late := streamBitsEvent(now, "late", 7, -3*time.Second)
	if _, err := journal.InsertOne(ctx, late); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	success := bson.M{
		"consumer": streamConsumer, "eventID": bson.M{"$in": bson.A{missing["_id"], late["_id"], follow["_id"]}},
		"status": "succeeded", "attempts": 1, "lastErrorCode": "", "lastPrerequisiteKind": "",
		"completedAt": streamType("date"), "leaseToken": streamType("null"), "lockedUntil": streamType("null"),
		"nextAttemptAt": streamType("null"),
	}
	if err := streamCount(ctx, deliveries, success, 3, "session checks and late dispatch committed"); err != nil {
		return err
	}
	if err := streamCount(ctx, s.DB.Collection("stream_markers"), bson.M{
		"session_id": id, "key": "event:" + late["eventKey"].(string), "label": "Lúa 🌙", "kind": "bits",
		"value": 7, "occurredAt": late["occurredAt"],
		"expiresAt": late["occurredAt"].(time.Time).Add(90 * 24 * time.Hour),
	}, 1, "independent timeline delivery"); err != nil {
		return err
	}

	// Simulate an interrupted acknowledgement after committing the metric.
	// Redelivery must be fenced both by the durable receipt and delivery key.
	if _, err := deliveries.UpdateOne(ctx, bson.M{
		"consumer": streamConsumer, "eventID": late["_id"],
	}, bson.M{"$set": bson.M{"status": "processing", "lockedUntil": now, "leaseToken": "interrupted", "completedAt": nil}}); err != nil {
		return err
	}
	if _, err := journal.UpdateMany(ctx, bson.M{}, bson.M{"$set": bson.M{"dispatchPending": true}}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := streamCount(ctx, deliveries, bson.M{
		"eventID": late["_id"], "consumer": streamConsumer, "status": "succeeded", "attempts": 2,
	}, 1, "reclaimed expired delivery"); err != nil {
		return err
	}
	if err := streamCount(ctx, deliveries, bson.M{"eventID": late["_id"]}, 4, "exactly one delivery per matching consumer"); err != nil {
		return err
	}
	if err := streamCount(ctx, checkpoints, checkpoint, 1, "late replay never moves checkpoint backwards"); err != nil {
		return err
	}
	if err := streamCount(ctx, sessions, bson.M{
		"_id": id, "bits": 20, "follows": 1,
		"applied_domain_event_keys": bson.M{"$size": 3, "$all": bson.A{late["eventKey"], missing["eventKey"], follow["eventKey"]}},
	}, 1, "metric exactly once across retries and replay"); err != nil {
		return err
	}
	// Exercise the exact indexed Admin filter against real BSON. The same
	// message on a fresh delivery, a different consumer or a compound failure
	// must not be classified as historical editor authorization.
	old := now.Add(-25 * time.Hour)
	const prefix = "Reconciling channel editors failed: "
	for i, reason := range []string{"Invalid OAuth token\nError: old trace", "[⚠️] Streamer does not have valid permissions to access this feature, please reauthorize", "Invalid OAuth token", "Invalid OAuth token", "Invalid OAuth token; timers: write failed", "Twitch editor lookup failed (500)"} {
		doc := bson.M{"eventKey": fmt.Sprintf("auth-test-%d", i), "status": "dead", "consumer": "stream-operations-v1", "deadLetteredAt": old, "updatedAt": old, "lastErrorCode": "handler_failed", "lastDeadLetterError": prefix + reason}
		if i == 2 {
			doc["deadLetteredAt"] = now
		}
		if i == 3 {
			doc["consumer"] = streamConsumer
		}
		if _, err := deliveries.InsertOne(ctx, doc); err != nil {
			return err
		}
	}
	for _, probe := range registry.QueueFor("domain-events").Documents(now) {
		if probe.Metric != "dead_auth" {
			continue
		}
		n, err := deliveries.CountDocuments(ctx, probe.Filter, options.Count().SetHint(probe.Hint))
		if err != nil {
			return err
		}
		if n != 2 {
			return fmt.Errorf("historical editor auth count %d want 2", n)
		}
		return nil
	}
	return errors.New("missing historical auth probe")
}
