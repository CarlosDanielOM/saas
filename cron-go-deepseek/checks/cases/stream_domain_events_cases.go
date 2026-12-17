package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("domain-events", streamDomainEventsCase)
}

var streamDomainConsumerOrder = []string{
	"raid-history-v1",
	"stream-timeline-v1",
	"channel-goals-v1",
	"goal-custom-contributions-v1",
	"widget-actions-v1",
	"overlay-interactions-v1",
	"follow-defense-v1",
	"stream-analytics-v1",
	"stream-operations-v1",
	"chat-announcements-v1",
	"account-health-notifications-v1",
	"polar-plan-v1",
	"polar-credits-v1",
	"polar-rewards-v1",
	"polar-gifts-v1",
}

func streamDomainEventsCase(ctx context.Context, s *lab.Suite) error {
	if err := streamDomainDryRunCase(ctx, s); err != nil {
		return err
	}
	if err := streamDomainInvalidConfigCase(ctx, s); err != nil {
		return err
	}
	if err := streamDomainStreamStartedCase(ctx, s); err != nil {
		return err
	}
	if err := streamDomainPrerequisiteRetryCase(ctx, s); err != nil {
		return err
	}
	return streamDomainContractDeadCase(ctx, s)
}

func streamDomainDryRunCase(ctx context.Context, s *lab.Suite) error {
	if err := s.Redis.Set(ctx, "stream:domain:sentinel", "sentinel-😀", 0).Err(); err != nil {
		return fmt.Errorf("seed domain sentinel: %w", err)
	}
	res, err := s.RunDryRun(ctx, nil)
	if err != nil {
		return fmt.Errorf("domain-events dry-run: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "domain-events dry-run defaults"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "domain-events dry-run stdout"); err != nil {
		return err
	}
	payload, err := streamParseJSONObject(res.Stdout)
	if err != nil {
		return fmt.Errorf("domain-events dry-run: %w", err)
	}
	if err := streamRequireStringField(payload, "worker", "domain_events", "domain-events dry-run"); err != nil {
		return err
	}
	if err := streamRequireStringField(payload, "message", "Dry run mode - resolved configuration", "domain-events dry-run"); err != nil {
		return err
	}
	config := streamMap(payload["config"])
	if config == nil {
		return fmt.Errorf("domain-events dry-run config missing: %#v", payload["config"])
	}
	defaults := map[string]int64{
		"pollIntervalMs":     1000,
		"batchSize":          100,
		"maxAttempts":        5,
		"leaseMs":            60000,
		"executionTimeoutMs": 120000,
		"operationTimeoutMs": 60000,
		"leaseSafetyMs":      10000,
		"shutdownGraceMs":    5000,
		"restartDelayMs":     1000,
		"maxChildren":        15,
	}
	for key, want := range defaults {
		if err := streamRequireIntField(config, key, want, "domain-events dry-run defaults"); err != nil {
			return err
		}
	}
	if err := streamRequireStringField(config, "isolation", "persistent-child-per-consumer", "domain-events dry-run isolation"); err != nil {
		return err
	}
	if err := streamRequireStringField(config, "wakeups", "redis-hints-with-mongo-polling-fallback", "domain-events dry-run wakeups"); err != nil {
		return err
	}
	if err := streamRequireBoolField(config, "runOnce", true, "domain-events dry-run runOnce"); err != nil {
		return err
	}
	if value, exists := config["consumer"]; !exists || value != nil {
		return fmt.Errorf("domain-events dry-run consumer = %#v, want null", config["consumer"])
	}
	consumers := streamArray(config["consumers"])
	if len(consumers) != len(streamDomainConsumerOrder) {
		return fmt.Errorf("domain-events dry-run consumers length = %d, want %d", len(consumers), len(streamDomainConsumerOrder))
	}
	for index, expected := range streamDomainConsumerOrder {
		item := streamMap(consumers[index])
		if item == nil {
			return fmt.Errorf("domain-events dry-run consumer[%d] is not an object", index)
		}
		if got := streamStringValue(item["consumer"]); got != expected {
			return fmt.Errorf("domain-events dry-run consumer[%d] = %q, want %q", index, got, expected)
		}
		if topics := streamArray(item["topics"]); len(topics) == 0 {
			return fmt.Errorf("domain-events dry-run consumer %s has no topics", expected)
		}
		if versions := streamArray(item["schemaVersions"]); len(versions) == 0 {
			return fmt.Errorf("domain-events dry-run consumer %s has no schema versions", expected)
		}
	}

	customEnv := map[string]string{
		"DOMAIN_EVENTS_POLL_INTERVAL_MS":     "250",
		"DOMAIN_EVENTS_BATCH_SIZE":           "250",
		"DOMAIN_EVENTS_MAX_ATTEMPTS":         "2",
		"DOMAIN_EVENTS_LEASE_MS":             "5000",
		"DOMAIN_EVENTS_EXECUTION_TIMEOUT_MS": "2000",
		"DOMAIN_EVENTS_OPERATION_TIMEOUT_MS": "1250",
		"DOMAIN_EVENTS_SHUTDOWN_GRACE_MS":    "100",
		"DOMAIN_EVENTS_RESTART_DELAY_MS":     "100",
		"DOMAIN_EVENTS_WAKEUPS_ENABLED":      "false",
	}
	res, err = s.RunDryRun(ctx, customEnv)
	if err != nil {
		return fmt.Errorf("domain-events dry-run custom: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "domain-events dry-run custom"); err != nil {
		return err
	}
	payload, err = streamParseJSONObject(res.Stdout)
	if err != nil {
		return fmt.Errorf("domain-events dry-run custom: %w", err)
	}
	config = streamMap(payload["config"])
	custom := map[string]int64{
		"pollIntervalMs":     250,
		"batchSize":          250,
		"maxAttempts":        2,
		"leaseMs":            5000,
		"executionTimeoutMs": 2000,
		"operationTimeoutMs": 1250,
		"leaseSafetyMs":      833,
		"shutdownGraceMs":    100,
		"restartDelayMs":     100,
	}
	for key, want := range custom {
		if err := streamRequireIntField(config, key, want, "domain-events dry-run custom"); err != nil {
			return err
		}
	}
	if err := streamRequireStringField(config, "wakeups", "mongo-polling-only", "domain-events dry-run custom wakeups"); err != nil {
		return err
	}
	if err := streamRequireBoolField(config, "runOnce", true, "domain-events dry-run custom runOnce"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamDomainEventsCollection, bson.M{}, 0, "domain-events dry-run must not write events"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamDomainDeliveriesCollection, bson.M{}, 0, "domain-events dry-run must not write deliveries"); err != nil {
		return err
	}
	sentinel, err := s.Redis.Get(ctx, "stream:domain:sentinel").Result()
	if err != nil {
		return fmt.Errorf("read domain sentinel: %w", err)
	}
	if sentinel != "sentinel-😀" {
		return fmt.Errorf("domain sentinel changed to %q", sentinel)
	}
	return nil
}

func streamDomainInvalidConfigCase(ctx context.Context, s *lab.Suite) error {
	cases := []struct {
		label string
		env   map[string]string
		want  string
	}{
		{
			label: "batch zero",
			env:   map[string]string{"DOMAIN_EVENTS_BATCH_SIZE": "0"},
			want:  "Invalid DOMAIN_EVENTS_BATCH_SIZE",
		},
		{
			label: "blank poll",
			env:   map[string]string{"DOMAIN_EVENTS_POLL_INTERVAL_MS": ""},
			want:  "Invalid DOMAIN_EVENTS_POLL_INTERVAL_MS",
		},
		{
			label: "op timeout below poll",
			env: map[string]string{
				"DOMAIN_EVENTS_POLL_INTERVAL_MS":     "1000",
				"DOMAIN_EVENTS_OPERATION_TIMEOUT_MS": "1500",
			},
			want: "Invalid DOMAIN_EVENTS_OPERATION_TIMEOUT_MS",
		},
	}
	for _, tc := range cases {
		res, err := s.RunOnceWithTimeout(ctx, tc.env, 20*time.Second)
		if err != nil {
			return fmt.Errorf("domain-events invalid config (%s): framework error: %w", tc.label, err)
		}
		if err := streamRequireExit(res, nil, 1, "domain-events invalid config ("+tc.label+")"); err != nil {
			return err
		}
		if err := streamRequireUTF8(res.Stderr, "domain-events invalid config stderr"); err != nil {
			return err
		}
		if err := streamRequireContains(res.Stderr, tc.want, "domain-events invalid config ("+tc.label+")"); err != nil {
			return err
		}
	}
	if err := streamRequireCount(ctx, s, streamDomainEventsCollection, bson.M{}, 0, "domain-events invalid config baseline"); err != nil {
		return err
	}
	return nil
}

func streamDomainEventDocument(
	id bson.ObjectID,
	ownerID, channelID, streamID, eventKey, sourceEventID, eventType, topic string,
	occurredAt, journaledAt, expiresAt time.Time,
	payload, metadata bson.M,
) bson.M {
	document := bson.M{
		"_id":             id,
		"eventKey":        eventKey,
		"source":          "twitch-eventsub",
		"sourceEventId":   sourceEventID,
		"type":            eventType,
		"topic":           topic,
		"schemaVersion":   int32(1),
		"ownerUserId":     ownerID,
		"channelID":       channelID,
		"occurredAt":      occurredAt,
		"journaledAt":     journaledAt,
		"payload":         payload,
		"metadata":        metadata,
		"expiresAt":       expiresAt,
		"dispatchPending": true,
	}
	if streamID != "" {
		document["streamID"] = streamID
	}
	return document
}

func streamDomainDelivery(ctx context.Context, s *lab.Suite, consumer, eventKey, label string) (map[string]any, error) {
	return streamRequireFound(ctx, s, streamDomainDeliveriesCollection, bson.M{
		"consumer": consumer,
		"eventKey": eventKey,
	}, label)
}

func streamDomainStreamStartedCase(ctx context.Context, s *lab.Suite) error {
	const (
		channelID = "900001"
		streamID  = "900001001"
		adminID   = "900011"
	)
	userID := bson.NewObjectID()
	eventID := bson.NewObjectID()
	ownerID := userID.Hex()
	eventKey := "twitch:stream.started:fixture-😀-漢字-é:1"
	sourceEventID := "evt-😀-1"
	login := "FixtureLogin😀é"
	displayName := "Streamer 漢字"
	adminName := "Admin😀é"
	adminLower := strings.ToLower(adminName)
	now := time.Now().UTC().Truncate(time.Millisecond)
	occurredAt := now
	journaledAt := now
	expiresAt := now.Add(24 * time.Hour)
	if err := streamInsert(ctx, s, streamUsersCollection, bson.M{
		"_id":       userID,
		"name":      displayName,
		"plan_tier": "premium",
		"accounts": bson.A{bson.M{
			"type":            "twitch",
			"id":              channelID,
			"name":            displayName,
			"account_role":    "broadcaster",
			"actived":         false,
			"has_permissions": false,
			"chat_enabled":    false,
		}},
	}, "domain stream started user"); err != nil {
		return err
	}
	if err := streamInsert(ctx, s, streamAdminsCollection, bson.M{
		"channelID":   channelID,
		"adminID":     adminID,
		"adminName":   adminName,
		"actived":     true,
		"permissions": bson.A{"*"},
	}, "domain stream started admin"); err != nil {
		return err
	}
	startedISO := occurredAt.Format("2006-01-02T15:04:05.000Z")
	payload := bson.M{
		"subscription": bson.M{
			"id":      "sub-😀",
			"type":    "stream.online",
			"version": "1",
			"condition": bson.M{
				"broadcaster_user_id": channelID,
			},
		},
		"event": bson.M{
			"id":                     streamID,
			"broadcaster_user_id":    channelID,
			"broadcaster_user_login": login,
			"broadcaster_user_name":  displayName,
			"started_at":             startedISO,
		},
	}
	metadata := bson.M{
		"originalEventType":   "stream.online",
		"messageTimestamp":    startedISO,
		"subscriptionID":      "sub-😀",
		"subscriptionVersion": "1",
	}
	document := streamDomainEventDocument(eventID, ownerID, channelID, streamID, eventKey, sourceEventID,
		"stream.started", "channel", occurredAt, journaledAt, expiresAt, payload, metadata)
	document["subject"] = bson.M{
		"provider": "twitch",
		"kind":     "streaming-account",
		"id":       channelID,
	}
	if err := streamInsert(ctx, s, streamDomainEventsCollection, document, "domain stream started event"); err != nil {
		return err
	}
	env := map[string]string{
		"GROWTH_HMAC_KEY":               "stream-fixture-hmac-key-00000000000000000000",
		"DOMAIN_EVENTS_WAKEUPS_ENABLED": "false",
	}
	res, err := s.RunOnceWithTimeout(ctx, env, 30*time.Second)
	if err != nil {
		return fmt.Errorf("domain-events stream.started: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "domain-events stream.started"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "domain-events stream.started stdout"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stderr, "domain-events stream.started stderr"); err != nil {
		return err
	}

	eventDoc, err := streamRequireFound(ctx, s, streamDomainEventsCollection, bson.M{"_id": eventID}, "stream.started journal row")
	if err != nil {
		return err
	}
	if err := streamRequireBoolField(eventDoc, "dispatchPending", false, "stream.started dispatchPending"); err != nil {
		return err
	}
	if err := streamRequireStringField(eventDoc, "eventKey", eventKey, "stream.started eventKey UTF-8"); err != nil {
		return err
	}

	matched := []string{"stream-analytics-v1", "stream-operations-v1", "widget-actions-v1"}
	if err := streamRequireCount(ctx, s, streamDomainDeliveriesCollection, bson.M{}, int64(len(matched)), "stream.started delivery count"); err != nil {
		return err
	}
	for _, consumer := range matched {
		delivery, err := streamDomainDelivery(ctx, s, consumer, eventKey, "stream.started delivery "+consumer)
		if err != nil {
			return err
		}
		if err := streamRequireStringField(delivery, "status", "succeeded", consumer+" status"); err != nil {
			return err
		}
		if err := streamRequireIntField(delivery, "attempts", 1, consumer+" attempts"); err != nil {
			return err
		}
		if err := streamRequireStringField(delivery, "topic", "channel", consumer+" topic"); err != nil {
			return err
		}
		if got := streamStringValue(delivery["eventKey"]); got != eventKey {
			return fmt.Errorf("%s eventKey = %q, want %q", consumer, got, eventKey)
		}
		if eventIDValue, ok := streamObjectID(delivery["eventID"]); !ok || eventIDValue != eventID {
			return fmt.Errorf("%s eventID = %#v, want %s", consumer, delivery["eventID"], eventID.Hex())
		}
		for _, field := range []string{"lockedUntil", "leaseToken"} {
			if err := streamRequireNilField(delivery, field, consumer+"."+field); err != nil {
				return err
			}
		}
		for _, field := range []string{"lastError", "lastErrorCode", "lastPrerequisiteKind", "skipReason", "lastDeadLetterError"} {
			if err := streamRequireStringField(delivery, field, "", consumer+"."+field); err != nil {
				return err
			}
		}
		if err := streamRequireNilField(delivery, "deadLetteredAt", consumer+".deadLetteredAt"); err != nil {
			return err
		}
		if _, ok := streamTime(delivery["firstAttemptAt"]); !ok {
			return fmt.Errorf("%s firstAttemptAt is not a date: %#v", consumer, delivery["firstAttemptAt"])
		}
		if _, ok := streamTime(delivery["completedAt"]); !ok {
			return fmt.Errorf("%s completedAt is not a date: %#v", consumer, delivery["completedAt"])
		}
		if err := streamRequireTimeEqual(delivery["expiresAt"], expiresAt, consumer+" expiresAt"); err != nil {
			return err
		}
		checkpoint, err := streamRequireFound(ctx, s, streamDomainCheckpointsCollection, bson.M{
			"consumer": consumer,
			"topic":    "channel",
		}, "stream.started checkpoint "+consumer)
		if err != nil {
			return err
		}
		if got, ok := streamObjectID(checkpoint["lastEventID"]); !ok || got != eventID {
			return fmt.Errorf("%s checkpoint lastEventID = %#v, want %s", consumer, checkpoint["lastEventID"], eventID.Hex())
		}
	}
	if err := streamRequireCount(ctx, s, streamDomainCheckpointsCollection, bson.M{}, int64(len(matched)), "stream.started checkpoint count"); err != nil {
		return err
	}

	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 1, "stream.started session count"); err != nil {
		return err
	}
	session, err := streamRequireFound(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, "stream started session")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(session, "stream_id", streamID, "session stream_id"); err != nil {
		return err
	}
	if err := streamRequireStringField(session, "status", "live", "session status"); err != nil {
		return err
	}
	if err := streamRequireNilField(session, "ended_at", "session ended_at"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(session["started_at"], occurredAt, "session started_at"); err != nil {
		return err
	}
	if got := streamStringValue(session["channel"]); got != login {
		return fmt.Errorf("session channel = %q, want byte-exact %q", got, login)
	}
	if err := streamRequireUTF8(streamStringValue(session["channel"]), "session channel UTF-8"); err != nil {
		return err
	}
	applied := streamArray(session["applied_domain_event_keys"])
	if len(applied) != 1 || streamStringValue(applied[0]) != eventKey {
		return fmt.Errorf("session applied_domain_event_keys = %#v, want [%q]", applied, eventKey)
	}
	if err := streamRequireIntField(session, "sample_count", 0, "session sample_count"); err != nil {
		return err
	}
	if id, ok := streamObjectID(session["_id"]); !ok || id.IsZero() {
		return fmt.Errorf("session _id is not an ObjectID: %#v", session["_id"])
	}

	receipt, err := streamRequireFound(ctx, s, streamOpsReceiptsCollection, bson.M{"_id": eventKey}, "stream operations receipt")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(receipt, "channelID", channelID, "stream operations receipt channelID"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(receipt["expiresAt"], expiresAt, "stream operations receipt expiresAt"); err != nil {
		return err
	}
	steps := streamMap(receipt["steps"])
	if steps == nil {
		return fmt.Errorf("stream operations receipt steps missing: %#v", receipt["steps"])
	}
	for stepName, wantStatus := range map[string]string{
		"timers":  "completed",
		"admins":  "completed",
		"editors": "skipped",
		"vips":    "skipped",
	} {
		step := streamMap(steps[stepName])
		if step == nil {
			return fmt.Errorf("stream operations receipt missing step %s: %#v", stepName, steps)
		}
		if err := streamRequireStringField(step, "status", wantStatus, "receipt step "+stepName); err != nil {
			return err
		}
		if _, ok := streamTime(step["at"]); !ok {
			return fmt.Errorf("receipt step %s.at is not a date: %#v", stepName, step["at"])
		}
		if wantStatus == "skipped" {
			if got := streamStringValue(step["reason"]); got != "account_deactivated" {
				return fmt.Errorf("receipt step %s reason = %q, want account_deactivated", stepName, got)
			}
		}
	}
	activeTimers, err := s.Redis.SIsMember(ctx, "timer:active", channelID).Result()
	if err != nil {
		return fmt.Errorf("read timer:active: %w", err)
	}
	if !activeTimers {
		return fmt.Errorf("channel %s missing from timer:active", channelID)
	}
	isAdmin, err := s.Redis.SIsMember(ctx, fmt.Sprintf("twitch:%s:admins", channelID), adminLower).Result()
	if err != nil {
		return fmt.Errorf("read admin cache: %w", err)
	}
	if !isAdmin {
		return fmt.Errorf("admin %q missing from Redis admin cache", adminLower)
	}
	adminDetail, err := s.Redis.HGetAll(ctx, fmt.Sprintf("twitch:%s:admins:%s", channelID, adminID)).Result()
	if err != nil {
		return fmt.Errorf("read admin detail: %w", err)
	}
	if adminDetail["adminName"] != adminLower || adminDetail["permissions"] != `["*"]` {
		return fmt.Errorf("admin detail = %#v", adminDetail)
	}

	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, "stream.started growth outbox count"); err != nil {
		return err
	}
	outbox, err := streamRequireFound(ctx, s, streamGrowthOutboxCollection, bson.M{}, "stream.started growth outbox row")
	if err != nil {
		return err
	}
	creatorRef := streamStringValue(outbox["creator_ref"])
	if !streamHex(creatorRef, 64) {
		return fmt.Errorf("growth outbox creator_ref = %q, want 64 lowercase hex", creatorRef)
	}
	bodyText := streamStringValue(outbox["body"])
	if err := streamRequireUTF8(bodyText, "growth outbox body UTF-8"); err != nil {
		return err
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(bodyText), &body); err != nil {
		return fmt.Errorf("decode growth outbox body: %w", err)
	}
	for key, want := range map[string]string{
		"type":        "stream_observed",
		"platform":    "twitch",
		"bot_state":   "disabled",
		"plan_at_use": "premium",
		"creator_ref": creatorRef,
	} {
		if err := streamRequireStringField(body, key, want, "growth stream_observed"); err != nil {
			return err
		}
	}
	if !streamHex(streamStringValue(body["channel_ref"]), 64) {
		return fmt.Errorf("growth channel_ref invalid: %q", body["channel_ref"])
	}
	if !streamHex(streamStringValue(body["stream_ref"]), 64) {
		return fmt.Errorf("growth stream_ref invalid: %q", body["stream_ref"])
	}
	if !streamHex(streamStringValue(body["event_id"]), 32) {
		return fmt.Errorf("growth event_id invalid: %q", body["event_id"])
	}
	if _, ok := streamTime(body["occurred_at"]); !ok {
		// The serialized body is JSON, so timestamps are RFC3339 strings.
		if text, isString := streamString(body["occurred_at"]); !isString || text == "" {
			return fmt.Errorf("growth occurred_at invalid: %#v", body["occurred_at"])
		}
	}
	allowedKeys := map[string]bool{
		"type": true, "occurred_at": true, "platform": true,
		"creator_ref": true, "channel_ref": true, "stream_ref": true,
		"bot_state": true, "plan_at_use": true, "event_id": true,
	}
	for key := range body {
		if !allowedKeys[key] {
			return fmt.Errorf("growth stream_observed contains unexpected field %q", key)
		}
	}
	for _, forbidden := range []string{login, displayName, ownerID, "broadcaster_user", "customerId", "entryId"} {
		if strings.Contains(bodyText, forbidden) {
			return fmt.Errorf("growth outbox body leaked %q: %s", forbidden, streamClip(bodyText))
		}
	}
	sessionUpdatedBefore, ok := streamTime(session["updated_at"])
	if !ok {
		return fmt.Errorf("session updated_at is not a date: %#v", session["updated_at"])
	}
	receiptAdminAtBefore := streamMap(streamMap(receipt["steps"])["admins"])["at"]

	res, err = s.RunOnceWithTimeout(ctx, env, 30*time.Second)
	if err != nil {
		return fmt.Errorf("domain-events replay: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "domain-events replay"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamDomainDeliveriesCollection, bson.M{}, int64(len(matched)), "replay delivery count"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, 1, "replay session count"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, "replay growth outbox count"); err != nil {
		return err
	}
	sessionAfter, err := streamRequireFound(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, "replay session")
	if err != nil {
		return err
	}
	sessionUpdatedAfter, ok := streamTime(sessionAfter["updated_at"])
	if !ok || !sessionUpdatedAfter.Equal(sessionUpdatedBefore) {
		return fmt.Errorf("replay modified succeeded session updated_at: before %v after %#v", sessionUpdatedBefore, sessionAfter["updated_at"])
	}
	receiptAfter, err := streamRequireFound(ctx, s, streamOpsReceiptsCollection, bson.M{"_id": eventKey}, "replay receipt")
	if err != nil {
		return err
	}
	receiptAdminAtAfter := streamMap(streamMap(receiptAfter["steps"])["admins"])["at"]
	beforeTime, beforeOK := streamTime(receiptAdminAtBefore)
	afterTime, afterOK := streamTime(receiptAdminAtAfter)
	if !beforeOK || !afterOK || !beforeTime.Equal(afterTime) {
		return fmt.Errorf("replay rewrote completed receipt step time: before %#v after %#v", receiptAdminAtBefore, receiptAdminAtAfter)
	}
	outboxAfter, err := streamRequireFound(ctx, s, streamGrowthOutboxCollection, bson.M{}, "replay outbox")
	if err != nil {
		return err
	}
	if streamStringValue(outboxAfter["body"]) != bodyText {
		return errors.New("replay changed the durable growth outbox body")
	}
	return nil
}

func streamDomainPrerequisiteRetryCase(ctx context.Context, s *lab.Suite) error {
	const (
		channelID = "900002"
		eventKey  = "twitch:bits:fixture-😀:2"
		sourceID  = "bits-fixture-2"
	)
	userID := bson.NewObjectID()
	eventID := bson.NewObjectID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	occurredAt := now
	journaledAt := now
	expiresAt := now.Add(24 * time.Hour)
	iso := occurredAt.Format("2006-01-02T15:04:05.000Z")
	payload := bson.M{
		"subscription": bson.M{
			"id":      "sub-bits",
			"type":    "channel.bits.use",
			"version": "1",
			"condition": bson.M{
				"broadcaster_user_id": channelID,
			},
		},
		"event": bson.M{
			"broadcaster_user_id": channelID,
			"user_id":             "viewer-1",
			"user_name":           "Viewer 漢字😀",
			"bits":                int32(42),
		},
	}
	metadata := bson.M{
		"originalEventType":   "channel.bits.use",
		"messageTimestamp":    iso,
		"subscriptionID":      "sub-bits",
		"subscriptionVersion": "1",
	}
	document := streamDomainEventDocument(eventID, userID.Hex(), channelID, "", eventKey, sourceID,
		"channel.bits.received", "channel", occurredAt, journaledAt, expiresAt, payload, metadata)
	document["subject"] = bson.M{
		"provider": "twitch",
		"kind":     "streaming-account",
		"id":       channelID,
	}
	if err := streamInsert(ctx, s, streamDomainEventsCollection, document, "domain bits event"); err != nil {
		return err
	}
	// Earlier subcases keep their own fixtures in this shared per-worker
	// database (the stream.started session and growth row). Compare against
	// those live baselines instead of assuming an empty collections snapshot.
	sessionsBefore, err := streamCount(ctx, s, streamSessionsCollection, bson.M{})
	if err != nil {
		return fmt.Errorf("bits prerequisite session baseline: %w", err)
	}
	growthBefore, err := streamCount(ctx, s, streamGrowthOutboxCollection, bson.M{})
	if err != nil {
		return fmt.Errorf("bits prerequisite growth baseline: %w", err)
	}
	env := map[string]string{"DOMAIN_EVENTS_WAKEUPS_ENABLED": "false"}
	res, err := s.RunOnceWithTimeout(ctx, env, 30*time.Second)
	if err != nil {
		return fmt.Errorf("domain-events bits retry: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "domain-events bits prerequisite retry"); err != nil {
		return err
	}
	delivery, err := streamDomainDelivery(ctx, s, "stream-analytics-v1", eventKey, "bits prerequisite delivery")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(delivery, "status", "retry", "bits delivery status"); err != nil {
		return err
	}
	if err := streamRequireIntField(delivery, "attempts", 0, "bits delivery attempts refunded"); err != nil {
		return err
	}
	lastError := streamStringValue(delivery["lastError"])
	if err := streamRequireContains(lastError, "Missing prerequisite: metric-session:"+channelID+":", "bits prerequisite lastError"); err != nil {
		return err
	}
	if err := streamRequireUTF8(lastError, "bits prerequisite lastError UTF-8"); err != nil {
		return err
	}
	if err := streamRequireStringField(delivery, "lastErrorCode", "prerequisite_missing", "bits prerequisite code"); err != nil {
		return err
	}
	if err := streamRequireStringField(delivery, "lastPrerequisiteKind", "metric", "bits prerequisite kind"); err != nil {
		return err
	}
	for _, field := range []string{"lockedUntil", "leaseToken", "completedAt", "deadLetteredAt"} {
		if err := streamRequireNilField(delivery, field, "bits delivery "+field); err != nil {
			return err
		}
	}
	for _, field := range []string{"lastDeadLetterError", "skipReason"} {
		if err := streamRequireStringField(delivery, field, "", "bits delivery "+field); err != nil {
			return err
		}
	}
	if _, ok := streamTime(delivery["firstAttemptAt"]); !ok {
		return fmt.Errorf("bits delivery firstAttemptAt is not a date: %#v", delivery["firstAttemptAt"])
	}
	if err := streamRequireTimeNear(delivery["nextAttemptAt"], journaledAt.Add(30*time.Second), 2*time.Second, "bits delivery nextAttemptAt"); err != nil {
		return err
	}
	checkpoint, err := streamRequireFound(ctx, s, streamDomainCheckpointsCollection, bson.M{
		"consumer": "stream-analytics-v1",
		"topic":    "channel",
	}, "bits checkpoint")
	if err != nil {
		return err
	}
	if got, ok := streamObjectID(checkpoint["lastEventID"]); !ok || got != eventID {
		return fmt.Errorf("bits checkpoint lastEventID = %#v, want %s", checkpoint["lastEventID"], eventID.Hex())
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, 0, "bits prerequisite must not create sessions"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, sessionsBefore, "bits prerequisite must not change the session baseline"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, growthBefore, "bits prerequisite must not write growth"); err != nil {
		return err
	}
	return nil
}

func streamDomainContractDeadCase(ctx context.Context, s *lab.Suite) error {
	const (
		channelID = "900003"
		eventKey  = "twitch:contract-invalid:fixture-3"
		sourceID  = "contract-invalid-3"
	)
	userID := bson.NewObjectID()
	eventID := bson.NewObjectID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	iso := now.Format("2006-01-02T15:04:05.000Z")
	metadata := bson.M{"messageTimestamp": iso}
	document := streamDomainEventDocument(eventID, userID.Hex(), channelID, "", eventKey, sourceID,
		"channel.follow.received", "channel", now, now, now.Add(24*time.Hour), bson.M{}, metadata)
	document["subject"] = bson.M{
		"provider": "twitch",
		"kind":     "streaming-account",
		"id":       channelID,
	}
	if err := streamInsert(ctx, s, streamDomainEventsCollection, document, "domain contract invalid event"); err != nil {
		return err
	}
	sessionsBefore, err := streamCount(ctx, s, streamSessionsCollection, bson.M{})
	if err != nil {
		return fmt.Errorf("contract invalid session baseline: %w", err)
	}
	res, err := s.RunOnceWithTimeout(ctx, map[string]string{"DOMAIN_EVENTS_WAKEUPS_ENABLED": "false"}, 30*time.Second)
	if err != nil {
		return fmt.Errorf("domain-events contract dead: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "domain-events contract dead"); err != nil {
		return err
	}
	delivery, err := streamDomainDelivery(ctx, s, "stream-analytics-v1", eventKey, "contract invalid delivery")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(delivery, "status", "dead", "contract invalid status"); err != nil {
		return err
	}
	if err := streamRequireIntField(delivery, "attempts", 0, "contract invalid refunded attempts"); err != nil {
		return err
	}
	if err := streamRequireStringField(delivery, "lastErrorCode", "contract_invalid", "contract invalid error code"); err != nil {
		return err
	}
	lastError := streamStringValue(delivery["lastError"])
	if err := streamRequireContains(lastError, "originalEventType", "contract invalid lastError"); err != nil {
		return err
	}
	if err := streamRequireUTF8(lastError, "contract invalid lastError UTF-8"); err != nil {
		return err
	}
	if got := streamStringValue(delivery["lastDeadLetterError"]); got != lastError {
		return fmt.Errorf("contract invalid lastDeadLetterError = %q, want %q", got, lastError)
	}
	if err := streamRequireNilField(delivery, "nextAttemptAt", "contract invalid nextAttemptAt"); err != nil {
		return err
	}
	for _, field := range []string{"lockedUntil", "leaseToken"} {
		if err := streamRequireNilField(delivery, field, "contract invalid "+field); err != nil {
			return err
		}
	}
	if _, ok := streamTime(delivery["completedAt"]); !ok {
		return fmt.Errorf("contract invalid completedAt is not a date: %#v", delivery["completedAt"])
	}
	if _, ok := streamTime(delivery["deadLetteredAt"]); !ok {
		return fmt.Errorf("contract invalid deadLetteredAt is not a date: %#v", delivery["deadLetteredAt"])
	}
	if err := streamRequireStringField(delivery, "lastPrerequisiteKind", "", "contract invalid prerequisite kind"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{"channelID": channelID}, 0, "contract invalid must not create sessions"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamSessionsCollection, bson.M{}, sessionsBefore, "contract invalid must not change the session baseline"); err != nil {
		return err
	}
	return nil
}
