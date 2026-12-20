package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("dashboard-activity", activityCheckDashboard) }

func activitySeedEmoteCache(ctx context.Context, s *lab.Suite, channelID string, emotes []map[string]string, checkedAt *time.Time, retryAtMS int64) error {
	var checked any
	if checkedAt != nil {
		checked = activityISO(*checkedAt)
	}
	payload, err := json.Marshal(map[string]any{
		"emotes":    emotes,
		"checkedAt": checked,
		"retryAt":   retryAtMS,
	})
	if err != nil {
		return err
	}
	return s.Redis.Set(ctx, fmt.Sprintf("twitch:%s:emote-catalog:v1", channelID), string(payload), 10*time.Minute).Err()
}

func activityCheckDashboard(ctx context.Context, s *lab.Suite) error {
	activities := s.DB.Collection("stream_activities")
	states := s.DB.Collection("stream_activity_states")
	dailies := s.DB.Collection("dashboard_activity_dailies")
	summaries := s.DB.Collection("dashboard_activity_summaries")
	insights := s.DB.Collection("dashboard_insights")
	sessions := s.DB.Collection("streamsessions")
	snapshots := s.DB.Collection("streamviewersnapshots")

	// 1. Empty pass via real --once binary.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("empty pass: %w", err)
	}
	st, err := activityFindRaw(ctx, states, bson.M{"_id": "dashboard-daily-v1"})
	if err != nil {
		return fmt.Errorf("empty pass dashboard-daily-v1 lookup: %w", err)
	}
	if seq, err := activityMustInt64(st, "empty dashboard state", "seq"); err != nil || seq != 0 {
		return fmt.Errorf("empty dashboard state seq: got %d err=%v", seq, err)
	}
	if lu, err := activityMustDateTime(st, "empty dashboard state", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("empty dashboard state leaseUntil: got %v err=%v", lu, err)
	}

	// 2. Real --once pass covering daily projection, cached summary refresh, and insights refresh.
	now := time.Now().UTC().Truncate(time.Millisecond)
	at := activitySafeTodayTime(now)
	dayStart := activityDayStart(at)
	expA := now.Add(24 * time.Hour)
	expMax := now.Add(48 * time.Hour)
	chA, chB := "99020201", "99020202"
	sessA := bson.NewObjectID()

	if err := activitySeedEmoteCache(ctx, s, chA, []map[string]string{{"id": "owner_1", "name": "MyCafé🔥"}}, &now, now.Add(time.Hour).UnixMilli()); err != nil {
		return err
	}
	if err := activitySeedEmoteCache(ctx, s, chB, []map[string]string{}, &now, now.Add(time.Hour).UnixMilli()); err != nil {
		return err
	}

	longASCII := strings.Repeat("a", 120)
	longMulti := strings.Repeat("漢", 120)
	longEmoteASCII := strings.Repeat("e", 80)
	longEmoteMulti := strings.Repeat("é", 80)

	legacyMsg := activityStreamDoc("d2", chA, sessA, at.Add(1*time.Millisecond), 1, "message", expA, bson.M{
		"processed": true,
		"emotes": bson.A{
			bson.M{"key": "twitch:owner_1", "label": "MyCafé🔥", "count": 3},
			bson.M{"key": "bttv:untracked", "label": "Nope", "count": 99},
			bson.M{"key": "twitch:bad space", "label": "Bad", "count": 5},
			bson.M{"key": "twitch:25", "label": "Kappa", "count": 0},
		},
	})
	delete(legacyMsg, "dashboardProcessed") // Legacy records lack the null marker.

	if _, err := activities.InsertMany(ctx, []any{
		activityStreamDoc("d1", chA, sessA, at, 0, "command", expA, bson.M{
			"key": "café_cmd", "label": "!café🎮", "actor": "SECRET_ACTOR", "actorLabel": "PRIVATE_PERSON", "processed": true,
		}),
		legacyMsg,
		activityStreamDoc("d3", chA, sessA, at.Add(2*time.Millisecond), 2, "message", expMax, bson.M{
			"processed": false, // dashboard-activity must never mutate processed.
			"emotes": bson.A{
				bson.M{"key": "twitch:owner_1", "label": "MyCafé🔥", "count": 2},
				bson.M{"key": "twitch:global_1", "label": "MyCafé🔥", "count": 10},
			},
		}),
		activityStreamDoc("d4", chA, sessA, at.Add(3*time.Millisecond), 3, "command", expA, bson.M{
			"key": longASCII, "label": longASCII, "processed": true,
		}),
		activityStreamDoc("d5", chA, sessA, at.Add(4*time.Millisecond), 4, "command", expA, bson.M{
			"key": longMulti, "label": longMulti, "processed": true,
		}),
		activityStreamDoc("d6", chA, sessA, at.Add(5*time.Millisecond), 5, "message", expA, bson.M{
			"processed": true,
			"emotes": bson.A{
				bson.M{"key": "twitch:long_ascii", "label": longEmoteASCII, "count": 1},
				bson.M{"key": "twitch:long_multi", "label": longEmoteMulti, "count": 1},
			},
		}),
		activityStreamDoc("d-follow", chA, sessA, at.Add(6*time.Millisecond), 6, "follow", expA, bson.M{"processed": true}),
		activityStreamDoc("d-expired", chA, sessA, at.Add(7*time.Millisecond), 7, "command", now.Add(-time.Second), bson.M{"key": "expired", "processed": true}),
		activityStreamDoc("d-future", chA, sessA, now.Add(time.Hour), 8, "command", expMax, bson.M{"key": "future", "processed": true}),
		activityStreamDoc("d-other", chB, bson.NewObjectID(), at.Add(9*time.Millisecond), 9, "command", expA, bson.M{
			"key": "private_other", "label": "!private_other", "processed": true,
		}),
	}); err != nil {
		return fmt.Errorf("seed dashboard activities: %w", err)
	}

	// Also seed a minimal completed session + insight doc so the real binary exercises insights too.
	insStart := now.Add(-3 * time.Hour)
	insEnd := now.Add(-1 * time.Hour)
	insSessID := bson.NewObjectID()
	if _, err := sessions.InsertOne(ctx, bson.M{
		"_id": insSessID, "channelID": chA, "stream_id": "dash-once-sess",
		"started_at": insStart, "ended_at": insEnd, "status": "offline", "follows": 4,
	}); err != nil {
		return err
	}
	if _, err := snapshots.InsertMany(ctx, []any{
		bson.M{"channelID": chA, "session_id": insSessID, "stream_id": "dash-once-sess", "captured_at": insStart, "viewers": 25, "game_name": "Chess"},
		bson.M{"channelID": chA, "session_id": insSessID, "stream_id": "dash-once-sess", "captured_at": insStart.Add(5 * time.Minute), "viewers": 25, "game_name": "Chess"},
	}); err != nil {
		return err
	}
	if _, err := insights.InsertOne(ctx, bson.M{
		"_id": chA, "nextRefreshAt": time.Unix(0, 0).UTC(), "leaseUntil": time.Unix(0, 0).UTC(), "expiresAt": expA,
	}); err != nil {
		return err
	}

	beforeOnce := time.Now().UTC()
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("dashboard binary pass 1: %w", err)
	}
	// Second pass ensures both chA and chB summaries refresh if chB was picked first.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("dashboard binary pass 2: %w", err)
	}
	afterOnce := time.Now().UTC()

	// Verify dashboardProcessed flags and untouched processed flag.
	if n, err := activities.CountDocuments(ctx, bson.M{"dashboardProcessed": true}); err != nil || n != 7 {
		return fmt.Errorf("dashboardProcessed count: got %d want 7 (err=%v)", n, err)
	}
	d3Row, err := activityFindRaw(ctx, activities, bson.M{"_id": "d3"})
	if err != nil {
		return err
	}
	if proc, err := activityMustBool(d3Row, "d3", "processed"); err != nil || proc {
		return fmt.Errorf("dashboard-activity mutated processed on d3: got %v err=%v", proc, err)
	}
	for _, untouched := range []string{"d-follow", "d-expired", "d-future"} {
		row, err := activityFindRaw(ctx, activities, bson.M{"_id": untouched})
		if err != nil {
			return err
		}
		if err := activityMustNull(row, untouched, "dashboardProcessed"); err != nil {
			return err
		}
	}

	// Verify exact deterministic daily docs, BSON types, $max expiresAt, truncation & privacy.
	covID := activitySHA256JSON(chA, activityISO(dayStart), "coverage", "")
	covDoc, err := activityFindRaw(ctx, dailies, bson.M{"_id": covID})
	if err != nil {
		return fmt.Errorf("daily coverage lookup (%s): %w", covID, err)
	}
	if c, err := activityMustInt64(covDoc, "daily coverage", "count"); err != nil || c != 6 {
		return fmt.Errorf("daily coverage count: got %d want 6 (err=%v)", c, err)
	}
	if d, err := activityMustDateTime(covDoc, "daily coverage", "day"); err != nil || !d.Equal(dayStart) {
		return fmt.Errorf("daily coverage day: got %v want %v (err=%v)", d, dayStart, err)
	}
	if expGot, err := activityMustDateTime(covDoc, "daily coverage", "expiresAt"); err != nil || !expGot.Equal(expMax) {
		return fmt.Errorf("daily coverage expiresAt: got %v want %v (err=%v)", expGot, expMax, err)
	}

	ownEmoteID := activitySHA256JSON(chA, activityISO(dayStart), "emote", "twitch:owner_1")
	ownEmoteDoc, err := activityFindRaw(ctx, dailies, bson.M{"_id": ownEmoteID})
	if err != nil {
		return fmt.Errorf("daily twitch:owner_1 lookup: %w", err)
	}
	if c, err := activityMustInt64(ownEmoteDoc, "daily owner_1", "count"); err != nil || c != 5 {
		return fmt.Errorf("daily owner_1 count: got %d want 5 (err=%v)", c, err)
	}

	// Verify ASCII exact truncation (100 / 64) and safe native UTF-8 multibyte truncation.
	asciiCmdID := activitySHA256JSON(chA, activityISO(dayStart), "command", longASCII[:100])
	asciiCmdDoc, err := activityFindRaw(ctx, dailies, bson.M{"_id": asciiCmdID})
	if err != nil {
		return fmt.Errorf("daily truncated ASCII command lookup: %w", err)
	}
	if lbl, err := activityMustString(asciiCmdDoc, "ascii cmd", "label"); err != nil || len(lbl) != 100 || lbl != longASCII[:100] {
		return fmt.Errorf("ascii cmd label len=%d err=%v", len(lbl), err)
	}

	asciiEmoteID := activitySHA256JSON(chA, activityISO(dayStart), "emote", "twitch:long_ascii")
	asciiEmoteDoc, err := activityFindRaw(ctx, dailies, bson.M{"_id": asciiEmoteID})
	if err != nil {
		return fmt.Errorf("daily truncated ASCII emote lookup: %w", err)
	}
	if lbl, err := activityMustString(asciiEmoteDoc, "ascii emote", "label"); err != nil || len(lbl) != 64 || lbl != longEmoteASCII[:64] {
		return fmt.Errorf("ascii emote label len=%d err=%v", len(lbl), err)
	}

	multiEmoteID := activitySHA256JSON(chA, activityISO(dayStart), "emote", "twitch:long_multi")
	multiEmoteDoc, err := activityFindRaw(ctx, dailies, bson.M{"_id": multiEmoteID})
	if err != nil {
		return fmt.Errorf("daily multibyte emote lookup: %w", err)
	}
	if lbl, err := activityMustString(multiEmoteDoc, "multibyte emote", "label"); err != nil {
		return err
	} else if err := activityAssertValidTruncatedUTF8(lbl, longEmoteMulti, 64, "multibyte emote label"); err != nil {
		return err
	}

	allDailies, err := activityFindAllRaw(ctx, dailies, bson.M{"channelID": chA}, nil)
	if err != nil {
		return err
	}
	foundMultiCmd := false
	for _, row := range allDailies {
		rawStr := string(row)
		for _, forbidden := range []string{"SECRET_ACTOR", "PRIVATE_PERSON", "bttv", "bad space", "private_other"} {
			if strings.Contains(rawStr, forbidden) {
				return fmt.Errorf("daily doc leaked forbidden token %q", forbidden)
			}
		}
		k, _ := activityMustString(row, "daily", "key")
		if strings.HasPrefix(k, "漢") {
			foundMultiCmd = true
			if err := activityAssertValidTruncatedUTF8(k, longMulti, 100, "multibyte cmd key"); err != nil {
				return err
			}
		}
	}
	if !foundMultiCmd {
		return fmt.Errorf("missing truncated multibyte command daily doc")
	}

	// Verify cached summary A from real --once binary.
	sumA, err := activityFindRaw(ctx, summaries, bson.M{"_id": chA})
	if err != nil {
		return fmt.Errorf("summary A lookup: %w", err)
	}
	if errFlag, err := activityMustBool(sumA, "summary A", "error"); err != nil || errFlag {
		return fmt.Errorf("summary A error: got %v err=%v", errFlag, err)
	}
	if lu, err := activityMustDateTime(sumA, "summary A", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("summary A leaseUntil: got %v err=%v", lu, err)
	}
	if nra, err := activityMustDateTime(sumA, "summary A", "nextRefreshAt"); err != nil {
		return err
	} else if err := activityAssertTimeRange(nra, beforeOnce.Add(45*time.Second), afterOnce.Add(75*time.Second), "summary A nextRefreshAt"); err != nil {
		return err
	}
	if strings.Contains(string(sumA), "SECRET_ACTOR") || strings.Contains(string(sumA), "PRIVATE_PERSON") || strings.Contains(string(sumA), "private_other") {
		return fmt.Errorf("summary A leaked private or cross-tenant data")
	}
	p7, err := activityMustDoc(sumA, "summary A", "payload", "7")
	if err != nil {
		return err
	}
	if cr, err := activityMustInt64(p7, "summary A p7", "commandRuns"); err != nil || cr != 3 {
		return fmt.Errorf("summary A p7 commandRuns: got %d want 3 (err=%v)", cr, err)
	}
	if eu, err := activityMustInt64(p7, "summary A p7", "emoteUses"); err != nil || eu != 17 {
		return fmt.Errorf("summary A p7 emoteUses: got %d want 17 (err=%v)", eu, err)
	}
	if seu, err := activityMustInt64(p7, "summary A p7", "streamerEmoteUses"); err != nil || seu != 5 {
		return fmt.Errorf("summary A p7 streamerEmoteUses: got %d want 5 (err=%v)", seu, err)
	}
	if pend, err := activityMustBool(p7, "summary A p7", "pending"); err != nil || pend {
		return fmt.Errorf("summary A p7 pending: got %v want false (err=%v)", pend, err)
	}
	if catStatus, err := activityMustString(p7, "summary A p7", "emoteCatalog", "status"); err != nil || catStatus != "ready" {
		return fmt.Errorf("summary A p7 emoteCatalog.status: got %q want ready (err=%v)", catStatus, err)
	}
	if _, err := activityMustDateTime(p7, "summary A p7", "coverageStartedAt"); err != nil {
		return err
	}

	// Verify insights doc refreshed by real --once binary.
	insDoc, err := activityFindRaw(ctx, insights, bson.M{"_id": chA})
	if err != nil {
		return fmt.Errorf("insights A lookup: %w", err)
	}
	if s30, err := activityMustInt64(insDoc, "insights A", "payload", "30:include", "streams"); err != nil || s30 != 1 {
		return fmt.Errorf("insights A 30:include streams: got %d want 1 (err=%v)", s30, err)
	}
	if lu, err := activityMustDateTime(insDoc, "insights A", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("insights A leaseUntil: got %v err=%v", lu, err)
	}

	// 3. Replay idempotency & partial crash recovery on dashboard-daily-v1.
	if _, err := states.UpdateOne(ctx, bson.M{"_id": "dashboard-daily-v1"}, bson.M{
		"$set": bson.M{"active": bson.M{"seq": 1, "ids": bson.A{"d1", "d2"}}, "leaseUntil": time.Unix(0, 0).UTC()},
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("dashboard replay pass: %w", err)
	}
	cafeCmdID := activitySHA256JSON(chA, activityISO(dayStart), "command", "café_cmd")
	if doc, err := activityFindRaw(ctx, dailies, bson.M{"_id": cafeCmdID}); err != nil {
		return err
	} else if c, err := activityMustInt64(doc, "replay café_cmd", "count"); err != nil || c != 1 {
		return fmt.Errorf("replay double-counted café_cmd: got %d want 1 (err=%v)", c, err)
	}

	// Partial recovery: pre-advance café_cmd to lastSeq=2 while twitch:owner_1 stays at lastSeq=1.
	if _, err := activities.InsertMany(ctx, []any{
		activityStreamDoc("d-rec1", chA, sessA, at.Add(10*time.Millisecond), 10, "command", expA, bson.M{"key": "café_cmd", "label": "!café🎮", "processed": true}),
		activityStreamDoc("d-rec2", chA, sessA, at.Add(11*time.Millisecond), 11, "message", expA, bson.M{
			"processed": true, "emotes": bson.A{bson.M{"key": "twitch:owner_1", "label": "MyCafé🔥", "count": 4}},
		}),
	}); err != nil {
		return err
	}
	if _, err := dailies.UpdateOne(ctx, bson.M{"_id": cafeCmdID}, bson.M{"$inc": bson.M{"count": 1}, "$set": bson.M{"lastSeq": 2}}); err != nil {
		return err
	}
	if _, err := states.UpdateOne(ctx, bson.M{"_id": "dashboard-daily-v1"}, bson.M{
		"$set": bson.M{"seq": 2, "active": bson.M{"seq": 2, "ids": bson.A{"d-rec1", "d-rec2"}}, "leaseUntil": time.Unix(0, 0).UTC()},
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("dashboard partial recovery pass: %w", err)
	}
	if doc, err := activityFindRaw(ctx, dailies, bson.M{"_id": cafeCmdID}); err != nil {
		return err
	} else if c, err := activityMustInt64(doc, "partial café_cmd", "count"); err != nil || c != 2 {
		return fmt.Errorf("partial recovery double-counted café_cmd: got %d want 2 (err=%v)", c, err)
	}
	if doc, err := activityFindRaw(ctx, dailies, bson.M{"_id": ownEmoteID}); err != nil {
		return err
	} else if c, err := activityMustInt64(doc, "partial owner_1", "count"); err != nil || c != 9 {
		return fmt.Errorf("partial recovery owner_1 count: got %d want 9 (err=%v)", c, err)
	}

	// 4. Bounded 500-event batch cap + pending=true reporting + lease contention.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	if err := activitySeedEmoteCache(ctx, s, chA, []map[string]string{}, &now, now.Add(time.Hour).UnixMilli()); err != nil {
		return err
	}
	capDocs := make([]any, 505)
	for i := 0; i < 505; i++ {
		capDocs[i] = activityStreamDoc(
			fmt.Sprintf("dcap-%04d", i), chA, sessA, at.Add(time.Duration(i)*time.Millisecond),
			float64(i), "command", expA, bson.M{"key": "burst", "label": "!burst", "processed": true},
		)
	}
	if _, err := activities.InsertMany(ctx, capDocs); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("dashboard cap pass 1: %w", err)
	}
	if n, err := activities.CountDocuments(ctx, bson.M{"dashboardProcessed": true}); err != nil || n != 500 {
		return fmt.Errorf("dashboard cap pass 1 processed: got %d want 500 (err=%v)", n, err)
	}
	if sumCap, err := activityFindRaw(ctx, summaries, bson.M{"_id": chA}); err != nil {
		return err
	} else {
		if pend, err := activityMustBool(sumCap, "cap summary 1", "payload", "7", "pending"); err != nil || !pend {
			return fmt.Errorf("expected pending=true while 5 rows remain: got %v err=%v", pend, err)
		}
		if cr, err := activityMustInt64(sumCap, "cap summary 1", "payload", "7", "commandRuns"); err != nil || cr != 500 {
			return fmt.Errorf("cap summary 1 commandRuns: got %d want 500 (err=%v)", cr, err)
		}
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("dashboard cap pass 2: %w", err)
	}
	if n, err := activities.CountDocuments(ctx, bson.M{"dashboardProcessed": true}); err != nil || n != 505 {
		return fmt.Errorf("dashboard cap pass 2 processed: got %d want 505 (err=%v)", n, err)
	}
	if sumCap, err := activityFindRaw(ctx, summaries, bson.M{"_id": chA}); err != nil {
		return err
	} else if pend, err := activityMustBool(sumCap, "cap summary 2", "payload", "7", "pending"); err != nil || pend {
		return fmt.Errorf("expected pending=false after drain: got %v err=%v", pend, err)
	}

	// Held leases must not be stolen.
	heldUntil := time.Now().UTC().Add(time.Minute).Truncate(time.Millisecond)
	if _, err := activities.InsertOne(ctx, activityStreamDoc("d-held", chA, sessA, at, 0, "command", expA, bson.M{"key": "held"})); err != nil {
		return err
	}
	if _, err := states.UpdateOne(ctx, bson.M{"_id": "dashboard-daily-v1"}, bson.M{"$set": bson.M{"owner": "held-daily", "leaseUntil": heldUntil}}); err != nil {
		return err
	}
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": chA}, bson.M{"$set": bson.M{"owner": "held-sum", "leaseUntil": heldUntil, "nextRefreshAt": time.Unix(0, 0).UTC()}}); err != nil {
		return err
	}
	if _, err := insights.InsertOne(ctx, bson.M{"_id": chA, "owner": "held-ins", "leaseUntil": heldUntil, "nextRefreshAt": time.Unix(0, 0).UTC(), "expiresAt": expA}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("dashboard held-lease pass: %w", err)
	}
	if r, err := activityFindRaw(ctx, states, bson.M{"_id": "dashboard-daily-v1"}); err != nil {
		return err
	} else if own, _ := activityMustString(r, "held daily", "owner"); own != "held-daily" {
		return fmt.Errorf("held daily lease stolen by %q", own)
	}
	if r, err := activityFindRaw(ctx, summaries, bson.M{"_id": chA}); err != nil {
		return err
	} else if own, _ := activityMustString(r, "held summary", "owner"); own != "held-sum" {
		return fmt.Errorf("held summary lease stolen by %q", own)
	}
	if r, err := activityFindRaw(ctx, insights, bson.M{"_id": chA}); err != nil {
		return err
	} else if own, _ := activityMustString(r, "held insights", "owner"); own != "held-ins" {
		return fmt.Errorf("held insights lease stolen by %q", own)
	}

	// 5. Injected Twitch emote catalog, UTC boundaries, top-5 ranks & provider failure fallbacks.
	if err := activityCheckDashboardEmotesInjected(ctx, s); err != nil {
		return fmt.Errorf("injected emote catalog checks: %w", err)
	}

	// 6. Warm state, published timestamps, replay and competing leases.
	if err := activityCheckWarmDashboard(ctx, s); err != nil {
		return fmt.Errorf("warm dashboard: %w", err)
	}

	// 7. Injected dashboard insights calculations, gaps, raids, overlaps, sample guard & truncation.
	if err := activityCheckDashboardInsightsInjected(ctx, s); err != nil {
		return fmt.Errorf("injected insights checks: %w", err)
	}

	if err := activityCheckTTLIndexes(ctx, s.DB, "dashboard_activity_dailies", "expiresAt"); err != nil {
		return err
	}
	if err := activityCheckTTLIndexes(ctx, s.DB, "dashboard_insights", "expiresAt"); err != nil {
		return err
	}
	return nil
}

func activityCheckDashboardEmotesInjected(ctx context.Context, s *lab.Suite) error {
	if err := s.Reset(ctx); err != nil {
		return err
	}
	dailies := s.DB.Collection("dashboard_activity_dailies")
	summaries := s.DB.Collection("dashboard_activity_summaries")

	fixedNow := time.Now().UTC().Truncate(time.Second)
	clk := activityNewClock(fixedNow)
	clockOpt := func(e *core.Env) { e.Clock = clk }
	ch := "99020210"
	other := "99020211"
	day := activityDayStart(fixedNow)
	start7 := activityRangeStart(7, fixedNow)
	start30 := activityRangeStart(30, fixedNow)
	exp := fixedNow.Add(24 * time.Hour)
	dueAt := fixedNow.Add(-time.Second)

	var seed []any
	ownList := make([]map[string]string, 6)
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("own_%d", i)
		name := fmt.Sprintf("OwnEmote%d", i)
		ownList[i] = map[string]string{"id": id, "name": name}
		seed = append(seed,
			bson.M{"_id": fmt.Sprintf("own-%d", i), "channelID": ch, "day": day, "kind": "emote", "key": "twitch:" + id, "label": name, "count": i + 1, "firstAt": fixedNow, "expiresAt": exp},
			// Same label as owned emote, different ID -> must stay out of streamerEmotes!
			bson.M{"_id": fmt.Sprintf("glob-%d", i), "channelID": ch, "day": day, "kind": "emote", "key": fmt.Sprintf("twitch:global_%d", i), "label": name, "count": 1000, "firstAt": fixedNow, "expiresAt": exp},
		)
	}
	// Extra owned emote between 7d and 30d + exact UTC range boundaries + expired + other tenant.
	seed = append(seed,
		bson.M{"_id": "own-old", "channelID": ch, "day": start7.AddDate(0, 0, -1), "kind": "emote", "key": "twitch:own_0", "label": "OwnEmote0", "count": 10, "firstAt": start7.AddDate(0, 0, -1), "expiresAt": exp},
		bson.M{"_id": "cmd-a", "channelID": ch, "day": day, "kind": "command", "key": "cmd_a", "label": "!a", "count": 5, "firstAt": fixedNow, "expiresAt": exp},
		bson.M{"_id": "cmd-b", "channelID": ch, "day": day, "kind": "command", "key": "cmd_b", "label": "!b", "count": 5, "firstAt": fixedNow, "expiresAt": exp},
		bson.M{"_id": "cmd-c", "channelID": ch, "day": day, "kind": "command", "key": "cmd_c", "label": "!c", "count": 8, "firstAt": fixedNow, "expiresAt": exp},
		bson.M{"_id": "cmd-d", "channelID": ch, "day": day, "kind": "command", "key": "cmd_d", "label": "!d", "count": 4, "firstAt": fixedNow, "expiresAt": exp},
		bson.M{"_id": "cmd-e", "channelID": ch, "day": day, "kind": "command", "key": "cmd_e", "label": "!e", "count": 3, "firstAt": fixedNow, "expiresAt": exp},
		bson.M{"_id": "cmd-f", "channelID": ch, "day": start7, "kind": "command", "key": "cmd_f", "label": "!f", "count": 2, "firstAt": start7, "expiresAt": exp},
		bson.M{"_id": "cmd-30", "channelID": ch, "day": start30, "kind": "command", "key": "cmd_30", "label": "!30", "count": 1, "firstAt": start30, "expiresAt": exp},
		bson.M{"_id": "cmd-out30", "channelID": ch, "day": start30.AddDate(0, 0, -1), "kind": "command", "key": "cmd_out", "label": "!out", "count": 99, "firstAt": start30.AddDate(0, 0, -1), "expiresAt": exp},
		bson.M{"_id": "expired-emote", "channelID": ch, "day": day, "kind": "emote", "key": "twitch:own_0", "label": "OwnEmote0", "count": 9999, "firstAt": fixedNow, "expiresAt": fixedNow.Add(-time.Second)},
		bson.M{"_id": "other-tenant", "channelID": other, "day": day, "kind": "emote", "key": "twitch:own_0", "label": "OwnEmote0", "count": 9999, "firstAt": fixedNow, "expiresAt": exp},
	)
	if _, err := dailies.InsertMany(ctx, seed); err != nil {
		return err
	}
	if _, err := summaries.InsertOne(ctx, bson.M{
		"_id": ch, "dirtyAt": dueAt, "nextRefreshAt": dueAt, "leaseUntil": time.Unix(0, 0).UTC(),
	}); err != nil {
		return err
	}

	var mu sync.Mutex
	var oauthCalls, helixCalls int
	mode := "ok"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		curMode := mode
		mu.Unlock()
		switch {
		case r.Host == "id.twitch.tv" && r.URL.Path == "/oauth2/token":
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			_ = r.ParseForm()
			if r.Form.Get("client_id") != "fixture-cid" || r.Form.Get("client_secret") != "fixture-secret" || r.Form.Get("grant_type") != "client_credentials" {
				http.Error(w, "bad oauth params", http.StatusBadRequest)
				return
			}
			mu.Lock()
			oauthCalls++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture-app-token", "expires_in": 3600, "token_type": "bearer"})
		case r.Host == "api.twitch.tv" && r.URL.Path == "/helix/chat/emotes":
			if r.Header.Get("Client-Id") != "fixture-cid" || r.Header.Get("Authorization") != "Bearer fixture-app-token" {
				http.Error(w, "bad helix auth", http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("broadcaster_id") != ch {
				http.Error(w, "bad broadcaster", http.StatusBadRequest)
				return
			}
			mu.Lock()
			helixCalls++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch curMode {
			case "503":
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{}`))
			case "malformed":
				_, _ = w.Write([]byte(`{"data":[{"name":"missing-id"}]}`))
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"data": ownList})
			}
		default:
			http.Error(w, "unexpected endpoint "+r.Host+r.URL.Path, http.StatusNotFound)
		}
	})

	vars := map[string]string{"CLIENT_ID": "fixture-cid", "CLIENT_SECRET": "fixture-secret"}
	if err := s.Injected(ctx, vars, handler, clockOpt); err != nil {
		return fmt.Errorf("injected cache-miss pass: %w", err)
	}
	mu.Lock()
	oc, hc := oauthCalls, helixCalls
	mu.Unlock()
	if oc != 1 || hc != 1 {
		return fmt.Errorf("expected 1 oauth and 1 helix call, got oauth=%d helix=%d", oc, hc)
	}

	// Verify Redis app token and emote catalog key type + TTL.
	if tok, err := s.Redis.Get(ctx, "app:twitch:token").Result(); err != nil || tok != "fixture-app-token" {
		return fmt.Errorf("redis app:twitch:token: got %q err=%v", tok, err)
	}
	if ttl, err := s.Redis.TTL(ctx, "app:twitch:token").Result(); err != nil || ttl <= 0 || ttl > 3600*time.Second {
		return fmt.Errorf("redis app:twitch:token TTL: got %v err=%v", ttl, err)
	}
	catKey := fmt.Sprintf("twitch:%s:emote-catalog:v1", ch)
	if typ, err := s.Redis.Type(ctx, catKey).Result(); err != nil || typ != "string" {
		return fmt.Errorf("redis %s type: got %q err=%v", catKey, typ, err)
	}
	if ttl, err := s.Redis.TTL(ctx, catKey).Result(); err != nil || ttl < 80000*time.Second || ttl > 86400*time.Second {
		return fmt.Errorf("redis %s TTL: got %v want ~86400s (err=%v)", catKey, ttl, err)
	}

	// Assert summary rankings & ID-based ownership.
	sumDoc, err := activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	p7, err := activityMustDoc(sumDoc, "emote sum", "payload", "7")
	if err != nil {
		return err
	}
	p30, err := activityMustDoc(sumDoc, "emote sum", "payload", "30")
	if err != nil {
		return err
	}
	if seu7, err := activityMustInt64(p7, "p7", "streamerEmoteUses"); err != nil || seu7 != 21 {
		return fmt.Errorf("p7 streamerEmoteUses: got %d want 21 (err=%v)", seu7, err)
	}
	if eu7, err := activityMustInt64(p7, "p7", "emoteUses"); err != nil || eu7 != 6021 {
		return fmt.Errorf("p7 emoteUses: got %d want 6021 (err=%v)", eu7, err)
	}
	if seu30, err := activityMustInt64(p30, "p30", "streamerEmoteUses"); err != nil || seu30 != 31 {
		return fmt.Errorf("p30 streamerEmoteUses: got %d want 31 (err=%v)", seu30, err)
	}
	if cr7, err := activityMustInt64(p7, "p7", "commandRuns"); err != nil || cr7 != 27 {
		return fmt.Errorf("p7 commandRuns: got %d want 27 (err=%v)", cr7, err)
	}
	if cr30, err := activityMustInt64(p30, "p30", "commandRuns"); err != nil || cr30 != 28 {
		return fmt.Errorf("p30 commandRuns: got %d want 28 (err=%v)", cr30, err)
	}
	ownArr, err := activityMustArray(p7, "p7", "streamerEmotes")
	if err != nil || len(ownArr) != 5 {
		return fmt.Errorf("p7 streamerEmotes len: got %d want 5 (err=%v)", len(ownArr), err)
	}
	if firstOwn, err := activityMustString(ownArr[0].Document(), "own[0]", "key"); err != nil || firstOwn != "twitch:own_5" {
		return fmt.Errorf("p7 streamerEmotes[0].key: got %q want twitch:own_5 (err=%v)", firstOwn, err)
	}
	allArr, err := activityMustArray(p7, "p7", "emotes")
	if err != nil || len(allArr) != 5 {
		return fmt.Errorf("p7 emotes len: got %d want 5 (err=%v)", len(allArr), err)
	}
	for i, rv := range allArr {
		if k, err := activityMustString(rv.Document(), "emotes", "key"); err != nil || !strings.HasPrefix(k, "twitch:global_") {
			return fmt.Errorf("p7 emotes[%d].key: got %q want twitch:global_* (err=%v)", i, k, err)
		}
	}
	cmdArr, err := activityMustArray(p7, "p7", "commands")
	if err != nil || len(cmdArr) != 5 {
		return fmt.Errorf("p7 commands len: got %d want 5 (err=%v)", len(cmdArr), err)
	}
	wantCmdOrder := []string{"cmd_c", "cmd_a", "cmd_b", "cmd_d", "cmd_e"}
	for i, want := range wantCmdOrder {
		if k, err := activityMustString(cmdArr[i].Document(), "cmd", "key"); err != nil || k != want {
			return fmt.Errorf("p7 commands[%d].key: got %q want %q (err=%v)", i, k, want, err)
		}
	}

	// Cache hit must perform zero HTTP calls (nil handler rejects any HTTP).
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": ch}, bson.M{"$set": bson.M{"nextRefreshAt": dueAt, "dirtyAt": dueAt}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, nil, clockOpt); err != nil {
		return fmt.Errorf("cached catalog must not issue HTTP: %w", err)
	}

	// 503 outage with recent 2h-old cached catalog -> status="stale", streamerEmotes preserved.
	twoHoursAgo := fixedNow.Add(-2 * time.Hour)
	if err := activitySeedEmoteCache(ctx, s, ch, ownList, &twoHoursAgo, 0); err != nil {
		return err
	}
	mu.Lock()
	mode = "503"
	mu.Unlock()
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": ch}, bson.M{"$set": bson.M{"nextRefreshAt": dueAt, "dirtyAt": dueAt}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, handler, clockOpt); err != nil {
		return fmt.Errorf("stale fallback pass: %w", err)
	}
	sumDoc, err = activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if st, err := activityMustString(sumDoc, "stale summary", "payload", "7", "emoteCatalog", "status"); err != nil || st != "stale" {
		return fmt.Errorf("503 recent cache status: got %q want stale (err=%v)", st, err)
	}
	if seu, err := activityMustInt64(sumDoc, "stale summary", "payload", "7", "streamerEmoteUses"); err != nil || seu != 21 {
		return fmt.Errorf("503 recent cache streamerEmoteUses: got %d want 21 (err=%v)", seu, err)
	}

	// Malformed provider response with >24h-old cache -> status="unavailable", streamerEmotes=null, error=false.
	oldCheck := fixedNow.Add(-25 * time.Hour)
	if err := activitySeedEmoteCache(ctx, s, ch, ownList, &oldCheck, 0); err != nil {
		return err
	}
	mu.Lock()
	mode = "malformed"
	mu.Unlock()
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": ch}, bson.M{"$set": bson.M{"nextRefreshAt": dueAt, "dirtyAt": dueAt}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, handler, clockOpt); err != nil {
		return fmt.Errorf("unavailable fallback pass: %w", err)
	}
	sumDoc, err = activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if st, err := activityMustString(sumDoc, "unavailable summary", "payload", "7", "emoteCatalog", "status"); err != nil || st != "unavailable" {
		return fmt.Errorf("malformed old cache status: got %q want unavailable (err=%v)", st, err)
	}
	if err := activityMustNull(sumDoc, "unavailable summary", "payload", "7", "streamerEmotes"); err != nil {
		return err
	}
	if err := activityMustNull(sumDoc, "unavailable summary", "payload", "7", "streamerEmoteUses"); err != nil {
		return err
	}

	// Non-numeric channelID returns unavailable with zero HTTP calls.
	if _, err := summaries.InsertOne(ctx, bson.M{
		"_id": "non-numeric-ch", "dirtyAt": dueAt, "nextRefreshAt": dueAt, "leaseUntil": time.Unix(0, 0).UTC(),
	}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("non-numeric channel pass: %w", err)
	}
	nonNum, err := activityFindRaw(ctx, summaries, bson.M{"_id": "non-numeric-ch"})
	if err != nil {
		return err
	}
	if st, err := activityMustString(nonNum, "non-numeric summary", "payload", "7", "emoteCatalog", "status"); err != nil || st != "unavailable" {
		return fmt.Errorf("non-numeric channel status: got %q want unavailable (err=%v)", st, err)
	}
	return nil
}

func activityCheckDashboardInsightsInjected(ctx context.Context, s *lab.Suite) error {
	if err := s.Reset(ctx); err != nil {
		return err
	}
	insights := s.DB.Collection("dashboard_insights")
	sessions := s.DB.Collection("streamsessions")
	snapshots := s.DB.Collection("streamviewersnapshots")
	events := s.DB.Collection("domain_events")

	fixedNow := time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC) // Saturday
	clk := activityNewClock(fixedNow)
	clockOpt := func(e *core.Env) { e.Clock = clk }
	ch, other := "99020220", "99020221"
	exp := fixedNow.Add(24 * time.Hour)

	// Overnight Sunday 23:00Z -> Monday 01:00Z (2h).
	overStart := time.Date(2030, 6, 9, 23, 0, 0, 0, time.UTC)
	overEnd := overStart.Add(2 * time.Hour)
	overID := bson.NewObjectID()

	// Gap & empty game & overlong game session on Tuesday 10:00Z -> 12:00Z (2h).
	gapStart := time.Date(2030, 6, 11, 10, 0, 0, 0, time.UTC)
	gapEnd := gapStart.Add(2 * time.Hour)
	gapID := bson.NewObjectID()
	longGame := strings.Repeat("遊", 150)

	// Overlapping sessions on Wednesday 10:00Z -> 10:10Z.
	ovlStart := time.Date(2030, 6, 12, 10, 0, 0, 0, time.UTC)
	ovlEnd := ovlStart.Add(10 * time.Minute)
	ovl1, ovl2 := bson.NewObjectID(), bson.NewObjectID()

	if _, err := sessions.InsertMany(ctx, []any{
		bson.M{"_id": overID, "channelID": ch, "stream_id": "over", "started_at": overStart, "ended_at": overEnd, "status": "offline", "follows": 8},
		bson.M{"_id": gapID, "channelID": ch, "stream_id": "gap", "started_at": gapStart, "ended_at": gapEnd, "status": "offline", "follows": 2},
		bson.M{"_id": ovl1, "channelID": ch, "stream_id": "ovl1", "started_at": ovlStart, "ended_at": ovlEnd, "status": "offline", "follows": 0},
		bson.M{"_id": ovl2, "channelID": ch, "stream_id": "ovl2", "started_at": ovlStart, "ended_at": ovlEnd, "status": "offline", "follows": 0},
		// Ignored: live, orphaned, other channel, out-of-window.
		bson.M{"_id": bson.NewObjectID(), "channelID": ch, "stream_id": "live", "started_at": gapStart, "ended_at": nil, "status": "live", "follows": 999},
		bson.M{"_id": bson.NewObjectID(), "channelID": ch, "stream_id": "orphan", "started_at": gapStart, "ended_at": gapEnd, "status": "orphaned", "follows": 999},
		bson.M{"_id": bson.NewObjectID(), "channelID": other, "stream_id": "other", "started_at": gapStart, "ended_at": gapEnd, "status": "offline", "follows": 999},
		bson.M{"_id": bson.NewObjectID(), "channelID": ch, "stream_id": "too-old", "started_at": activityRangeStart(30, fixedNow).Add(-time.Second), "ended_at": activityRangeStart(30, fixedNow).Add(time.Hour), "status": "offline", "follows": 999},
	}); err != nil {
		return err
	}

	multiGame := "Pokémon Escarlata — 配信 🎮"
	var snapDocs []any
	for m := 0; m < 120; m += 5 {
		g, v := "Game A", 20
		if m >= 60 {
			g, v = multiGame, 40
		}
		snapDocs = append(snapDocs, bson.M{
			"channelID": ch, "session_id": overID, "stream_id": "over",
			"captured_at": overStart.Add(time.Duration(m) * time.Minute), "viewers": v, "game_name": g,
		})
	}
	snapDocs = append(snapDocs,
		bson.M{"channelID": ch, "session_id": gapID, "stream_id": "gap", "captured_at": gapStart.Add(5 * time.Minute), "viewers": 10, "game_name": ""},
		bson.M{"channelID": ch, "session_id": gapID, "stream_id": "gap", "captured_at": gapStart.Add(10 * time.Minute), "viewers": 10, "game_name": longGame},
		bson.M{"channelID": ch, "session_id": gapID, "stream_id": "gap", "captured_at": gapStart.Add(15 * time.Minute), "viewers": 50, "game_name": "GapSkipped"},
		bson.M{"channelID": ch, "session_id": gapID, "stream_id": "gap", "captured_at": gapStart.Add(115 * time.Minute), "viewers": 60, "game_name": "Tail5m"},
		bson.M{"channelID": ch, "session_id": ovl1, "stream_id": "ovl1", "captured_at": ovlStart, "viewers": 10, "game_name": "OverlapGame"},
		bson.M{"channelID": ch, "session_id": ovl1, "stream_id": "ovl1", "captured_at": ovlStart.Add(5 * time.Minute), "viewers": 10, "game_name": "OverlapGame"},
		bson.M{"channelID": ch, "session_id": ovl2, "stream_id": "ovl2", "captured_at": ovlStart, "viewers": 10, "game_name": "OverlapGame"},
		bson.M{"channelID": ch, "session_id": ovl2, "stream_id": "ovl2", "captured_at": ovlStart.Add(5 * time.Minute), "viewers": 10, "game_name": "OverlapGame"},
	)
	if _, err := snapshots.InsertMany(ctx, snapDocs); err != nil {
		return err
	}

	ev := func(key, typ string, occ, e time.Time) bson.M {
		return bson.M{
			"eventKey": key, "source": "twitch-eventsub", "sourceEventId": key, "type": typ, "topic": "channel",
			"schemaVersion": 1, "channelID": ch, "occurredAt": occ, "journaledAt": occ, "expiresAt": e,
			"payload": bson.M{"SECRET_PERSON": "do-not-expose"}, "metadata": bson.M{},
		}
	}
	if _, err := events.InsertMany(ctx, []any{
		// Raid at exact overStart -> excludes overID; raid at exact gapEnd -> does NOT exclude gapID.
		ev("raid-over", "channel.raid.received", overStart, exp),
		ev("raid-gap-end", "channel.raid.received", gapEnd, exp),
		// Follows: one in Game A, one at exact switch to multiGame, one at overEnd (excluded), one in overlap (excluded), one expired (excluded).
		ev("f-a", "channel.follow.received", overStart.Add(time.Hour-time.Millisecond), exp),
		ev("f-b", "channel.follow.received", overStart.Add(time.Hour), exp),
		ev("f-end", "channel.follow.received", overEnd, exp),
		ev("f-ovl", "channel.follow.received", ovlStart.Add(time.Second), exp),
		ev("f-exp", "channel.follow.received", overStart.Add(time.Minute), fixedNow.Add(-time.Second)),
	}); err != nil {
		return err
	}
	if _, err := insights.InsertMany(ctx, []any{
		bson.M{"_id": ch, "nextRefreshAt": fixedNow, "leaseUntil": time.Unix(0, 0).UTC(), "expiresAt": exp},
		bson.M{"_id": "99020299", "nextRefreshAt": fixedNow, "leaseUntil": time.Unix(0, 0).UTC(), "expiresAt": fixedNow.Add(-time.Second)},
	}); err != nil {
		return err
	}

	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("insights complex pass: %w", err)
	}

	// Expired insight doc must not be refreshed.
	expIns, err := activityFindRaw(ctx, insights, bson.M{"_id": "99020299"})
	if err != nil {
		return err
	}
	if err := activityMustAbsent(expIns, "expired insight", "payload"); err != nil {
		return err
	}

	insDoc, err := activityFindRaw(ctx, insights, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if strings.Contains(string(insDoc), "SECRET_PERSON") {
		return fmt.Errorf("insights leaked domain event payload")
	}
	for _, variant := range []string{"7:include", "7:exclude", "30:include", "30:exclude"} {
		if _, err := activityMustDoc(insDoc, "insights", "payload", variant); err != nil {
			return err
		}
	}

	inc30, err := activityMustDoc(insDoc, "insights", "payload", "30:include")
	if err != nil {
		return err
	}
	exc30, err := activityMustDoc(insDoc, "insights", "payload", "30:exclude")
	if err != nil {
		return err
	}
	if st, err := activityMustInt64(inc30, "30:include", "streams"); err != nil || st != 4 {
		return fmt.Errorf("30:include streams: got %d want 4 (err=%v)", st, err)
	}
	if st, err := activityMustInt64(exc30, "30:exclude", "streams"); err != nil || st != 3 {
		return fmt.Errorf("30:exclude streams: got %d want 3 (err=%v)", st, err)
	}
	if ex, err := activityMustInt64(exc30, "30:exclude", "excludedStreams"); err != nil || ex != 1 {
		return fmt.Errorf("30:exclude excludedStreams: got %d want 1 (err=%v)", ex, err)
	}
	if err := activityMustNull(inc30, "30:include", "bestDay"); err != nil {
		return err
	}
	if err := activityMustNull(inc30, "30:include", "bestGrowthGame"); err != nil {
		return err
	}

	// Verify weekday ordering [1,2,3,4,5,6,0] and overnight grouping into Sunday (0).
	wdArr, err := activityMustArray(inc30, "30:include", "weekdays")
	if err != nil || len(wdArr) != 7 {
		return fmt.Errorf("weekdays len: got %d want 7 (err=%v)", len(wdArr), err)
	}
	wantOrder := []int64{1, 2, 3, 4, 5, 6, 0}
	for i, wantDay := range wantOrder {
		d := wdArr[i].Document()
		if w, err := activityMustInt64(d, "weekday", "weekday"); err != nil || w != wantDay {
			return fmt.Errorf("weekdays[%d].weekday: got %d want %d (err=%v)", i, w, wantDay, err)
		}
		if wantDay == 0 {
			if sc, _ := activityMustInt64(d, "sun", "streams"); sc != 1 {
				return fmt.Errorf("Sunday overnight streams: got %d want 1", sc)
			}
			if avg, err := activityMustFloat64(d, "sun", "averageViewers"); err != nil {
				return err
			} else if err := activityAssertFloatNear(avg, 30, 0.01, "Sunday averageViewers"); err != nil {
				return err
			}
		}
		if wantDay == 1 {
			if sc, _ := activityMustInt64(d, "mon", "streams"); sc != 0 {
				return fmt.Errorf("Monday must not get Sunday overnight stream: got %d", sc)
			}
		}
	}

	// Verify games ranking, multibyte preservation, gap exclusion, overlap non-credit & long game truncation.
	gamesArr, err := activityMustArray(inc30, "30:include", "games")
	if err != nil || len(gamesArr) < 3 {
		return fmt.Errorf("30:include games len: got %d (err=%v)", len(gamesArr), err)
	}
	gamesByName := map[string]bson.Raw{}
	foundTruncated := false
	for _, rv := range gamesArr {
		gDoc := rv.Document()
		name, err := activityMustString(gDoc, "game", "game")
		if err != nil {
			return err
		}
		gamesByName[name] = gDoc
		if strings.HasPrefix(name, "遊") {
			foundTruncated = true
			if err := activityAssertValidTruncatedUTF8(name, longGame, 128, "insight game_name"); err != nil {
				return err
			}
		}
	}
	if _, bad := gamesByName["GapSkipped"]; bad {
		return fmt.Errorf("GapSkipped (>10m gap) must not appear in games")
	}
	if !foundTruncated {
		return fmt.Errorf("expected truncated multibyte game_name in top games")
	}
	gMulti, ok := gamesByName[multiGame]
	if !ok {
		return fmt.Errorf("multibyte game %q missing from top games", multiGame)
	}
	if vh, err := activityMustFloat64(gMulti, "multiGame", "viewerHours"); err != nil {
		return err
	} else if err := activityAssertFloatNear(vh, 40, 0.01, "multiGame viewerHours"); err != nil {
		return err
	}
	if fl, err := activityMustInt64(gMulti, "multiGame", "follows"); err != nil || fl != 1 {
		return fmt.Errorf("multiGame follows: got %d want 1 (err=%v)", fl, err)
	}
	gA, ok := gamesByName["Game A"]
	if !ok {
		return fmt.Errorf("Game A missing from top games")
	}
	if fl, err := activityMustInt64(gA, "Game A", "follows"); err != nil || fl != 1 {
		return fmt.Errorf("Game A follows: got %d want 1 (err=%v)", fl, err)
	}
	if gOvl, ok := gamesByName["OverlapGame"]; ok {
		if fl, err := activityMustInt64(gOvl, "OverlapGame", "follows"); err != nil || fl != 0 {
			return fmt.Errorf("overlapping follow must not credit OverlapGame: got %d (err=%v)", fl, err)
		}
	}

	// Eligible comparison (2+ eligible weekdays & games) + truncation guard (501 sessions).
	if err := s.Reset(ctx); err != nil {
		return err
	}
	var compSessions, compSnaps, compEvents []any
	// 3 Tuesdays (weekday 2, Game A, 2 follows/stream) + 3 Wednesdays (weekday 3, Game B, 4 follows/stream), 1h each -> >=3 streams, >=2h, 100% coverage.
	tuesdays := []time.Time{
		time.Date(2030, 5, 21, 12, 0, 0, 0, time.UTC),
		time.Date(2030, 5, 28, 12, 0, 0, 0, time.UTC),
		time.Date(2030, 6, 4, 12, 0, 0, 0, time.UTC),
	}
	for i, baseDay := range tuesdays {
		for offset := 0; offset < 2; offset++ {
			st := baseDay.AddDate(0, 0, offset)
			en := st.Add(time.Hour)
			sid := bson.NewObjectID()
			follows := 2
			game := "Game A"
			if offset == 1 {
				follows = 4
				game = "Game B"
			}
			compSessions = append(compSessions, bson.M{
				"_id": sid, "channelID": ch, "stream_id": fmt.Sprintf("comp-%d-%d", i, offset),
				"started_at": st, "ended_at": en, "status": "offline", "follows": follows,
			})
			for m := 0; m < 60; m += 5 {
				compSnaps = append(compSnaps, bson.M{
					"channelID": ch, "session_id": sid, "stream_id": fmt.Sprintf("comp-%d-%d", i, offset),
					"captured_at": st.Add(time.Duration(m) * time.Minute), "viewers": 15, "game_name": game,
				})
			}
			for f := 0; f < follows; f++ {
				compEvents = append(compEvents, ev(fmt.Sprintf("cf-%d-%d-%d", i, offset, f), "channel.follow.received", st.Add(time.Duration(f+1)*time.Minute), exp))
			}
		}
	}
	if _, err := sessions.InsertMany(ctx, compSessions); err != nil {
		return err
	}
	if _, err := snapshots.InsertMany(ctx, compSnaps); err != nil {
		return err
	}
	if _, err := events.InsertMany(ctx, compEvents); err != nil {
		return err
	}
	if _, err := insights.InsertOne(ctx, bson.M{
		"_id": ch, "nextRefreshAt": fixedNow, "leaseUntil": time.Unix(0, 0).UTC(), "expiresAt": exp,
	}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("insights eligible comparison pass: %w", err)
	}
	insDoc, err = activityFindRaw(ctx, insights, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	inc30, err = activityMustDoc(insDoc, "comp insights", "payload", "30:include")
	if err != nil {
		return err
	}
	if bd, err := activityMustInt64(inc30, "comp", "bestDay"); err != nil || bd != 3 {
		return fmt.Errorf("comp bestDay: got %d want 3 (err=%v)", bd, err)
	}
	if bg, err := activityMustString(inc30, "comp", "bestGrowthGame"); err != nil || bg != "Game B" {
		return fmt.Errorf("comp bestGrowthGame: got %q want Game B (err=%v)", bg, err)
	}
	if lim, err := activityMustBool(inc30, "comp", "limited"); err != nil || lim {
		return fmt.Errorf("comp limited: got %v want false (err=%v)", lim, err)
	}

	// Exceed LIMITS.sessions (500) by inserting 495 more completed sessions (total 501).
	extra := make([]any, 495)
	for i := 0; i < 495; i++ {
		st := fixedNow.Add(-time.Duration(i+2) * time.Minute)
		extra[i] = bson.M{
			"_id": bson.NewObjectID(), "channelID": ch, "stream_id": fmt.Sprintf("extra-%d", i),
			"started_at": st, "ended_at": st.Add(30 * time.Second), "status": "offline", "follows": 1,
		}
	}
	if _, err := sessions.InsertMany(ctx, extra); err != nil {
		return err
	}
	if _, err := insights.UpdateOne(ctx, bson.M{"_id": ch}, bson.M{"$set": bson.M{"nextRefreshAt": fixedNow}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("insights truncation pass: %w", err)
	}
	insDoc, err = activityFindRaw(ctx, insights, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	inc30, err = activityMustDoc(insDoc, "trunc insights", "payload", "30:include")
	if err != nil {
		return err
	}
	if lim, err := activityMustBool(inc30, "trunc", "limited"); err != nil || !lim {
		return fmt.Errorf("trunc limited: got %v want true (err=%v)", lim, err)
	}
	if err := activityMustNull(inc30, "trunc", "bestDay"); err != nil {
		return err
	}
	if err := activityMustNull(inc30, "trunc", "bestGrowthGame"); err != nil {
		return err
	}
	if tGames, err := activityMustArray(inc30, "trunc", "games"); err != nil || len(tGames) == 0 {
		return fmt.Errorf("trunc games expected nonempty, got %d (err=%v)", len(tGames), err)
	} else {
		g0 := tGames[0].Document()
		if err := activityMustNull(g0, "trunc game[0]", "follows"); err != nil {
			return err
		}
		if err := activityMustNull(g0, "trunc game[0]", "followsPerHour"); err != nil {
			return err
		}
		if elig, err := activityMustBool(g0, "trunc game[0]", "eligible"); err != nil || elig {
			return fmt.Errorf("trunc game[0].eligible: got %v want false (err=%v)", elig, err)
		}
	}
	return nil
}
