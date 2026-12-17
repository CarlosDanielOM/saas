package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("raid-sessions", activityCheckRaidSessions) }

func activitySeedFollowDefenseState(ctx context.Context, s *lab.Suite, ch, mode, raidSessionID, raidRequestID string, expiresAt time.Time) error {
	nowMS := time.Now().UTC().UnixMilli()
	raw, err := json.Marshal(map[string]any{
		"mode":                 mode,
		"channelID":            ch,
		"channelLogin":         "fixture",
		"channelName":          "Fixture",
		"modeStartedAt":        nowMS - 5000,
		"burstStartedAt":       nowMS - 5000,
		"expiresAt":            expiresAt.UTC().UnixMilli(),
		"triggeredBy":          "manual",
		"lastTransitionReason": "fixture",
		"lastUpdatedAt":        nowMS,
		"raidSessionID":        raidSessionID,
		"raidRequestID":        raidRequestID,
	})
	if err != nil {
		return err
	}
	return s.Redis.Set(ctx, fmt.Sprintf("twitch:%s:follow-defense:state", ch), string(raw), 10*time.Minute).Err()
}

func activityRaidSessionDoc(id, ch string, startedAt time.Time, retentionHours int, extra bson.M) bson.M {
	exp := startedAt.Add(time.Duration(retentionHours) * time.Hour)
	doc := bson.M{
		"_id":             id,
		"channelID":       ch,
		"eventID":         "ev-" + id,
		"raiderID":        "raider-1",
		"raiderLogin":     "raider1",
		"raiderName":      "Raider1",
		"viewers":         100,
		"startedAt":       startedAt,
		"endedAt":         nil,
		"captureUntil":    startedAt.Add(5 * time.Minute),
		"retentionHours":  retentionHours,
		"expiresAt":       exp,
		"purgeAt":         exp.Add(time.Hour),
		"backfillUntil":   startedAt.Add(5 * time.Minute),
		"backfillCursor":  "",
		"backfillDone":    true,
		"manualRequestID": "",
	}
	for k, v := range extra {
		doc[k] = v
	}
	return doc
}

func activityRaidRequestDoc(id, ch, sessionID string, requestedAt, expiresAt time.Time, extra bson.M) bson.M {
	doc := bson.M{
		"_id":           id,
		"channelID":     ch,
		"sessionID":     sessionID,
		"actorID":       ch,
		"userID":        "",
		"origin":        "history",
		"includeFuture": false,
		"requestedAt":   requestedAt,
		"expiresAt":     expiresAt,
		"purgeAt":       requestedAt.Add(7 * 24 * time.Hour),
		"status":        "pending",
		"lockedUntil":   time.Unix(0, 0).UTC(),
		"leaseToken":    "",
		"nextAttemptAt": time.Unix(0, 0).UTC(),
	}
	for k, v := range extra {
		doc[k] = v
	}
	return doc
}

func activityCheckRaidSessions(ctx context.Context, s *lab.Suite) error {
	sessions := s.DB.Collection("raid_sessions")
	followers := s.DB.Collection("raid_followers")
	requests := s.DB.Collection("raid_moderation_requests")
	events := s.DB.Collection("domain_events")
	settings := s.DB.Collection("follow_defense_settings")
	actions := s.DB.Collection("follow_defense_actions")
	controls := s.DB.Collection("follow_defense_controls")

	// 1. Empty stores pass exits 0 cleanly.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("empty pass: %w", err)
	}

	// 2. Retention extension (72h/73h), follower purgeAt $max, ineligible sessions untouched, idempotency.
	now := time.Now().UTC().Truncate(time.Millisecond)
	ch := "99040401"
	widenStart := now.Add(-10 * time.Hour)
	widenCapture := now.Add(-5 * time.Hour)
	bigPurge := widenStart.Add(100 * time.Hour)
	if _, err := sessions.InsertMany(ctx, []any{
		activityRaidSessionDoc("rs-widen", ch, widenStart, 24, bson.M{"captureUntil": widenCapture}),
		activityRaidSessionDoc("rs-expired", ch, now.Add(-30*time.Hour), 24, bson.M{"expiresAt": now.Add(-time.Second), "purgeAt": now.Add(time.Hour)}),
		activityRaidSessionDoc("rs-too-old", ch, now.Add(-73*time.Hour), 24, bson.M{"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(2 * time.Hour)}),
	}); err != nil {
		return err
	}
	if _, err := followers.InsertMany(ctx, []any{
		bson.M{"_id": "rf-small", "channelID": ch, "sessionID": "rs-widen", "eventID": "e-s", "userID": "u1", "followedAt": widenStart.Add(time.Minute), "recordedAt": widenStart.Add(time.Minute), "queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{}, "purgeAt": widenStart.Add(25 * time.Hour)},
		bson.M{"_id": "rf-big", "channelID": ch, "sessionID": "rs-widen", "eventID": "e-b", "userID": "u2", "followedAt": widenStart.Add(2 * time.Minute), "recordedAt": widenStart.Add(2 * time.Minute), "queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{}, "purgeAt": bigPurge},
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("retention pass 1: %w", err)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("retention idempotent pass 2: %w", err)
	}
	wDoc, err := activityFindRaw(ctx, sessions, bson.M{"_id": "rs-widen"})
	if err != nil {
		return err
	}
	if rh, err := activityMustInt64(wDoc, "rs-widen", "retentionHours"); err != nil || rh != 72 {
		return fmt.Errorf("rs-widen retentionHours: got %d want 72 (err=%v)", rh, err)
	}
	wantExp := widenStart.Add(72 * time.Hour)
	wantPurge := widenStart.Add(73 * time.Hour)
	if expGot, err := activityMustDateTime(wDoc, "rs-widen", "expiresAt"); err != nil || !expGot.Equal(wantExp) {
		return fmt.Errorf("rs-widen expiresAt: got %v want %v (err=%v)", expGot, wantExp, err)
	}
	if pGot, err := activityMustDateTime(wDoc, "rs-widen", "purgeAt"); err != nil || !pGot.Equal(wantPurge) {
		return fmt.Errorf("rs-widen purgeAt: got %v want %v (err=%v)", pGot, wantPurge, err)
	}
	if cGot, err := activityMustDateTime(wDoc, "rs-widen", "captureUntil"); err != nil || !cGot.Equal(widenCapture) {
		return fmt.Errorf("rs-widen captureUntil altered: got %v want %v (err=%v)", cGot, widenCapture, err)
	}
	if fSmall, err := activityFindRaw(ctx, followers, bson.M{"_id": "rf-small"}); err != nil {
		return err
	} else if p, err := activityMustDateTime(fSmall, "rf-small", "purgeAt"); err != nil || !p.Equal(wantPurge) {
		return fmt.Errorf("rf-small purgeAt: got %v want %v (err=%v)", p, wantPurge, err)
	}
	if fBig, err := activityFindRaw(ctx, followers, bson.M{"_id": "rf-big"}); err != nil {
		return err
	} else if p, err := activityMustDateTime(fBig, "rf-big", "purgeAt"); err != nil || !p.Equal(bigPurge) {
		return fmt.Errorf("rf-big purgeAt shrunk ($max violated): got %v want %v (err=%v)", p, bigPurge, err)
	}
	for _, untouched := range []string{"rs-expired", "rs-too-old"} {
		doc, err := activityFindRaw(ctx, sessions, bson.M{"_id": untouched})
		if err != nil {
			return err
		}
		if rh, err := activityMustInt64(doc, untouched, "retentionHours"); err != nil || rh != 24 {
			return fmt.Errorf("%s must not be widened: got retentionHours=%d err=%v", untouched, rh, err)
		}
	}

	// 3. Journal backfill with cursor pagination (205 -> 200 then 5), multibyte UTF-8,
	// late raid B split, live Valkey attack re-activation, and replay idempotency.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	startA := now.Add(-20 * time.Minute)
	startB := now.Add(-8 * time.Minute)
	backfillEnd := now.Add(-5 * time.Minute)
	if _, err := sessions.InsertMany(ctx, []any{
		activityRaidSessionDoc("raid-sess-A", ch, startA, 72, bson.M{
			"endedAt": startB, "captureUntil": startA.Add(5 * time.Minute),
			"backfillUntil": backfillEnd, "backfillCursor": "", "backfillDone": false,
		}),
		activityRaidSessionDoc("raid-sess-B", ch, startB, 72, bson.M{
			"endedAt": nil, "captureUntil": startB.Add(5 * time.Minute),
			"backfillUntil": backfillEnd, "backfillCursor": "", "backfillDone": true,
		}),
	}); err != nil {
		return err
	}
	if err := activitySeedFollowDefenseState(ctx, s, ch, "attack", "raid-sess-B", "req-live-B", now.Add(10*time.Minute)); err != nil {
		return err
	}
	if _, err := requests.InsertOne(ctx, activityRaidRequestDoc("req-live-B", ch, "raid-sess-B", startB.Add(time.Second), now.Add(time.Hour), bson.M{
		"status": "completed", "includeFuture": true, "nextAttemptAt": now.Add(time.Hour),
	})); err != nil {
		return err
	}

	var evDocs []any
	for i := 0; i < 205; i++ {
		oid, err := bson.ObjectIDFromHex(fmt.Sprintf("%024x", i+1))
		if err != nil {
			return err
		}
		occ := startA.Add(time.Duration(i+1) * time.Second)
		payloadEv := bson.M{
			"user_id":    fmt.Sprintf("bf-u-%03d", i),
			"user_login": fmt.Sprintf("user_%03d", i),
			"user_name":  fmt.Sprintf("User_%03d", i),
		}
		if i == 0 {
			payloadEv["user_login"] = "nino_cafe"
			payloadEv["user_name"] = "Niño_日本語🎮"
		}
		if i == 10 {
			// Missing user_id must be skipped without aborting backfill.
			payloadEv = bson.M{"user_login": "no_id"}
		}
		if i >= 200 && i <= 202 {
			occ = startA.Add(6*time.Minute + time.Duration(i-200)*10*time.Second)
		}
		if i == 203 {
			// Falls after sessA.endedAt, inside sessB.
			occ = startB.Add(30 * time.Second)
		}
		if i == 204 {
			occ = startA.Add(7 * time.Minute)
		}
		key := fmt.Sprintf("bf-ev-%03d", i)
		evDocs = append(evDocs, bson.M{
			"_id": oid, "eventKey": key, "source": "twitch-eventsub", "sourceEventId": key,
			"type": "channel.follow.received", "topic": "channel", "schemaVersion": 1,
			"channelID": ch, "occurredAt": occ, "journaledAt": occ, "expiresAt": now.Add(24 * time.Hour),
			"payload": bson.M{"event": payloadEv}, "metadata": bson.M{},
		})
	}
	// Out-of-range events must not be backfilled.
	for _, out := range []struct {
		key string
		at  time.Time
	}{{"bf-before", startA.Add(-time.Second)}, {"bf-after", backfillEnd.Add(time.Second)}} {
		evDocs = append(evDocs, bson.M{
			"_id": bson.NewObjectID(), "eventKey": out.key, "source": "twitch-eventsub", "sourceEventId": out.key,
			"type": "channel.follow.received", "topic": "channel", "schemaVersion": 1,
			"channelID": ch, "occurredAt": out.at, "journaledAt": out.at, "expiresAt": now.Add(24 * time.Hour),
			"payload": bson.M{"event": bson.M{"user_id": out.key}}, "metadata": bson.M{},
		})
	}
	if _, err := events.InsertMany(ctx, evDocs); err != nil {
		return err
	}

	// Pass 1: processes 200 events, keeps backfillDone=false, advances backfillCursor to 200th ObjectID.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("backfill pass 1: %w", err)
	}
	sADoc, err := activityFindRaw(ctx, sessions, bson.M{"_id": "raid-sess-A"})
	if err != nil {
		return err
	}
	if done, err := activityMustBool(sADoc, "sessA pass 1", "backfillDone"); err != nil || done {
		return fmt.Errorf("sessA backfillDone pass 1: got %v want false (err=%v)", done, err)
	}
	wantCursor1 := fmt.Sprintf("%024x", 200)
	if cur, err := activityMustString(sADoc, "sessA pass 1", "backfillCursor"); err != nil || cur != wantCursor1 {
		return fmt.Errorf("sessA backfillCursor pass 1: got %q want %q (err=%v)", cur, wantCursor1, err)
	}
	if n, err := followers.CountDocuments(ctx, bson.M{"sessionID": "raid-sess-A"}); err != nil || n != 199 {
		return fmt.Errorf("sessA followers pass 1: got %d want 199 (err=%v)", n, err)
	}
	if capUntil, err := activityMustDateTime(sADoc, "sessA pass 1", "captureUntil"); err != nil || capUntil.Before(startA.Add(200*time.Second+5*time.Minute)) {
		return fmt.Errorf("sessA captureUntil not extended: got %v (err=%v)", capUntil, err)
	}

	// Pass 2: finishes remaining 5 events, sets backfillDone=true, attributes event 203 to sessB and reactivates req-live-B.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("backfill pass 2: %w", err)
	}
	sADoc, err = activityFindRaw(ctx, sessions, bson.M{"_id": "raid-sess-A"})
	if err != nil {
		return err
	}
	if done, err := activityMustBool(sADoc, "sessA pass 2", "backfillDone"); err != nil || !done {
		return fmt.Errorf("sessA backfillDone pass 2: got %v want true (err=%v)", done, err)
	}
	if n, err := followers.CountDocuments(ctx, bson.M{"sessionID": "raid-sess-A"}); err != nil || n != 203 {
		return fmt.Errorf("sessA followers pass 2: got %d want 203 (err=%v)", n, err)
	}
	if n, err := followers.CountDocuments(ctx, bson.M{"sessionID": "raid-sess-B"}); err != nil || n != 1 {
		return fmt.Errorf("sessB followers pass 2: got %d want 1 (err=%v)", n, err)
	}
	// Verify deterministic SHA-256 follower _id, multibyte name, and 73h purgeAt.
	f0ID := activitySHA256JSON(ch, "bf-ev-000")
	f0, err := activityFindRaw(ctx, followers, bson.M{"_id": f0ID})
	if err != nil {
		return fmt.Errorf("follower 0 lookup (%s): %w", f0ID, err)
	}
	if nm, err := activityMustString(f0, "follower 0", "name"); err != nil || nm != "Niño_日本語🎮" {
		return fmt.Errorf("follower 0 multibyte name: got %q err=%v", nm, err)
	}
	if p, err := activityMustDateTime(f0, "follower 0", "purgeAt"); err != nil || !p.Equal(startA.Add(73*time.Hour)) {
		return fmt.Errorf("follower 0 purgeAt: got %v want %v (err=%v)", p, startA.Add(73*time.Hour), err)
	}
	f203ID := activitySHA256JSON(ch, "bf-ev-203")
	f203, err := activityFindRaw(ctx, followers, bson.M{"_id": f203ID})
	if err != nil {
		return fmt.Errorf("follower 203 lookup: %w", err)
	}
	if sid, err := activityMustString(f203, "follower 203", "sessionID"); err != nil || sid != "raid-sess-B" {
		return fmt.Errorf("follower 203 must be attributed to raid-sess-B: got %q err=%v", sid, err)
	}
	if eligArr, err := activityMustArray(f203, "follower 203", "eligibleRequestIDs"); err != nil || len(eligArr) != 1 || eligArr[0].Type != bson.TypeString || eligArr[0].StringValue() != "req-live-B" {
		return fmt.Errorf("follower 203 eligibleRequestIDs: got len=%d err=%v", len(eligArr), err)
	}
	if reqB, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-live-B"}); err != nil {
		return err
	} else if st, err := activityMustString(reqB, "req-live-B", "status"); err != nil || st != "active" {
		return fmt.Errorf("req-live-B should reactivate from completed to active: got %q err=%v", st, err)
	}

	// Replay backfill from empty cursor must remain idempotent.
	if _, err := sessions.UpdateOne(ctx, bson.M{"_id": "raid-sess-A"}, bson.M{"$set": bson.M{"backfillDone": false, "backfillCursor": ""}}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if n, err := followers.CountDocuments(ctx, bson.M{}); err != nil || n != 204 {
		return fmt.Errorf("backfill replay created duplicate followers: got %d want 204 (err=%v)", n, err)
	}

	// 4a. Moderation request expiry + stuck authorizing recovery + fresh authorizing preserved.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	chMod := "99040402"
	if _, err := sessions.InsertOne(ctx, activityRaidSessionDoc("sess-mod", chMod, now.Add(-5*time.Minute), 72, nil)); err != nil {
		return err
	}
	if _, err := followers.InsertOne(ctx, bson.M{
		"_id": "rf-mod-1", "channelID": chMod, "sessionID": "sess-mod", "eventID": "ev-mod-1",
		"userID": "u-mod-1", "login": "umod1", "name": "UMod1",
		"followedAt": now.Add(-4 * time.Minute), "recordedAt": now.Add(-30 * time.Second),
		"queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{}, "purgeAt": now.Add(72 * time.Hour),
	}); err != nil {
		return err
	}
	if err := activitySeedFollowDefenseState(ctx, s, chMod, "attack", "sess-mod", "req-stuck-ok", now.Add(10*time.Minute)); err != nil {
		return err
	}
	if _, err := requests.InsertMany(ctx, []any{
		activityRaidRequestDoc("req-expired", chMod, "sess-mod", now.Add(-2*time.Hour), now.Add(-time.Second), bson.M{"status": "pending"}),
		activityRaidRequestDoc("req-fresh-auth", chMod, "sess-mod", now.Add(-2*time.Second), now.Add(time.Hour), bson.M{"status": "authorizing"}),
		activityRaidRequestDoc("req-stuck-ok", chMod, "sess-mod", now.Add(-15*time.Second), now.Add(time.Hour), bson.M{"status": "authorizing", "includeFuture": true}),
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("authorizing recovery ok pass: %w", err)
	}
	if r, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-expired"}); err != nil {
		return err
	} else if st, _ := activityMustString(r, "req-expired", "status"); st != "expired" {
		return fmt.Errorf("overdue request status: got %q want expired", st)
	}
	if r, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-fresh-auth"}); err != nil {
		return err
	} else if st, _ := activityMustString(r, "req-fresh-auth", "status"); st != "authorizing" {
		return fmt.Errorf("fresh authorizing (<10s) must stay authorizing: got %q", st)
	}
	if r, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-stuck-ok"}); err != nil {
		return err
	} else if st, _ := activityMustString(r, "req-stuck-ok", "status"); st != "active" {
		return fmt.Errorf("recovered authorizing with live attack state should be active: got %q", st)
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-stuck-ok"}); err != nil || n != 1 {
		return fmt.Errorf("recovered authorizing actions: got %d want 1 (err=%v)", n, err)
	}

	// Stuck authorizing WITHOUT live Valkey attack state -> cancelled with 0 actions.
	if err := s.Redis.Del(ctx, fmt.Sprintf("twitch:%s:follow-defense:state", chMod)).Err(); err != nil {
		return err
	}
	if _, err := requests.InsertOne(ctx, activityRaidRequestDoc("req-stuck-dead", chMod, "sess-mod", now.Add(-15*time.Second), now.Add(time.Hour), bson.M{"status": "authorizing"})); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("authorizing recovery dead pass: %w", err)
	}
	if r, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-stuck-dead"}); err != nil {
		return err
	} else if st, _ := activityMustString(r, "req-stuck-dead", "status"); st != "cancelled" {
		return fmt.Errorf("stuck authorizing without live state must cancel: got %q", st)
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-stuck-dead"}); err != nil || n != 0 {
		return fmt.Errorf("cancelled authorizing must enqueue 0 actions: got %d err=%v", n, err)
	}

	// 4b. Cancellation fences: cancelledThrough, settings.enabled=false, settings.attackModeEnabled=false.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	c1, c2, c3 := "99040411", "99040412", "99040413"
	if _, err := controls.InsertOne(ctx, bson.M{"_id": c1, "cancelledThrough": now}); err != nil {
		return err
	}
	if _, err := settings.InsertMany(ctx, []any{
		bson.M{"channelID": c2, "enabled": false, "attackModeEnabled": true},
		bson.M{"channelID": c3, "enabled": true, "attackModeEnabled": false},
	}); err != nil {
		return err
	}
	for i, chID := range []string{c1, c2, c3} {
		reqID := fmt.Sprintf("req-cancel-%d", i)
		if _, err := followers.InsertOne(ctx, bson.M{
			"_id": fmt.Sprintf("rf-c-%d", i), "channelID": chID, "sessionID": "s-c", "eventID": fmt.Sprintf("ev-c-%d", i),
			"userID": "u1", "followedAt": now.Add(-time.Minute), "recordedAt": now.Add(-time.Minute),
			"queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{}, "purgeAt": now.Add(72 * time.Hour),
		}); err != nil {
			return err
		}
		if _, err := requests.InsertOne(ctx, activityRaidRequestDoc(reqID, chID, "s-c", now.Add(-5*time.Second), now.Add(time.Hour), nil)); err != nil {
			return err
		}
	}
	for i := 0; i < 3; i++ {
		if err := s.Once(ctx); err != nil {
			return fmt.Errorf("cancel fence pass %d: %w", i+1, err)
		}
	}
	for i := 0; i < 3; i++ {
		reqID := fmt.Sprintf("req-cancel-%d", i)
		if r, err := activityFindRaw(ctx, requests, bson.M{"_id": reqID}); err != nil {
			return err
		} else if st, _ := activityMustString(r, reqID, "status"); st != "cancelled" {
			return fmt.Errorf("%s expected cancelled, got %q", reqID, st)
		}
	}
	if n, err := actions.CountDocuments(ctx, bson.M{}); err != nil || n != 0 {
		return fmt.Errorf("cancelled requests must enqueue 0 actions: got %d err=%v", n, err)
	}

	// 4c. Historical vs userID-scoped vs live includeFuture admission, exact follow_defense_actions & controls, replay idempotency.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	chScope := "99040420"
	reqAt := now.Add(-10 * time.Second)
	reqExp := now.Add(time.Hour)
	if _, err := followers.InsertMany(ctx, []any{
		bson.M{"_id": "rf-1", "channelID": chScope, "sessionID": "sess-scope", "eventID": "ev-u1", "userID": "u1", "followedAt": reqAt.Add(-20 * time.Second), "recordedAt": reqAt.Add(-5 * time.Second), "queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{}, "purgeAt": now.Add(72 * time.Hour)},
		bson.M{"_id": "rf-2", "channelID": chScope, "sessionID": "sess-scope", "eventID": "ev-u2", "userID": "u2", "followedAt": reqAt.Add(-15 * time.Second), "recordedAt": reqAt.Add(-4 * time.Second), "queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{}, "purgeAt": now.Add(72 * time.Hour)},
		bson.M{"_id": "rf-3", "channelID": chScope, "sessionID": "sess-scope", "eventID": "ev-u3", "userID": "u3", "followedAt": reqAt.Add(1 * time.Second), "recordedAt": reqAt.Add(2 * time.Second), "queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{"req-live"}, "purgeAt": now.Add(72 * time.Hour)},
		bson.M{"_id": "rf-4", "channelID": chScope, "sessionID": "sess-scope", "eventID": "ev-u4", "userID": "u4", "followedAt": reqAt.Add(2 * time.Second), "recordedAt": reqAt.Add(3 * time.Second), "queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{}, "purgeAt": now.Add(72 * time.Hour)},
	}); err != nil {
		return err
	}
	if _, err := requests.InsertOne(ctx, activityRaidRequestDoc("req-hist", chScope, "sess-scope", reqAt, reqExp, nil)); err != nil {
		return err
	}
	beforeAdm := time.Now().UTC()
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("historical admission pass: %w", err)
	}
	afterAdm := time.Now().UTC()
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-hist"}); err != nil || n != 2 {
		return fmt.Errorf("historical request actions: got %d want 2 (err=%v)", n, err)
	}
	act1ID := activitySHA256JSON(chScope, "req-hist:u1", "ban")
	act1, err := activityFindRaw(ctx, actions, bson.M{"_id": act1ID})
	if err != nil {
		return fmt.Errorf("follow_defense_actions lookup (%s): %w", act1ID, err)
	}
	for field, want := range map[string]string{
		"channelID": chScope, "eventID": "ev-u1", "kind": "ban", "mode": "attack",
		"authorization": "manual", "followerID": "u1", "raidSessionID": "sess-scope",
		"raidFollowerID": "rf-1", "raidRequestID": "req-hist",
		"reason": "DimaBot confirmed raid session moderation", "status": "pending",
	} {
		if got, err := activityMustString(act1, "action u1", field); err != nil || got != want {
			return fmt.Errorf("action u1.%s: got %q want %q (err=%v)", field, got, want, err)
		}
	}
	if authAt, err := activityMustDateTime(act1, "action u1", "authorizedAt"); err != nil || !authAt.Equal(reqAt) {
		return fmt.Errorf("action u1 authorizedAt: got %v want %v (err=%v)", authAt, reqAt, err)
	}
	if expAt, err := activityMustDateTime(act1, "action u1", "expiresAt"); err != nil || !expAt.Equal(reqExp) {
		return fmt.Errorf("action u1 expiresAt: got %v want %v (err=%v)", expAt, reqExp, err)
	}
	if purgeAt, err := activityMustDateTime(act1, "action u1", "purgeAt"); err != nil {
		return err
	} else if err := activityAssertTimeRange(purgeAt, beforeAdm.Add(7*24*time.Hour-time.Minute), afterAdm.Add(7*24*time.Hour+time.Minute), "action u1 purgeAt"); err != nil {
		return err
	}
	if ctrl, err := activityFindRaw(ctx, controls, bson.M{"_id": chScope}); err != nil {
		return fmt.Errorf("follow_defense_controls missing for %s: %w", chScope, err)
	} else if pu, err := activityMustDateTime(ctrl, "controls", "pendingUntil"); err != nil || !pu.Equal(reqExp) {
		return fmt.Errorf("controls pendingUntil: got %v want %v (err=%v)", pu, reqExp, err)
	}
	if rHist, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-hist"}); err != nil {
		return err
	} else {
		if st, _ := activityMustString(rHist, "req-hist", "status"); st != "completed" {
			return fmt.Errorf("req-hist status: got %q want completed", st)
		}
		if lu, err := activityMustDateTime(rHist, "req-hist", "lockedUntil"); err != nil || lu.UnixMilli() != 0 {
			return fmt.Errorf("req-hist lockedUntil not released: got %v err=%v", lu, err)
		}
		if lt, err := activityMustString(rHist, "req-hist", "leaseToken"); err != nil || lt != "" {
			return fmt.Errorf("req-hist leaseToken not cleared: got %q err=%v", lt, err)
		}
	}

	// Replay & crash-mid-admission idempotency on req-hist: even if rf-1's queuedRequestIDs
	// was lost before marking, action upsert dedup must prevent duplicate bans.
	if _, err := followers.UpdateOne(ctx, bson.M{"_id": "rf-1"}, bson.M{"$pull": bson.M{"queuedRequestIDs": "req-hist"}}); err != nil {
		return err
	}
	if _, err := requests.UpdateOne(ctx, bson.M{"_id": "req-hist"}, bson.M{"$set": bson.M{"status": "pending", "nextAttemptAt": time.Unix(0, 0).UTC()}}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-hist"}); err != nil || n != 2 {
		return fmt.Errorf("replayed historical request duplicated actions: got %d want 2 (err=%v)", n, err)
	}
	if f1Doc, err := activityFindRaw(ctx, followers, bson.M{"_id": "rf-1"}); err != nil {
		return err
	} else if qArr, err := activityMustArray(f1Doc, "rf-1 replay", "queuedRequestIDs"); err != nil || len(qArr) != 1 || qArr[0].Type != bson.TypeString || qArr[0].StringValue() != "req-hist" {
		return fmt.Errorf("rf-1 queuedRequestIDs after replay: len=%d err=%v", len(qArr), err)
	}

	// Individual userID-scoped request admits only u2.
	if _, err := requests.InsertOne(ctx, activityRaidRequestDoc("req-one", chScope, "sess-scope", reqAt, reqExp, bson.M{"userID": "u2"})); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-one"}); err != nil || n != 1 {
		return fmt.Errorf("individual request actions: got %d want 1 (err=%v)", n, err)
	}
	if _, err := activityFindRaw(ctx, actions, bson.M{"_id": activitySHA256JSON(chScope, "req-one:u2", "ban")}); err != nil {
		return fmt.Errorf("individual request action for u2 missing: %w", err)
	}

	// Live includeFuture request with active Valkey attack state admits u1, u2, u3 (not u4) and stays active.
	if err := activitySeedFollowDefenseState(ctx, s, chScope, "attack", "sess-scope", "req-live", now.Add(10*time.Minute)); err != nil {
		return err
	}
	if _, err := requests.InsertOne(ctx, activityRaidRequestDoc("req-live", chScope, "sess-scope", reqAt, reqExp, bson.M{"includeFuture": true})); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-live"}); err != nil || n != 3 {
		return fmt.Errorf("live includeFuture actions (u1+u2+u3, not u4): got %d want 3 (err=%v)", n, err)
	}
	if rLive, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-live"}); err != nil {
		return err
	} else if st, _ := activityMustString(rLive, "req-live", "status"); st != "active" {
		return fmt.Errorf("live includeFuture request must stay active while Valkey attack is live: got %q", st)
	}
	// Once Valkey attack ends, next pass completes req-live with 0 duplicates.
	if err := s.Redis.Del(ctx, fmt.Sprintf("twitch:%s:follow-defense:state", chScope)).Err(); err != nil {
		return err
	}
	if _, err := requests.UpdateOne(ctx, bson.M{"_id": "req-live"}, bson.M{"$set": bson.M{"nextAttemptAt": time.Unix(0, 0).UTC()}}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if rLive, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-live"}); err != nil {
		return err
	} else if st, _ := activityMustString(rLive, "req-live", "status"); st != "completed" {
		return fmt.Errorf("req-live after attack end should be completed: got %q", st)
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-live"}); err != nil || n != 3 {
		return fmt.Errorf("req-live completion duplicated actions: got %d want 3 (err=%v)", n, err)
	}

	// 4d. Bounded 200-follower batch cap (205 -> 200 then 5) + leased request skipped.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	chBatch := "99040430"
	batchFollowers := make([]any, 205)
	for i := 0; i < 205; i++ {
		batchFollowers[i] = bson.M{
			"_id": fmt.Sprintf("rf-b-%03d", i), "channelID": chBatch, "sessionID": "sess-batch",
			"eventID": fmt.Sprintf("ev-b-%03d", i), "userID": fmt.Sprintf("ub-%03d", i),
			"followedAt": now.Add(-time.Minute + time.Duration(i)*time.Millisecond),
			"recordedAt": now.Add(-time.Minute), "queuedRequestIDs": bson.A{}, "eligibleRequestIDs": bson.A{},
			"purgeAt": now.Add(72 * time.Hour),
		}
	}
	if _, err := followers.InsertMany(ctx, batchFollowers); err != nil {
		return err
	}
	if _, err := requests.InsertMany(ctx, []any{
		activityRaidRequestDoc("req-batch", chBatch, "sess-batch", now.Add(-5*time.Second), now.Add(time.Hour), nil),
		activityRaidRequestDoc("req-leased", chBatch, "sess-batch", now.Add(-5*time.Second), now.Add(time.Hour), bson.M{
			"lockedUntil": now.Add(time.Minute), "leaseToken": "held-req-token",
		}),
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("200-follower batch pass 1: %w", err)
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-batch"}); err != nil || n != 200 {
		return fmt.Errorf("200-follower batch pass 1 actions: got %d want 200 (err=%v)", n, err)
	}
	if rb, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-batch"}); err != nil {
		return err
	} else if st, _ := activityMustString(rb, "req-batch pass 1", "status"); st != "active" {
		return fmt.Errorf("req-batch pass 1 status: got %q want active", st)
	}
	if rl, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-leased"}); err != nil {
		return err
	} else if tok, _ := activityMustString(rl, "req-leased", "leaseToken"); tok != "held-req-token" {
		return fmt.Errorf("held request lease overwritten: got %q", tok)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("200-follower batch pass 2: %w", err)
	}
	if n, err := actions.CountDocuments(ctx, bson.M{"raidRequestID": "req-batch"}); err != nil || n != 205 {
		return fmt.Errorf("200-follower batch pass 2 actions: got %d want 205 (err=%v)", n, err)
	}
	if rb, err := activityFindRaw(ctx, requests, bson.M{"_id": "req-batch"}); err != nil {
		return err
	} else if st, _ := activityMustString(rb, "req-batch pass 2", "status"); st != "completed" {
		return fmt.Errorf("req-batch pass 2 status: got %q want completed", st)
	}

	for _, col := range []string{"raid_sessions", "raid_followers", "raid_moderation_requests", "follow_defense_actions"} {
		if err := activityCheckTTLIndexes(ctx, s.DB, col, "purgeAt"); err != nil {
			return err
		}
	}
	return nil
}
