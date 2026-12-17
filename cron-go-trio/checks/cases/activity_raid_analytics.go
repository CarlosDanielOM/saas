package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("raid-analytics", activityCheckRaidAnalytics) }

func activityRaidHistoryDoc(id, ch, dir, peerID, peerLogin, peerName string, viewers int, occ, exp time.Time) bson.M {
	return bson.M{
		"_id":               id,
		"channelID":         ch,
		"direction":         dir,
		"peerID":            peerID,
		"peerLogin":         peerLogin,
		"peerName":          peerName,
		"viewers":           viewers,
		"occurredAt":        occ,
		"followsAfter":      nil,
		"followsComputedAt": nil,
		"expiresAt":         exp,
	}
}

func activityCheckRaidAnalytics(ctx context.Context, s *lab.Suite) error {
	histories := s.DB.Collection("raid_analytics_histories")
	summaries := s.DB.Collection("raid_analytics_summaries")
	events := s.DB.Collection("domain_events")

	// 1. Empty queue pass exits cleanly.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("empty pass: %w", err)
	}

	// 2. Empty channel publishes empty periods, SHA-256("") fingerprint, and unschedules (unsets nextRefreshAt).
	now := time.Now().UTC().Truncate(time.Millisecond)
	emptyCh := "99030300"
	if _, err := summaries.InsertOne(ctx, bson.M{
		"_id": emptyCh, "dirtyAt": now, "nextRefreshAt": now, "leaseUntil": time.Unix(0, 0).UTC(),
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("empty channel pass: %w", err)
	}
	emptySum, err := activityFindRaw(ctx, summaries, bson.M{"_id": emptyCh})
	if err != nil {
		return err
	}
	emptyHash := sha256.Sum256(nil)
	if fp, err := activityMustString(emptySum, "empty summary", "rustRefresh", "fingerprint"); err != nil || fp != hex.EncodeToString(emptyHash[:]) {
		return fmt.Errorf("empty channel fingerprint: got %q want %q (err=%v)", fp, hex.EncodeToString(emptyHash[:]), err)
	}
	if err := activityMustAbsent(emptySum, "empty summary", "nextRefreshAt"); err != nil {
		return err
	}
	if lu, err := activityMustDateTime(emptySum, "empty summary", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("empty summary leaseUntil: got %v err=%v", lu, err)
	}

	// 3. Rich real --once pass: overlapping follow windows, exact timestamp tie, 40d-old outgoing reciprocity,
	// top-5 peer ranking with deterministic tie-break, multibyte peer names, and FIFO claim order.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	at := now.Add(-time.Hour)
	exp := now.Add(30 * 24 * time.Hour)
	chA, chB := "99030301", "99030302"

	histDocs := []any{
		activityRaidHistoryDoc("in-a1", chA, "incoming", "peer1", "cafe_peer", "Café_Raider🎮", 40, at, exp),
		activityRaidHistoryDoc("in-a2", chA, "incoming", "peer2", "peer2", "Peer Two", 50, at.Add(2*time.Minute), exp),
		activityRaidHistoryDoc("in-a3", chA, "incoming", "peer1", "cafe_peer", "Café_Raider🎮", 15, at.Add(-2*time.Hour), exp),
		activityRaidHistoryDoc("in-a4", chA, "incoming", "peer3", "peer3", "Peer Three", 20, at.Add(-3*time.Hour), exp),
		activityRaidHistoryDoc("in-a5", chA, "incoming", "peer3", "peer3", "Peer Three", 25, at.Add(-4*time.Hour), exp),
		activityRaidHistoryDoc("in-a6", chA, "incoming", "peer4", "peer4", "Peer Four", 10, at.Add(-5*time.Hour), exp),
		activityRaidHistoryDoc("in-a7", chA, "incoming", "peer5", "peer5", "Peer Five", 12, at.Add(-6*time.Hour), exp),
		activityRaidHistoryDoc("in-a8", chA, "incoming", "peer6", "peer6", "Peer Six", 18, at.Add(-7*time.Hour), exp),
		// 40-day-old outgoing raid: outside 30d totals, but still retained for reciprocity!
		activityRaidHistoryDoc("out-old", chA, "outgoing", "peer1", "cafe_peer", "Café_Raider🎮", 99, now.Add(-40*24*time.Hour), exp),
		activityRaidHistoryDoc("out-rec", chA, "outgoing", "peer3", "peer3", "Peer Three", 60, now.Add(-30*time.Minute), exp),
		// Exact timestamp tie on chB: _id "000..." loses window to _id "111...".
		activityRaidHistoryDoc(strings.Repeat("0", 64), chB, "incoming", "peer1", "p1", "P1", 10, at, exp),
		activityRaidHistoryDoc(strings.Repeat("1", 64), chB, "incoming", "peer2", "p2", "P2", 10, at, exp),
	}
	if _, err := histories.InsertMany(ctx, histDocs); err != nil {
		return err
	}
	followEv := func(key, ch string, occ, e time.Time) bson.M {
		return bson.M{
			"eventKey": key, "source": "twitch-eventsub", "sourceEventId": key, "type": "channel.follow.received",
			"topic": "channel", "schemaVersion": 1, "channelID": ch, "occurredAt": occ, "journaledAt": occ,
			"expiresAt": e, "payload": bson.M{"event": bson.M{"user_id": key}}, "metadata": bson.M{},
		}
	}
	if _, err := events.InsertMany(ctx, []any{
		followEv("fa-1", chA, at.Add(10*time.Second), exp),
		followEv("fa-2", chA, at.Add(130*time.Second), exp),
		followEv("fa-3", chA, at.Add(360*time.Second), exp),
		followEv("fa-exp", chA, at.Add(20*time.Second), now.Add(-time.Second)),
		followEv("fb-tie", chB, at.Add(10*time.Second), exp),
	}); err != nil {
		return err
	}
	if _, err := summaries.InsertMany(ctx, []any{
		bson.M{"_id": chA, "dirtyAt": now.Add(-2 * time.Minute), "nextRefreshAt": now.Add(-2 * time.Minute), "leaseUntil": time.Unix(0, 0).UTC()},
		bson.M{"_id": chB, "dirtyAt": now.Add(-1 * time.Minute), "nextRefreshAt": now.Add(-1 * time.Minute), "leaseUntil": time.Unix(0, 0).UTC()},
	}); err != nil {
		return err
	}

	// Pass 1 must claim chA first (earlier nextRefreshAt).
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("raid-analytics pass 1: %w", err)
	}
	sumBPre, err := activityFindRaw(ctx, summaries, bson.M{"_id": chB})
	if err != nil {
		return err
	}
	if err := activityMustAbsent(sumBPre, "chB before pass 2", "payload"); err != nil {
		return fmt.Errorf("pass 1 should claim only one channel in FIFO order: %w", err)
	}
	// Pass 2 claims chB.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("raid-analytics pass 2: %w", err)
	}

	// Verify chA follow windows, totals, reciprocity & top-5 ranking.
	if h1, err := activityFindRaw(ctx, histories, bson.M{"_id": "in-a1"}); err != nil {
		return err
	} else if f, err := activityMustInt64(h1, "in-a1", "followsAfter"); err != nil || f != 1 {
		return fmt.Errorf("in-a1 followsAfter: got %d want 1 (err=%v)", f, err)
	}
	if h2, err := activityFindRaw(ctx, histories, bson.M{"_id": "in-a2"}); err != nil {
		return err
	} else if f, err := activityMustInt64(h2, "in-a2", "followsAfter"); err != nil || f != 2 {
		return fmt.Errorf("in-a2 followsAfter: got %d want 2 (err=%v)", f, err)
	}
	sumA, err := activityFindRaw(ctx, summaries, bson.M{"_id": chA})
	if err != nil {
		return err
	}
	if errFlag, err := activityMustBool(sumA, "sumA", "error"); err != nil || errFlag {
		return fmt.Errorf("sumA error: got %v err=%v", errFlag, err)
	}
	if pend, err := activityMustBool(sumA, "sumA", "rustPending"); err != nil || pend {
		return fmt.Errorf("sumA rustPending: got %v err=%v", pend, err)
	}
	p7, err := activityMustDoc(sumA, "sumA", "payload", "7")
	if err != nil {
		return err
	}
	totalsArr, err := activityMustArray(p7, "sumA p7", "totals")
	if err != nil {
		return err
	}
	totalsByDir := map[string]bson.Raw{}
	for _, rv := range totalsArr {
		d := rv.Document()
		k, _ := activityMustString(d, "totals", "_id")
		totalsByDir[k] = d
	}
	incTot, ok := totalsByDir["incoming"]
	if !ok {
		return fmt.Errorf("sumA p7 missing incoming total")
	}
	for field, want := range map[string]int64{"raids": 8, "viewers": 190, "biggest": 50, "followsAfter": 3, "evaluatedRaids": 8} {
		if got, err := activityMustInt64(incTot, "incoming total", field); err != nil || got != want {
			return fmt.Errorf("incoming total.%s: got %d want %d (err=%v)", field, got, want, err)
		}
	}
	outTot, ok := totalsByDir["outgoing"]
	if !ok {
		return fmt.Errorf("sumA p7 missing outgoing total")
	}
	if r, err := activityMustInt64(outTot, "outgoing total", "raids"); err != nil || r != 1 {
		return fmt.Errorf("outgoing total.raids (40d raid must be excluded): got %d want 1 (err=%v)", r, err)
	}
	topIn, err := activityMustArray(p7, "sumA p7", "topIncoming")
	if err != nil || len(topIn) != 5 {
		return fmt.Errorf("topIncoming len: got %d want 5 (err=%v)", len(topIn), err)
	}
	wantTop := []string{"peer1", "peer3", "peer2", "peer4", "peer5"}
	for i, wantPeer := range wantTop {
		d := topIn[i].Document()
		if pid, err := activityMustString(d, "topIncoming", "_id"); err != nil || pid != wantPeer {
			return fmt.Errorf("topIncoming[%d]._id: got %q want %q (err=%v)", i, pid, wantPeer, err)
		}
		if wantPeer == "peer1" {
			if nm, err := activityMustString(d, "topIncoming peer1", "name"); err != nil || nm != "Café_Raider🎮" {
				return fmt.Errorf("topIncoming peer1 multibyte name: got %q err=%v", nm, err)
			}
			if lo, err := activityMustDateTime(d, "topIncoming peer1", "lastOutgoingAt"); err != nil || !lo.Equal(now.Add(-40*24*time.Hour)) {
				return fmt.Errorf("peer1 40d reciprocity lastOutgoingAt: got %v err=%v", lo, err)
			}
		}
		if wantPeer == "peer2" {
			if err := activityMustNull(d, "topIncoming peer2", "lastOutgoingAt"); err != nil {
				return err
			}
		}
	}

	// Verify chB timestamp tie winner.
	if t0, err := activityFindRaw(ctx, histories, bson.M{"_id": strings.Repeat("0", 64)}); err != nil {
		return err
	} else if f, err := activityMustInt64(t0, "tie 000", "followsAfter"); err != nil || f != 0 {
		return fmt.Errorf("tie 000 followsAfter: got %d want 0 (err=%v)", f, err)
	}
	if t1, err := activityFindRaw(ctx, histories, bson.M{"_id": strings.Repeat("1", 64)}); err != nil {
		return err
	} else if f, err := activityMustInt64(t1, "tie 111", "followsAfter"); err != nil || f != 1 {
		return fmt.Errorf("tie 111 followsAfter: got %d want 1 (err=%v)", f, err)
	}

	// 4. Deterministic injected checks with fixed clock (BSON-typed fingerprint, boundaries, open window,
	// 15m late follow repair, rustPending recovery, and 25-window batch cap).
	if err := activityCheckRaidAnalyticsInjected(ctx, s); err != nil {
		return fmt.Errorf("injected raid-analytics checks: %w", err)
	}

	// 5. Failure & recovery on corrupt history doc (nonzero exit + error=true + backoff + lease release),
	// followed by clean recovery and held-lease skip.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	badCh := "99030320"
	now = time.Now().UTC().Truncate(time.Millisecond)
	if _, err := histories.InsertOne(ctx, bson.M{
		"_id": "corrupt-raid", "channelID": badCh, "direction": 123,
		"peerID": "p1", "occurredAt": "not-a-date", "viewers": 10, "expiresAt": now.Add(24 * time.Hour),
	}); err != nil {
		return err
	}
	if _, err := summaries.InsertOne(ctx, bson.M{
		"_id": badCh, "dirtyAt": now, "nextRefreshAt": now, "leaseUntil": time.Unix(0, 0).UTC(),
	}); err != nil {
		return err
	}
	beforeFail := time.Now().UTC()
	_, failErr := s.Exec(ctx, nil, "--once")
	afterFail := time.Now().UTC()
	if err := activityAssertNonZeroExit(failErr, "corrupt raid history"); err != nil {
		return err
	}
	failedSum, err := activityFindRaw(ctx, summaries, bson.M{"_id": badCh})
	if err != nil {
		return err
	}
	if ef, err := activityMustBool(failedSum, "failed sum", "error"); err != nil || !ef {
		return fmt.Errorf("corrupt pass must set error=true: got %v err=%v", ef, err)
	}
	if lu, err := activityMustDateTime(failedSum, "failed sum", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("corrupt pass must release leaseUntil: got %v err=%v", lu, err)
	}
	if nra, err := activityMustDateTime(failedSum, "failed sum", "nextRefreshAt"); err != nil {
		return err
	} else if err := activityAssertTimeRange(nra, beforeFail.Add(20*time.Second), afterFail.Add(45*time.Second), "failed sum backoff"); err != nil {
		return err
	}

	// Repair source and recover cleanly.
	if _, err := histories.DeleteOne(ctx, bson.M{"_id": "corrupt-raid"}); err != nil {
		return err
	}
	if _, err := histories.InsertOne(ctx, activityRaidHistoryDoc("good-raid", badCh, "outgoing", "p1", "p1", "P1", 12, now.Add(-time.Minute), now.Add(24*time.Hour))); err != nil {
		return err
	}
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": badCh}, bson.M{"$set": bson.M{"nextRefreshAt": time.Unix(0, 0).UTC()}}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("recovery after corrupt raid: %w", err)
	}
	recSum, err := activityFindRaw(ctx, summaries, bson.M{"_id": badCh})
	if err != nil {
		return err
	}
	if ef, err := activityMustBool(recSum, "recovered sum", "error"); err != nil || ef {
		return fmt.Errorf("recovered sum error must be false: got %v err=%v", ef, err)
	}

	// Held lease must be skipped.
	heldUntil := time.Now().UTC().Add(time.Minute).Truncate(time.Millisecond)
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": badCh}, bson.M{
		"$set": bson.M{"owner": "held-raid-owner", "leaseUntil": heldUntil, "nextRefreshAt": time.Unix(0, 0).UTC()},
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("held lease pass: %w", err)
	}
	if hSum, err := activityFindRaw(ctx, summaries, bson.M{"_id": badCh}); err != nil {
		return err
	} else if own, err := activityMustString(hSum, "held sum", "owner"); err != nil || own != "held-raid-owner" {
		return fmt.Errorf("held lease owner overwritten: got %q err=%v", own, err)
	}

	return activityCheckTTLIndexes(ctx, s.DB, "raid_analytics_histories", "expiresAt")
}

func activityCheckRaidAnalyticsInjected(ctx context.Context, s *lab.Suite) error {
	if err := s.Reset(ctx); err != nil {
		return err
	}
	histories := s.DB.Collection("raid_analytics_histories")
	summaries := s.DB.Collection("raid_analytics_summaries")
	events := s.DB.Collection("domain_events")

	fixedNow := time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)
	clk := activityNewClock(fixedNow)
	clockOpt := func(e *core.Env) { e.Clock = clk }
	ch := "99030310"
	exp := fixedNow.Add(90 * 24 * time.Hour)
	start7 := activityRangeStart(7, fixedNow)
	start30 := activityRangeStart(30, fixedNow)

	// 4a. BSON Double/Int64 fingerprint fidelity, UTC boundaries, future activation & midnight rollover.
	typedDoc := bson.D{
		{Key: "_id", Value: "typed-out"},
		{Key: "channelID", Value: ch},
		{Key: "direction", Value: "outgoing"},
		{Key: "peerID", Value: "peer-t"},
		{Key: "peerLogin", Value: "peert"},
		{Key: "peerName", Value: "PeerT"},
		{Key: "viewers", Value: float64(10)},   // BSON Double
		{Key: "followsAfter", Value: int64(3)}, // BSON Int64
		{Key: "occurredAt", Value: fixedNow.Add(-time.Hour)},
		{Key: "expiresAt", Value: exp},
	}
	if _, err := histories.InsertMany(ctx, []any{
		typedDoc,
		activityRaidHistoryDoc("edge-7", ch, "outgoing", "p", "p", "P", 1, start7, exp),
		activityRaidHistoryDoc("out-7", ch, "outgoing", "p", "p", "P", 2, start7.Add(-time.Millisecond), exp),
		activityRaidHistoryDoc("edge-30", ch, "outgoing", "p", "p", "P", 4, start30, exp),
		activityRaidHistoryDoc("out-30", ch, "outgoing", "p", "p", "P", 8, start30.Add(-time.Millisecond), exp),
		activityRaidHistoryDoc("expired", ch, "outgoing", "p", "p", "P", 16, fixedNow.Add(-time.Second), fixedNow.Add(-time.Millisecond)),
		activityRaidHistoryDoc("future", ch, "outgoing", "p", "p", "P", 32, fixedNow.Add(5*time.Second), exp),
	}); err != nil {
		return err
	}
	if _, err := summaries.InsertOne(ctx, bson.M{
		"_id": ch, "dirtyAt": fixedNow, "nextRefreshAt": fixedNow, "leaseUntil": time.Unix(0, 0).UTC(),
	}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("injected BSON fingerprint pass: %w", err)
	}
	rawRows, err := activityFindAllRaw(ctx, histories, bson.M{"channelID": ch, "expiresAt": bson.M{"$gt": fixedNow}}, bson.D{{Key: "occurredAt", Value: -1}, {Key: "_id", Value: 1}})
	if err != nil {
		return err
	}
	wantFP, err := activityRaidFingerprint(rawRows, fixedNow)
	if err != nil {
		return err
	}
	sumDoc, err := activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if gotFP, err := activityMustString(sumDoc, "fingerprint", "rustRefresh", "fingerprint"); err != nil || gotFP != wantFP {
		return fmt.Errorf("BSON-typed rustRefresh.fingerprint mismatch: got %q want %q (err=%v)", gotFP, wantFP, err)
	}
	if nra, err := activityMustDateTime(sumDoc, "future deadline", "nextRefreshAt"); err != nil || !nra.Equal(fixedNow.Add(5*time.Second)) {
		return fmt.Errorf("nextRefreshAt should match future activation: got %v want %v (err=%v)", nra, fixedNow.Add(5*time.Second), err)
	}
	firstUpdatedAt, err := activityMustDateTime(sumDoc, "initial summary", "updatedAt")
	if err != nil {
		return err
	}
	// Check 7d vs 30d boundary totals: 7d = typed(10)+edge7(1) = 2 raids/11 viewers; 30d = 4 raids/17 viewers.
	checkOutRaids := func(doc bson.Raw, period string, wantRaids, wantViewers int64) error {
		arr, err := activityMustArray(doc, "p"+period, "payload", period, "totals")
		if err != nil || len(arr) != 1 {
			return fmt.Errorf("period %s totals len=%d err=%v", period, len(arr), err)
		}
		t := arr[0].Document()
		if r, _ := activityMustInt64(t, "t", "raids"); r != wantRaids {
			return fmt.Errorf("period %s outgoing raids: got %d want %d", period, r, wantRaids)
		}
		if v, _ := activityMustInt64(t, "t", "viewers"); v != wantViewers {
			return fmt.Errorf("period %s outgoing viewers: got %d want %d", period, v, wantViewers)
		}
		return nil
	}
	if err := checkOutRaids(sumDoc, "7", 2, 11); err != nil {
		return err
	}
	if err := checkOutRaids(sumDoc, "30", 4, 17); err != nil {
		return err
	}

	// Duplicate re-queue with unchanged source must not rewrite updatedAt.
	clk.Advance(time.Second)
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": ch}, bson.M{"$set": bson.M{"dirtyAt": clk.Now(), "nextRefreshAt": clk.Now()}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("noop requeue pass: %w", err)
	}
	sumDoc, err = activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if upd, err := activityMustDateTime(sumDoc, "noop summary", "updatedAt"); err != nil || !upd.Equal(firstUpdatedAt) {
		return fmt.Errorf("unchanged requeue rewrote updatedAt: got %v want %v (err=%v)", upd, firstUpdatedAt, err)
	}

	// Advance to future activation (fixedNow + 5s) -> activates future raid and schedules next UTC midnight.
	clk.Set(fixedNow.Add(5 * time.Second))
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("future activation pass: %w", err)
	}
	sumDoc, err = activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if err := checkOutRaids(sumDoc, "7", 3, 43); err != nil {
		return err
	}
	nextMidnight := time.Date(2030, 6, 16, 0, 0, 0, 0, time.UTC)
	if nra, err := activityMustDateTime(sumDoc, "midnight deadline", "nextRefreshAt"); err != nil || !nra.Equal(nextMidnight) {
		return fmt.Errorf("nextRefreshAt should match UTC midnight: got %v want %v (err=%v)", nra, nextMidnight, err)
	}

	// 4b. Open 5m follow window, frozen probe, closure at +5m, late lower-ObjectID follow repair at +15m, rustPending recovery.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	clk.Set(fixedNow)
	if _, err := histories.InsertOne(ctx, activityRaidHistoryDoc("open-1", ch, "incoming", "p1", "p1", "P1", 20, fixedNow.Add(-30*time.Second), exp)); err != nil {
		return err
	}
	if _, err := summaries.InsertOne(ctx, bson.M{
		"_id": ch, "dirtyAt": fixedNow, "nextRefreshAt": fixedNow, "leaseUntil": time.Unix(0, 0).UTC(),
	}); err != nil {
		return err
	}
	// Pass 1 at T+0s: open window, followsComputedAt=Epoch0, nextRefreshAt=T+60s.
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("open window pass 1: %w", err)
	}
	hOpen, err := activityFindRaw(ctx, histories, bson.M{"_id": "open-1"})
	if err != nil {
		return err
	}
	if fwe, err := activityMustDateTime(hOpen, "open-1 pass 1", "followWindowEnd"); err != nil || !fwe.Equal(fixedNow) {
		return fmt.Errorf("open-1 followWindowEnd pass 1: got %v want %v (err=%v)", fwe, fixedNow, err)
	}
	if fca, err := activityMustDateTime(hOpen, "open-1 pass 1", "followsComputedAt"); err != nil || fca.UnixMilli() != 0 {
		return fmt.Errorf("open-1 followsComputedAt pass 1: got %v want epoch 0 (err=%v)", fca, err)
	}
	sumDoc, err = activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if nra, err := activityMustDateTime(sumDoc, "open pass 1", "nextRefreshAt"); err != nil || !nra.Equal(fixedNow.Add(60*time.Second)) {
		return fmt.Errorf("open pass 1 nextRefreshAt: got %v want %v (err=%v)", nra, fixedNow.Add(60*time.Second), err)
	}
	openUpd1, _ := activityMustDateTime(sumDoc, "open pass 1", "updatedAt")

	// Pass 2 at T+60s (still 0 follows): followWindowEnd stays frozen at T+0s, nextRefreshAt=T+120s.
	clk.Set(fixedNow.Add(60 * time.Second))
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("open window pass 2: %w", err)
	}
	hOpen, err = activityFindRaw(ctx, histories, bson.M{"_id": "open-1"})
	if err != nil {
		return err
	}
	if fwe, err := activityMustDateTime(hOpen, "open-1 pass 2", "followWindowEnd"); err != nil || !fwe.Equal(fixedNow) {
		return fmt.Errorf("unchanged open probe must keep followWindowEnd frozen at %v, got %v (err=%v)", fixedNow, fwe, err)
	}
	sumDoc, err = activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if nra, err := activityMustDateTime(sumDoc, "open pass 2", "nextRefreshAt"); err != nil || !nra.Equal(fixedNow.Add(120*time.Second)) {
		return fmt.Errorf("open pass 2 nextRefreshAt: got %v want %v (err=%v)", nra, fixedNow.Add(120*time.Second), err)
	}
	if upd2, _ := activityMustDateTime(sumDoc, "open pass 2", "updatedAt"); !upd2.Equal(openUpd1) {
		return fmt.Errorf("unchanged open probe rewrote summary updatedAt")
	}

	// Pass 3 at T+270s (exact raid + 5m closure): finalizes followWindowEnd and followsComputedAt.
	closeAt := fixedNow.Add(270 * time.Second)
	clk.Set(closeAt)
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": ch}, bson.M{"$set": bson.M{"nextRefreshAt": closeAt}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("open window close pass: %w", err)
	}
	hOpen, err = activityFindRaw(ctx, histories, bson.M{"_id": "open-1"})
	if err != nil {
		return err
	}
	if fwe, err := activityMustDateTime(hOpen, "open-1 closed", "followWindowEnd"); err != nil || !fwe.Equal(closeAt) {
		return fmt.Errorf("closed followWindowEnd: got %v want %v (err=%v)", fwe, closeAt, err)
	}
	if fca, err := activityMustDateTime(hOpen, "open-1 closed", "followsComputedAt"); err != nil || !fca.Equal(closeAt) {
		return fmt.Errorf("closed followsComputedAt: got %v want %v (err=%v)", fca, closeAt, err)
	}

	// Pass 4: late lower-ObjectID follow repaired at inclusive +15m boundary.
	lowOID, err := bson.ObjectIDFromHex("000000000000000000000001")
	if err != nil {
		return err
	}
	if _, err := events.InsertOne(ctx, bson.M{
		"_id": lowOID, "eventKey": "late-low-oid", "sourceEventId": "late-low-oid",
		"source": "twitch-eventsub", "type": "channel.follow.received", "topic": "channel",
		"schemaVersion": 1, "channelID": ch, "occurredAt": fixedNow.Add(-20 * time.Second),
		"journaledAt": closeAt, "expiresAt": exp, "payload": bson.M{"event": bson.M{}}, "metadata": bson.M{},
	}); err != nil {
		return err
	}
	clk.Set(closeAt.Add(15 * time.Minute))
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("15m late follow repair pass: %w", err)
	}
	if hRep, err := activityFindRaw(ctx, histories, bson.M{"_id": "open-1"}); err != nil {
		return err
	} else if f, err := activityMustInt64(hRep, "repaired open-1", "followsAfter"); err != nil || f != 1 {
		return fmt.Errorf("late follow repair followsAfter: got %d want 1 (err=%v)", f, err)
	}

	// Pass 5: persisted rustPending=true forces rescan & republication.
	if _, err := histories.UpdateOne(ctx, bson.M{"_id": "open-1"}, bson.M{"$set": bson.M{"followsAfter": 5}}); err != nil {
		return err
	}
	if _, err := summaries.UpdateOne(ctx, bson.M{"_id": ch}, bson.M{"$set": bson.M{"rustPending": true, "nextRefreshAt": clk.Now()}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("rustPending recovery pass: %w", err)
	}
	sumDoc, err = activityFindRaw(ctx, summaries, bson.M{"_id": ch})
	if err != nil {
		return err
	}
	if rp, err := activityMustBool(sumDoc, "rustPending recovered", "rustPending"); err != nil || rp {
		return fmt.Errorf("rustPending must clear to false: got %v err=%v", rp, err)
	}
	if tArr, err := activityMustArray(sumDoc, "rustPending p7", "payload", "7", "totals"); err != nil || len(tArr) != 1 {
		return fmt.Errorf("rustPending totals err=%v", err)
	} else if f, err := activityMustInt64(tArr[0].Document(), "rustPending tot", "followsAfter"); err != nil || f != 5 {
		return fmt.Errorf("rustPending recovery followsAfter: got %d want 5 (err=%v)", f, err)
	}

	// 4c. Bounded 25-window batch cap (30 due incoming raids -> 25 then 5).
	if err := s.Reset(ctx); err != nil {
		return err
	}
	clk.Set(fixedNow)
	batch := make([]any, 30)
	for i := 0; i < 30; i++ {
		batch[i] = activityRaidHistoryDoc(
			fmt.Sprintf("win-%02d", i), ch, "incoming", "p1", "p1", "P1", 5,
			fixedNow.Add(-time.Hour-time.Duration(i)*10*time.Minute), exp,
		)
	}
	if _, err := histories.InsertMany(ctx, batch); err != nil {
		return err
	}
	if _, err := summaries.InsertOne(ctx, bson.M{
		"_id": ch, "dirtyAt": fixedNow, "nextRefreshAt": fixedNow, "leaseUntil": time.Unix(0, 0).UTC(),
	}); err != nil {
		return err
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("25-window cap pass 1: %w", err)
	}
	if n, err := histories.CountDocuments(ctx, bson.M{"followsComputedAt": fixedNow}); err != nil || n != 25 {
		return fmt.Errorf("25-window cap pass 1 computed: got %d want 25 (err=%v)", n, err)
	}
	if sumDoc, err := activityFindRaw(ctx, summaries, bson.M{"_id": ch}); err != nil {
		return err
	} else if nra, err := activityMustDateTime(sumDoc, "cap pass 1", "nextRefreshAt"); err != nil || !nra.Equal(fixedNow) {
		return fmt.Errorf("25-window cap pass 1 must stay due immediately: got %v want %v (err=%v)", nra, fixedNow, err)
	}
	if err := s.Injected(ctx, nil, nil, clockOpt); err != nil {
		return fmt.Errorf("25-window cap pass 2: %w", err)
	}
	if n, err := histories.CountDocuments(ctx, bson.M{"followsComputedAt": fixedNow}); err != nil || n != 30 {
		return fmt.Errorf("25-window cap pass 2 computed: got %d want 30 (err=%v)", n, err)
	}
	if sumDoc, err := activityFindRaw(ctx, summaries, bson.M{"_id": ch}); err != nil {
		return err
	} else if nra, err := activityMustDateTime(sumDoc, "cap pass 2", "nextRefreshAt"); err != nil || !nra.After(fixedNow) {
		return fmt.Errorf("25-window cap pass 2 must reschedule in future: got %v (err=%v)", nra, err)
	}
	return nil
}
