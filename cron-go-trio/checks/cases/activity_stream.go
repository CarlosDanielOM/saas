package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func init() { lab.Register("stream-activity", activityCheckStream) }

func activityStreamDoc(id, ch string, sess bson.ObjectID, at time.Time, offset float64, kind string, exp time.Time, extra bson.M) bson.M {
	doc := bson.M{
		"_id":                id,
		"channelID":          ch,
		"session_id":         sess,
		"occurredAt":         at,
		"offset":             offset,
		"kind":               kind,
		"key":                "",
		"label":              "",
		"actor":              "",
		"actorLabel":         "",
		"value":              1,
		"outcome":            "ok",
		"emotes":             bson.A{},
		"processed":          false,
		"dashboardProcessed": nil,
		"expiresAt":          exp,
	}
	for k, v := range extra {
		doc[k] = v
	}
	return doc
}

func activityCheckStream(ctx context.Context, s *lab.Suite) error {
	activities := s.DB.Collection("stream_activities")
	aggregates := s.DB.Collection("stream_activity_aggregates")
	states := s.DB.Collection("stream_activity_states")

	// 1. Empty queue pass initializes and releases projector-v1 cleanly.
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("empty pass: %w", err)
	}
	st, err := activityFindRaw(ctx, states, bson.M{"_id": "projector-v1"})
	if err != nil {
		return fmt.Errorf("empty pass state lookup: %w", err)
	}
	if seq, err := activityMustInt64(st, "empty state", "seq"); err != nil || seq != 0 {
		return fmt.Errorf("empty state seq: got %d, err=%v", seq, err)
	}
	if lu, err := activityMustDateTime(st, "empty state", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("empty state leaseUntil: got %v, err=%v", lu, err)
	}
	if n, err := aggregates.CountDocuments(ctx, bson.M{}); err != nil || n != 0 {
		return fmt.Errorf("empty pass aggregates: count=%d err=%v", n, err)
	}

	// 2. Full 8-kind projection, multibyte UTF-8, bot/empty exclusion, buckets, BSON types & tenant isolation.
	now := time.Now().UTC().Truncate(time.Millisecond)
	base := now.Add(-20 * time.Minute)
	expA := now.Add(24 * time.Hour)
	expMax := now.Add(48 * time.Hour)
	chA, chB := "99010101", "99010102"
	sessA, sessB := bson.NewObjectID(), bson.NewObjectID()

	seed := []any{
		activityStreamDoc("s-follow", chA, sessA, base.Add(1*time.Second), 1, "follow", expA, bson.M{"actor": "viewer-f"}),
		activityStreamDoc("s-msg1", chA, sessA, base.Add(299*time.Second), 299, "message", expA, bson.M{
			"actor": "viewer-a", "actorLabel": "Viewer A",
			"emotes": bson.A{
				bson.M{"key": "twitch:25", "label": "Kappa", "count": 2},
				bson.M{"key": "twitch:cafe_1", "label": "Café🔥", "count": 3},
			},
		}),
		activityStreamDoc("s-msg2", chA, sessA, base.Add(299500*time.Millisecond), 299.5, "message", expMax, bson.M{
			"actor": "viewer-a", "actorLabel": "Viewer A",
		}),
		activityStreamDoc("s-msg3", chA, sessA, base.Add(300*time.Second), 300, "message", expA, bson.M{
			"actor": "viewer-b", "actorLabel": "日本語ユーザー🎮",
		}),
		activityStreamDoc("s-msg-bot", chA, sessA, base.Add(305*time.Second), 305, "message", expA, bson.M{
			"actor": activityBotID, "actorLabel": "domdimabot",
		}),
		activityStreamDoc("s-msg-anon", chA, sessA, base.Add(310*time.Second), 310, "message", expA, bson.M{
			"actor": "", "actorLabel": "",
			"emotes": bson.A{bson.M{"key": "twitch:25", "label": "Kappa", "count": 1}},
		}),
		activityStreamDoc("s-cmd1", chA, sessA, base.Add(600*time.Second), 600, "command", expA, bson.M{
			"key": "café_cmd", "label": "!café🎮", "actor": "viewer-a", "actorLabel": "Viewer A", "outcome": "ok",
		}),
		activityStreamDoc("s-cmd2", chA, sessA, base.Add(605*time.Second), 605, "command", expA, bson.M{
			"key": "café_cmd", "label": "!café🎮", "actor": "viewer-b", "actorLabel": "日本語ユーザー🎮", "outcome": "error",
		}),
		activityStreamDoc("s-redemption", chA, sessA, base.Add(610*time.Second), 610, "redemption", expA, bson.M{"value": 2}),
		activityStreamDoc("s-sub", chA, sessA, base.Add(615*time.Second), 615, "sub", expA, bson.M{"value": 1}),
		activityStreamDoc("s-gift", chA, sessA, base.Add(620*time.Second), 620, "gift", expA, bson.M{"value": 5}),
		activityStreamDoc("s-bits", chA, sessA, base.Add(625*time.Second), 625, "bits", expA, bson.M{"value": 250}),
		activityStreamDoc("s-raid", chA, sessA, base.Add(630*time.Second), 630, "raid", expA, bson.M{"value": 75}),
		activityStreamDoc("s-expired", chA, sessA, base.Add(640*time.Second), 640, "command", now.Add(-time.Second), bson.M{"key": "expired_cmd"}),
		activityStreamDoc("s-done", chA, sessA, base.Add(645*time.Second), 645, "command", expA, bson.M{"key": "already_done", "processed": true}),
		activityStreamDoc("s-other", chB, sessB, base.Add(650*time.Second), 650, "command", expA, bson.M{"key": "other_cmd", "label": "!other"}),
	}
	if _, err := activities.InsertMany(ctx, seed); err != nil {
		return fmt.Errorf("seed stream activities: %w", err)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("main projection pass: %w", err)
	}

	// Verify state checkpoint & lease release.
	st, err = activityFindRaw(ctx, states, bson.M{"_id": "projector-v1"})
	if err != nil {
		return fmt.Errorf("read state after pass 1: %w", err)
	}
	if seq, err := activityMustInt64(st, "state pass 1", "seq"); err != nil || seq != 1 {
		return fmt.Errorf("state seq after pass 1: got %d err=%v", seq, err)
	}
	if lu, err := activityMustDateTime(st, "state pass 1", "leaseUntil"); err != nil || lu.UnixMilli() != 0 {
		return fmt.Errorf("state leaseUntil after pass 1: got %v err=%v", lu, err)
	}
	if err := activityMustAbsent(st, "state pass 1", "active"); err != nil {
		return err
	}

	// Verify processed flags and untouched dashboardProcessed.
	if n, err := activities.CountDocuments(ctx, bson.M{"processed": true}); err != nil || n != 15 {
		return fmt.Errorf("processed count: got %d want 15 (err=%v)", n, err)
	}
	expRow, err := activityFindRaw(ctx, activities, bson.M{"_id": "s-expired"})
	if err != nil {
		return fmt.Errorf("find expired activity: %w", err)
	}
	if proc, err := activityMustBool(expRow, "s-expired", "processed"); err != nil || proc {
		return fmt.Errorf("expired row must stay unprocessed: got %v err=%v", proc, err)
	}
	if n, err := activities.CountDocuments(ctx, bson.M{"dashboardProcessed": true}); err != nil || n != 0 {
		return fmt.Errorf("stream-activity must not set dashboardProcessed: got %d err=%v", n, err)
	}

	// Verify summary aggregate with exact deterministic ID and BSON types.
	sumID := activitySHA256JSON(chA, sessA.Hex(), "summary", "", "", "", -1)
	sumA, err := activityFindRaw(ctx, aggregates, bson.M{"_id": sumID})
	if err != nil {
		return fmt.Errorf("summary A lookup (%s): %w", sumID, err)
	}
	if sid, err := activityMustObjectID(sumA, "summary A", "session_id"); err != nil || sid != sessA {
		return fmt.Errorf("summary A session_id: got %v want %v (err=%v)", sid, sessA, err)
	}
	for field, want := range map[string]int64{
		"messages": 5, "commands": 2, "emotes": 6, "emoteMessages": 2,
		"follows": 1, "redemptions": 2, "subs": 6, "bits": 250, "raids": 1, "lastSeq": 1,
	} {
		got, err := activityMustInt64(sumA, "summary A", field)
		if err != nil || got != want {
			return fmt.Errorf("summary A.%s: got %d want %d (err=%v)", field, got, want, err)
		}
	}
	if firstAt, err := activityMustDateTime(sumA, "summary A", "firstAt"); err != nil || !firstAt.Equal(base.Add(1*time.Second)) {
		return fmt.Errorf("summary A firstAt: got %v want %v (err=%v)", firstAt, base.Add(1*time.Second), err)
	}
	if msgAt, err := activityMustDateTime(sumA, "summary A", "messageStartedAt"); err != nil || !msgAt.Equal(base.Add(299*time.Second)) {
		return fmt.Errorf("summary A messageStartedAt: got %v want %v (err=%v)", msgAt, base.Add(299*time.Second), err)
	}
	if expGot, err := activityMustDateTime(sumA, "summary A", "expiresAt"); err != nil || !expGot.Equal(expMax) {
		return fmt.Errorf("summary A expiresAt: got %v want %v (err=%v)", expGot, expMax, err)
	}
	if _, err := activityMustDateTime(sumA, "summary A", "updatedAt"); err != nil {
		return err
	}

	// Verify chart buckets (0, 1, 2) and distinct chatter counts.
	chart0ID := activitySHA256JSON(chA, sessA.Hex(), "chart", "", "", "", 0)
	chart0, err := activityFindRaw(ctx, aggregates, bson.M{"_id": chart0ID})
	if err != nil {
		return fmt.Errorf("chart bucket 0 lookup: %w", err)
	}
	for field, want := range map[string]int64{"messages": 2, "emotes": 5, "emoteMessages": 1, "follows": 1, "chatters": 1} {
		if got, err := activityMustInt64(chart0, "chart 0", field); err != nil || got != want {
			return fmt.Errorf("chart 0.%s: got %d want %d (err=%v)", field, got, want, err)
		}
	}
	chart1ID := activitySHA256JSON(chA, sessA.Hex(), "chart", "", "", "", 1)
	chart1, err := activityFindRaw(ctx, aggregates, bson.M{"_id": chart1ID})
	if err != nil {
		return fmt.Errorf("chart bucket 1 lookup: %w", err)
	}
	for field, want := range map[string]int64{"messages": 3, "emotes": 1, "emoteMessages": 1, "chatters": 1} {
		if got, err := activityMustInt64(chart1, "chart 1", field); err != nil || got != want {
			return fmt.Errorf("chart 1.%s: got %d want %d (err=%v)", field, got, want, err)
		}
	}
	chart2ID := activitySHA256JSON(chA, sessA.Hex(), "chart", "", "", "", 2)
	chart2, err := activityFindRaw(ctx, aggregates, bson.M{"_id": chart2ID})
	if err != nil {
		return fmt.Errorf("chart bucket 2 lookup: %w", err)
	}
	for field, want := range map[string]int64{"commands": 2, "redemptions": 2, "subs": 6, "bits": 250, "raids": 1} {
		if got, err := activityMustInt64(chart2, "chart 2", field); err != nil || got != want {
			return fmt.Errorf("chart 2.%s: got %d want %d (err=%v)", field, got, want, err)
		}
	}
	if err := activityMustAbsent(chart2, "chart 2", "messageStartedAt"); err != nil {
		return err
	}

	// Verify distinct receipts (bot & empty excluded).
	distA := activitySHA256JSON(chA, sessA.Hex(), "distinct", "viewer-a", 0)
	distDoc, err := activityFindRaw(ctx, aggregates, bson.M{"_id": distA})
	if err != nil {
		return fmt.Errorf("distinct viewer-a bucket 0 missing: %w", err)
	}
	if fs, err := activityMustInt64(distDoc, "distinct viewer-a", "firstSeq"); err != nil || fs != 1 {
		return fmt.Errorf("distinct viewer-a firstSeq: got %d want 1 (err=%v)", fs, err)
	}
	if _, err := activityMustObjectID(distDoc, "distinct viewer-a", "session_id"); err != nil {
		return err
	}
	for _, excluded := range []string{activityBotID, ""} {
		badID := activitySHA256JSON(chA, sessA.Hex(), "distinct", excluded, 1)
		if _, err := activityFindRaw(ctx, aggregates, bson.M{"_id": badID}); !errors.Is(err, mongo.ErrNoDocuments) {
			return fmt.Errorf("distinct doc for excluded actor %q must not exist (err=%v)", excluded, err)
		}
	}

	// Verify rank & actor records including multibyte labels.
	cmdRankID := activitySHA256JSON(chA, sessA.Hex(), "rank", "command", "café_cmd", "", -1)
	cmdRank, err := activityFindRaw(ctx, aggregates, bson.M{"_id": cmdRankID})
	if err != nil {
		return fmt.Errorf("command rank lookup: %w", err)
	}
	if got, err := activityMustInt64(cmdRank, "cmd rank", "count"); err != nil || got != 2 {
		return fmt.Errorf("cmd rank count: got %d want 2 (err=%v)", got, err)
	}
	if got, err := activityMustInt64(cmdRank, "cmd rank", "failures"); err != nil || got != 1 {
		return fmt.Errorf("cmd rank failures: got %d want 1 (err=%v)", got, err)
	}
	if lbl, err := activityMustString(cmdRank, "cmd rank", "label"); err != nil || lbl != "!café🎮" {
		return fmt.Errorf("cmd rank label: got %q want !café🎮 (err=%v)", lbl, err)
	}

	emoteCafeID := activitySHA256JSON(chA, sessA.Hex(), "rank", "emote", "twitch:cafe_1", "", -1)
	emoteCafe, err := activityFindRaw(ctx, aggregates, bson.M{"_id": emoteCafeID})
	if err != nil {
		return fmt.Errorf("emote cafe rank lookup: %w", err)
	}
	if got, err := activityMustInt64(emoteCafe, "emote cafe", "count"); err != nil || got != 3 {
		return fmt.Errorf("emote cafe count: got %d want 3 (err=%v)", got, err)
	}
	if lbl, err := activityMustString(emoteCafe, "emote cafe", "label"); err != nil || lbl != "Café🔥" {
		return fmt.Errorf("emote cafe label: got %q want Café🔥 (err=%v)", lbl, err)
	}

	actorB := activitySHA256JSON(chA, sessA.Hex(), "actor", "command", "café_cmd", "viewer-b", -1)
	actorBDoc, err := activityFindRaw(ctx, aggregates, bson.M{"_id": actorB})
	if err != nil {
		return fmt.Errorf("actor viewer-b cmd lookup: %w", err)
	}
	if lbl, err := activityMustString(actorBDoc, "actor viewer-b", "label"); err != nil || lbl != "日本語ユーザー🎮" {
		return fmt.Errorf("actor viewer-b label: got %q want 日本語ユーザー🎮 (err=%v)", lbl, err)
	}
	if f, err := activityMustInt64(actorBDoc, "actor viewer-b", "failures"); err != nil || f != 1 {
		return fmt.Errorf("actor viewer-b failures: got %d want 1 (err=%v)", f, err)
	}
	emptyActorID := activitySHA256JSON(chA, sessA.Hex(), "actor", "emote", "twitch:25", "", -1)
	if _, err := activityFindRaw(ctx, aggregates, bson.M{"_id": emptyActorID}); !errors.Is(err, mongo.ErrNoDocuments) {
		return fmt.Errorf("empty actor must not produce actor aggregate (err=%v)", err)
	}

	// Verify channel B isolation.
	sumBID := activitySHA256JSON(chB, sessB.Hex(), "summary", "", "", "", -1)
	sumB, err := activityFindRaw(ctx, aggregates, bson.M{"_id": sumBID})
	if err != nil {
		return fmt.Errorf("summary B lookup: %w", err)
	}
	if got, err := activityMustInt64(sumB, "summary B", "commands"); err != nil || got != 1 {
		return fmt.Errorf("summary B commands: got %d want 1 (err=%v)", got, err)
	}

	// 3. Cross-batch distinct chatter dedup, full replay idempotency, and partial crash recovery.
	if _, err := activities.InsertOne(ctx, activityStreamDoc("s-msg-dup", chA, sessA, base.Add(10*time.Second), 10, "message", expA, bson.M{
		"actor": "viewer-a", "actorLabel": "Viewer A",
	})); err != nil {
		return fmt.Errorf("insert cross-batch msg: %w", err)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("cross-batch pass: %w", err)
	}
	sumA, err = activityFindRaw(ctx, aggregates, bson.M{"_id": sumID})
	if err != nil {
		return err
	}
	if got, err := activityMustInt64(sumA, "summary A after batch 2", "messages"); err != nil || got != 6 {
		return fmt.Errorf("summary A messages after batch 2: got %d want 6 (err=%v)", got, err)
	}
	chart0, err = activityFindRaw(ctx, aggregates, bson.M{"_id": chart0ID})
	if err != nil {
		return err
	}
	if got, err := activityMustInt64(chart0, "chart 0 after batch 2", "chatters"); err != nil || got != 1 {
		return fmt.Errorf("chart 0 chatters must not double count across batches: got %d want 1 (err=%v)", got, err)
	}

	// Full replay of seq 2 must not double-count.
	if _, err := states.UpdateOne(ctx, bson.M{"_id": "projector-v1"}, bson.M{
		"$set": bson.M{"active": bson.M{"seq": 2, "ids": bson.A{"s-msg-dup"}}, "leaseUntil": time.Unix(0, 0).UTC()},
	}); err != nil {
		return fmt.Errorf("seed full replay: %w", err)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("full replay pass: %w", err)
	}
	sumA, err = activityFindRaw(ctx, aggregates, bson.M{"_id": sumID})
	if err != nil {
		return err
	}
	if got, err := activityMustInt64(sumA, "summary A after replay", "messages"); err != nil || got != 6 {
		return fmt.Errorf("summary A messages after replay: got %d want 6 (err=%v)", got, err)
	}

	// Partial crash recovery: summary already at lastSeq=3, chart/distinct/rank still behind.
	if _, err := activities.InsertMany(ctx, []any{
		activityStreamDoc("s-part-cmd", chA, sessA, base.Add(660*time.Second), 660, "command", expA, bson.M{"key": "recover_cmd", "label": "!recover"}),
		activityStreamDoc("s-part-msg", chA, sessA, base.Add(15*time.Second), 15, "message", expA, bson.M{"actor": "viewer-c", "actorLabel": "Viewer C"}),
	}); err != nil {
		return fmt.Errorf("seed partial recovery rows: %w", err)
	}
	if _, err := aggregates.UpdateOne(ctx, bson.M{"_id": sumID}, bson.M{
		"$inc": bson.M{"commands": 1, "messages": 1},
		"$set": bson.M{"lastSeq": 3},
	}); err != nil {
		return fmt.Errorf("pre-advance summary for partial recovery: %w", err)
	}
	if _, err := states.UpdateOne(ctx, bson.M{"_id": "projector-v1"}, bson.M{
		"$set": bson.M{"seq": 3, "active": bson.M{"seq": 3, "ids": bson.A{"s-part-cmd", "s-part-msg"}}, "leaseUntil": time.Unix(0, 0).UTC()},
	}); err != nil {
		return fmt.Errorf("seed partial recovery state: %w", err)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("partial recovery pass: %w", err)
	}
	sumA, err = activityFindRaw(ctx, aggregates, bson.M{"_id": sumID})
	if err != nil {
		return err
	}
	if m, _ := activityMustInt64(sumA, "partial summary", "messages"); m != 7 {
		return fmt.Errorf("partial recovery double-counted summary messages: got %d want 7", m)
	}
	if c, _ := activityMustInt64(sumA, "partial summary", "commands"); c != 3 {
		return fmt.Errorf("partial recovery double-counted summary commands: got %d want 3", c)
	}
	chart0, err = activityFindRaw(ctx, aggregates, bson.M{"_id": chart0ID})
	if err != nil {
		return err
	}
	if ch, err := activityMustInt64(chart0, "partial chart 0", "chatters"); err != nil || ch != 2 {
		return fmt.Errorf("partial recovery chart 0 chatters: got %d want 2 (err=%v)", ch, err)
	}
	recRankID := activitySHA256JSON(chA, sessA.Hex(), "rank", "command", "recover_cmd", "", -1)
	if recRank, err := activityFindRaw(ctx, aggregates, bson.M{"_id": recRankID}); err != nil {
		return fmt.Errorf("partial recovery rank missing: %w", err)
	} else if cnt, err := activityMustInt64(recRank, "recover_cmd", "count"); err != nil || cnt != 1 {
		return fmt.Errorf("partial recovery rank count: got %d want 1 (err=%v)", cnt, err)
	}

	// 4. Held lease must be skipped without disturbing owner or pending work.
	if _, err := activities.InsertOne(ctx, activityStreamDoc("s-leased", chA, sessA, base.Add(700*time.Second), 700, "command", expA, bson.M{"key": "leased_cmd"})); err != nil {
		return err
	}
	heldUntil := time.Now().UTC().Add(time.Minute).Truncate(time.Millisecond)
	if _, err := states.UpdateOne(ctx, bson.M{"_id": "projector-v1"}, bson.M{
		"$set": bson.M{"owner": "other-owner", "leaseUntil": heldUntil},
	}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("held lease pass: %w", err)
	}
	st, err = activityFindRaw(ctx, states, bson.M{"_id": "projector-v1"})
	if err != nil {
		return err
	}
	if own, err := activityMustString(st, "held lease state", "owner"); err != nil || own != "other-owner" {
		return fmt.Errorf("held lease owner overwritten: got %q err=%v", own, err)
	}
	leasedRow, err := activityFindRaw(ctx, activities, bson.M{"_id": "s-leased"})
	if err != nil {
		return err
	}
	if proc, err := activityMustBool(leasedRow, "s-leased", "processed"); err != nil || proc {
		return fmt.Errorf("held lease processed pending item unexpectedly")
	}

	// 5. Bounded 500-event batch cap (505 -> 500 then 5).
	if err := s.Reset(ctx); err != nil {
		return err
	}
	sessCap := bson.NewObjectID()
	batchDocs := make([]any, 505)
	for i := 0; i < 505; i++ {
		batchDocs[i] = activityStreamDoc(
			fmt.Sprintf("cap-%04d", i), chA, sessCap, base.Add(time.Duration(i)*time.Millisecond),
			float64(i%300), "command", expA, bson.M{"key": "burst", "label": "!burst"},
		)
	}
	if _, err := activities.InsertMany(ctx, batchDocs); err != nil {
		return fmt.Errorf("seed 505 batch rows: %w", err)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("cap pass 1: %w", err)
	}
	if n, err := activities.CountDocuments(ctx, bson.M{"processed": true}); err != nil || n != 500 {
		return fmt.Errorf("batch cap pass 1 processed: got %d want 500 (err=%v)", n, err)
	}
	capSumID := activitySHA256JSON(chA, sessCap.Hex(), "summary", "", "", "", -1)
	if capSum, err := activityFindRaw(ctx, aggregates, bson.M{"_id": capSumID}); err != nil {
		return fmt.Errorf("cap summary pass 1: %w", err)
	} else if c, err := activityMustInt64(capSum, "cap summary 1", "commands"); err != nil || c != 500 {
		return fmt.Errorf("cap summary commands pass 1: got %d want 500 (err=%v)", c, err)
	}
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("cap pass 2: %w", err)
	}
	if n, err := activities.CountDocuments(ctx, bson.M{"processed": true}); err != nil || n != 505 {
		return fmt.Errorf("batch cap pass 2 processed: got %d want 505 (err=%v)", n, err)
	}
	if capSum, err := activityFindRaw(ctx, aggregates, bson.M{"_id": capSumID}); err != nil {
		return fmt.Errorf("cap summary pass 2: %w", err)
	} else if c, err := activityMustInt64(capSum, "cap summary 2", "commands"); err != nil || c != 505 {
		return fmt.Errorf("cap summary commands pass 2: got %d want 505 (err=%v)", c, err)
	}

	if err := activityCheckTTLIndexes(ctx, s.DB, "stream_activity_aggregates", "expiresAt"); err != nil {
		return err
	}
	return activityCheckStreamWarm(ctx, s)
}
