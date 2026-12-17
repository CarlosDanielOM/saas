package main

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("follow-defense-actions", defenseTestFollowDefenseActions)
}

func defenseSeedActionControl(ctx context.Context, s *lab.Suite, channelID string, cancelledThrough time.Time, now time.Time) error {
	epoch := time.UnixMilli(0).UTC()
	_, err := s.DB.Collection("follow_defense_controls").InsertOne(ctx, bson.M{
		"_id":              channelID,
		"cancelledThrough": cancelledThrough.UTC(),
		"pendingUntil":     now.Add(time.Hour).UTC(),
		"nextAllowedAt":    epoch,
		"lastServedAt":     epoch,
		"ratePerSecond":    int32(5),
		"successStreak":    int64(0),
		"lockedUntil":      epoch,
		"leaseToken":       "",
	})
	return err
}

func defenseSeedAction(ctx context.Context, s *lab.Suite, channelID, eventID, kind, mode, authorization, raidSessionID string, authorizedAt, followedAt, expiresAt time.Time, now time.Time) (string, error) {
	id := defenseActionDocID(channelID, eventID, kind)
	document := bson.M{
		"_id":            id,
		"channelID":      channelID,
		"eventID":        eventID,
		"kind":           kind,
		"followerID":     "defense-user-" + eventID,
		"authorization":  authorization,
		"raidSessionID":  raidSessionID,
		"raidFollowerID": "",
		"raidRequestID":  "",
		"reason":         "DimaBot follow defense attack mode",
		"message":        "",
		"mode":           mode,
		"authorizedAt":   authorizedAt.UTC(),
		"followedAt":     followedAt.UTC(),
		"status":         "pending",
		"nextAttemptAt":  now.Add(-time.Second).UTC(),
		"lockedUntil":    time.UnixMilli(0).UTC(),
		"leaseToken":     "",
		"attempts":       int32(0),
		"failures":       int64(0),
		"lastStatus":     int32(0),
		"lastMessage":    "",
		"completedAt":    nil,
		"expiresAt":      expiresAt.UTC(),
		"purgeAt":        now.Add(7 * 24 * time.Hour).UTC(),
		"auditPending":   false,
		"createdAt":      now.Add(-2 * time.Second).UTC(),
		"updatedAt":      now.Add(-2 * time.Second).UTC(),
	}
	_, err := s.DB.Collection("follow_defense_actions").InsertOne(ctx, document)
	return id, err
}

func defenseActionStatus(ctx context.Context, s *lab.Suite, id string) (bson.M, error) {
	doc, found, err := defenseFindOne(ctx, s.DB.Collection("follow_defense_actions"), bson.M{"_id": id})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("action %s not found", id)
	}
	return doc, nil
}

func defenseTestFollowDefenseActions(ctx context.Context, s *lab.Suite) error {
	dry, err := defenseRunDry(ctx, s, nil, "actions dry-run")
	if err != nil {
		return err
	}
	const dryExpected = "{\"worker\":\"follow-defense-actions\",\"initialRequestsPerSecond\":5,\"maximumRequestsPerSecond\":10,\"adaptivePacing\":true,\"deadlineMinutes\":60}\n"
	if dry.Stdout != dryExpected {
		return fmt.Errorf("actions dry-run stdout = %q, want %q", dry.Stdout, dryExpected)
	}
	keyCount, err := s.Redis.DBSize(ctx).Result()
	if err != nil {
		return fmt.Errorf("dry-run redis dbsize: %w", err)
	}
	if keyCount != 0 {
		return fmt.Errorf("actions dry-run touched redis (%d keys)", keyCount)
	}
	collections, err := s.DB.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return err
	}
	if len(collections) != 0 {
		return fmt.Errorf("actions dry-run touched mongo collections: %v", collections)
	}

	epoch := time.UnixMilli(0).UTC()
	cancelCases := []struct {
		label         string
		channel       string
		event         string
		mode          string
		authorization string
		settings      bson.M
		raidSession   string
		cancelledAt   time.Time
	}{
		{label: "legacy protection cancellation", channel: "defense-act-prot-ñ😀", event: "evt-prot-😀", mode: "protection", authorization: "automatic", settings: nil, cancelledAt: epoch},
		{label: "disabled channel cancellation", channel: "defense-act-disabled", event: "evt-disabled", mode: "attack", authorization: "automatic", settings: bson.M{"enabled": false}, cancelledAt: epoch},
		{label: "disabled attack mode cancellation", channel: "defense-act-attack-off", event: "evt-attack-off", mode: "attack", authorization: "automatic", settings: bson.M{"enabled": true, "attackModeEnabled": false}, cancelledAt: epoch},
		{label: "manual reset fence cancellation", channel: "defense-act-reset-ñ", event: "evt-reset-ñ", mode: "attack", authorization: "automatic", settings: nil, cancelledAt: time.Now().UTC().Add(time.Hour)},
		{label: "raid follower mismatch cancellation", channel: "defense-act-raid-ñ", event: "evt-raid-ñ", mode: "attack", authorization: "automatic", settings: nil, raidSession: "defense-raid-session-ñ", cancelledAt: epoch},
	}

	for _, tc := range cancelCases {
		now := time.Now().UTC()
		if err := defenseSeedActionControl(ctx, s, tc.channel, tc.cancelledAt, now); err != nil {
			return fmt.Errorf("%s: seed control: %w", tc.label, err)
		}
		if tc.settings != nil {
			settings := bson.M{"channelID": tc.channel}
			for key, value := range tc.settings {
				settings[key] = value
			}
			if _, err := s.DB.Collection("follow_defense_settings").InsertOne(ctx, settings); err != nil {
				return fmt.Errorf("%s: seed settings: %w", tc.label, err)
			}
		}
		id, err := defenseSeedAction(ctx, s, tc.channel, tc.event, "ban", tc.mode, tc.authorization, tc.raidSession, now.Add(-5*time.Second), now.Add(-10*time.Second), now.Add(time.Hour), now)
		if err != nil {
			return fmt.Errorf("%s: seed action: %w", tc.label, err)
		}
		if _, err := defenseRunOK(ctx, s, nil, tc.label); err != nil {
			return err
		}
		doc, err := defenseActionStatus(ctx, s, id)
		if err != nil {
			return err
		}
		if doc["status"] != "cancelled" {
			return fmt.Errorf("%s: status = %v, want cancelled", tc.label, doc["status"])
		}
		if doc["completedAt"] == nil {
			return fmt.Errorf("%s: completedAt is nil", tc.label)
		}
		if doc["lastMessage"] != "Cancelled or expired before execution" {
			return fmt.Errorf("%s: lastMessage = %v", tc.label, doc["lastMessage"])
		}
		if attempts, ok := defenseNumber(doc["attempts"]); !ok || attempts != 1 {
			return fmt.Errorf("%s: attempts = %#v, want 1", tc.label, doc["attempts"])
		}
		if doc["followerID"] != "defense-user-"+tc.event {
			return fmt.Errorf("%s: action record lost identity: %#v", tc.label, doc["followerID"])
		}
		executor, found, err := defenseFindOne(ctx, s.DB.Collection("follow_defense_controls"), bson.M{"_id": "@executor"})
		if err != nil || !found {
			return fmt.Errorf("%s: executor control lookup found=%v err=%v", tc.label, found, err)
		}
		if executor["leaseToken"] != "" {
			return fmt.Errorf("%s: executor lease not released: %#v", tc.label, executor["leaseToken"])
		}
		if locked, ok := defenseTime(executor["lockedUntil"]); !ok || !locked.Equal(epoch) {
			return fmt.Errorf("%s: executor lockedUntil = %#v, want epoch", tc.label, executor["lockedUntil"])
		}
		nextAllowed, ok := defenseTime(executor["nextAllowedAt"])
		if !ok || !nextAllowed.Equal(epoch) {
			return fmt.Errorf("%s: cancellation reserved executor capacity: %#v", tc.label, executor["nextAllowedAt"])
		}
	}

	// Expired jobs are expired before claim and never execute.
	now := time.Now().UTC()
	expiredChannel := "defense-act-expired-ñ"
	if err := defenseSeedActionControl(ctx, s, expiredChannel, epoch, now); err != nil {
		return err
	}
	expiredID, err := defenseSeedAction(ctx, s, expiredChannel, "evt-expired-😀", "ban", "attack", "automatic", "", now.Add(-2*time.Minute), now.Add(-2*time.Minute), now.Add(-time.Second), now)
	if err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, nil, "expired action pass"); err != nil {
		return err
	}
	expiredDoc, err := defenseActionStatus(ctx, s, expiredID)
	if err != nil {
		return err
	}
	if expiredDoc["status"] != "expired" {
		return fmt.Errorf("expired action status = %v, want expired", expiredDoc["status"])
	}
	if expiredDoc["lastMessage"] != "Moderation deadline elapsed" {
		return fmt.Errorf("expired action lastMessage = %v", expiredDoc["lastMessage"])
	}
	if expiredDoc["completedAt"] == nil {
		return fmt.Errorf("expired action completedAt is nil")
	}
	if attempts, _ := defenseNumber(expiredDoc["attempts"]); attempts != 0 {
		return fmt.Errorf("expired action attempts = %v, want 0 (never claimed)", expiredDoc["attempts"])
	}
	expiredControl, found, err := defenseFindOne(ctx, s.DB.Collection("follow_defense_controls"), bson.M{"_id": expiredChannel})
	if err != nil || !found {
		return fmt.Errorf("expired control lookup found=%v err=%v", found, err)
	}
	if served, ok := defenseTime(expiredControl["lastServedAt"]); !ok || served.Before(now.Add(-time.Minute)) {
		return fmt.Errorf("expired channel was not served with the idle delay: %#v", expiredControl["lastServedAt"])
	}
	if nextAllowed, ok := defenseTime(expiredControl["nextAllowedAt"]); !ok || nextAllowed.Before(now.Add(3*time.Second)) {
		return fmt.Errorf("idle served channel nextAllowedAt = %#v, want about +5s", expiredControl["nextAllowedAt"])
	}

	// Missing bot credential produces a provider-declared 403 without any
	// network call: outcome stays pending with durable failure and pacing, and
	// reconciliation copies lastStatus/lastMessage to tracked attack-log rows.
	execChannel := "defense-act-exec-ñ😀"
	if err := defenseSeedActionControl(ctx, s, execChannel, epoch, now); err != nil {
		return err
	}
	execEvent := "evt-exec-😀"
	execID, err := defenseSeedAction(ctx, s, execChannel, execEvent, "ban", "attack", "automatic", "", now.Add(-2*time.Second), now.Add(-5*time.Second), now.Add(time.Hour), now)
	if err != nil {
		return err
	}
	if _, err := s.DB.Collection("follow_attack_logs").InsertOne(ctx, bson.M{
		"_id":             bson.NewObjectID(),
		"targetChannelID": execChannel,
		"modeTriggered":   "attack",
		"triggeredBy":     "threshold",
		"totalFollows":    int64(1),
		"velocity":        0.5,
		"durationSeconds": int64(2),
		"isRaid":          false,
		"trackedFollows": bson.A{bson.M{
			"followerID":    "defense-user-" + execEvent,
			"followerLogin": "viewer-ñ",
			"followerName":  "Espectador 😀",
			"followedAt":    now.Add(-5 * time.Second).UTC(),
			"eventID":       execEvent,
			"banned":        false,
		}},
		"isHateRaid": false,
		"createdAt":  now.UTC(),
		"updatedAt":  now.UTC(),
	}); err != nil {
		return fmt.Errorf("seed attack log: %w", err)
	}
	execStart := time.Now().UTC()
	if _, err := defenseRunOK(ctx, s, nil, "credential failure action run"); err != nil {
		return err
	}
	execEnd := time.Now().UTC()
	execDoc, err := defenseActionStatus(ctx, s, execID)
	if err != nil {
		return err
	}
	const wantMessage = "Bot's account does not have the permissions required"
	if execDoc["status"] != "pending" {
		return fmt.Errorf("credential failure status = %v, want pending", execDoc["status"])
	}
	if failures, _ := defenseNumber(execDoc["failures"]); failures != 1 {
		return fmt.Errorf("credential failure failures = %v, want 1", execDoc["failures"])
	}
	if lastStatus, _ := defenseNumber(execDoc["lastStatus"]); lastStatus != 403 {
		return fmt.Errorf("credential failure lastStatus = %v, want 403", execDoc["lastStatus"])
	}
	if execDoc["lastMessage"] != wantMessage {
		return fmt.Errorf("credential failure lastMessage = %v, want %q", execDoc["lastMessage"], wantMessage)
	}
	if execDoc["completedAt"] != nil {
		return fmt.Errorf("pending failure completedAt = %#v, want nil", execDoc["completedAt"])
	}
	if execDoc["leaseToken"] != "" || execDoc["auditPending"] != false {
		return fmt.Errorf("failure durable fields lease=%#v auditPending=%#v", execDoc["leaseToken"], execDoc["auditPending"])
	}
	if nextAttempt, ok := defenseTime(execDoc["nextAttemptAt"]); !ok || nextAttempt.Before(execStart.Add(55*time.Second)) || nextAttempt.After(execEnd.Add(65*time.Second)) {
		return fmt.Errorf("failure nextAttemptAt = %#v, want about +60s", execDoc["nextAttemptAt"])
	}
	if locked, ok := defenseTime(execDoc["lockedUntil"]); !ok || !locked.Equal(epoch) {
		return fmt.Errorf("failure lockedUntil = %#v, want epoch", execDoc["lockedUntil"])
	}
	if attempts, _ := defenseNumber(execDoc["attempts"]); attempts != 1 {
		return fmt.Errorf("failure attempts = %v, want 1", execDoc["attempts"])
	}

	attackLog, found, err := defenseFindOne(ctx, s.DB.Collection("follow_attack_logs"), bson.M{"targetChannelID": execChannel})
	if err != nil || !found {
		return fmt.Errorf("attack log lookup found=%v err=%v", found, err)
	}
	tracked := defenseArray(attackLog["trackedFollows"])
	if len(tracked) != 1 {
		return fmt.Errorf("attack log trackedFollows = %#v", attackLog["trackedFollows"])
	}
	entry := defenseMap(tracked[0])
	if entry == nil {
		return fmt.Errorf("tracked follow type = %T", tracked[0])
	}
	if entry["eventID"] != execEvent || entry["banned"] != false {
		return fmt.Errorf("tracked follow = %#v", entry)
	}
	if status, _ := defenseNumber(entry["banStatus"]); status != 403 {
		return fmt.Errorf("tracked follow banStatus = %#v, want 403", entry["banStatus"])
	}
	if entry["banMessage"] != wantMessage {
		return fmt.Errorf("tracked follow banMessage = %#v", entry["banMessage"])
	}

	executor, found, err := defenseFindOne(ctx, s.DB.Collection("follow_defense_controls"), bson.M{"_id": "@executor"})
	if err != nil || !found {
		return fmt.Errorf("executor after failure found=%v err=%v", found, err)
	}
	if executor["leaseToken"] != "" {
		return fmt.Errorf("executor lease retained after failure: %#v", executor["leaseToken"])
	}
	if locked, ok := defenseTime(executor["lockedUntil"]); !ok || !locked.Equal(epoch) {
		return fmt.Errorf("executor lockedUntil after failure = %#v", executor["lockedUntil"])
	}
	if nextAllowed, ok := defenseTime(executor["nextAllowedAt"]); !ok || !nextAllowed.After(epoch) {
		return fmt.Errorf("global pacing was not persisted after failure: %#v", executor["nextAllowedAt"])
	}
	channelControl, found, err := defenseFindOne(ctx, s.DB.Collection("follow_defense_controls"), bson.M{"_id": execChannel})
	if err != nil || !found {
		return fmt.Errorf("exec channel control found=%v err=%v", found, err)
	}
	if nextAllowed, ok := defenseTime(channelControl["nextAllowedAt"]); !ok || nextAllowed.Before(execStart.Add(55*time.Second)) || nextAllowed.After(execEnd.Add(65*time.Second)) {
		return fmt.Errorf("channel pacing after 403 = %#v, want about +60s", channelControl["nextAllowedAt"])
	}

	// Duplicate pass does not claim or repeat the pending failed action.
	beforeRetry, err := defenseActionStatus(ctx, s, execID)
	if err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, nil, "duplicate failure pass"); err != nil {
		return err
	}
	afterRetry, err := defenseActionStatus(ctx, s, execID)
	if err != nil {
		return err
	}
	if attempts, _ := defenseNumber(afterRetry["attempts"]); attempts != 1 {
		return fmt.Errorf("duplicate pass incremented attempts to %v", afterRetry["attempts"])
	}
	if afterRetry["lastMessage"] != beforeRetry["lastMessage"] {
		return fmt.Errorf("duplicate pass changed lastMessage")
	}
	if nextBefore, ok := defenseTime(beforeRetry["nextAttemptAt"]); !ok {
		return fmt.Errorf("before retry nextAttemptAt missing")
	} else if nextAfter, ok := defenseTime(afterRetry["nextAttemptAt"]); !ok || !nextAfter.Equal(nextBefore) {
		return fmt.Errorf("duplicate pass changed nextAttemptAt: %v -> %v", beforeRetry["nextAttemptAt"], afterRetry["nextAttemptAt"])
	}

	// No success path exists without Twitch loopback override: ensure no action
	// was wrongly marked succeeded and no growth moderation receipt was written.
	succeededCount, err := s.DB.Collection("follow_defense_actions").CountDocuments(ctx, bson.M{"status": "succeeded"})
	if err != nil {
		return err
	}
	if succeededCount != 0 {
		return fmt.Errorf("unexpected succeeded actions without Twitch transport: %d", succeededCount)
	}
	return nil
}
