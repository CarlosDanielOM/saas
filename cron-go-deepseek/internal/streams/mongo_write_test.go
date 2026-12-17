package streams

import (
	"math"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func roundTripStreamBSON(t *testing.T, value any) bson.M {
	t.Helper()
	encoded, err := bson.Marshal(value)
	if err != nil {
		t.Fatalf("bson.Marshal: %v", err)
	}
	var decoded bson.M
	if err := bson.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("bson.Unmarshal: %v", err)
	}
	return decoded
}

func TestApplyMongooseTimestampsMirrorsUpdateMiddleware(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 123_000_000, time.UTC)

	withoutSet := applyMongooseTimestamps(bson.M{
		"$addToSet": bson.M{"applied_domain_event_keys": "ev-1"},
	}, now, false)
	set := doc.Map(withoutSet, "$set")
	if set == nil || !doc.Time(set, "updated_at").Equal(now) {
		t.Fatalf("non-upsert updated_at = %#v", withoutSet)
	}
	if _, exists := withoutSet["$setOnInsert"]; exists {
		t.Fatalf("non-upsert unexpectedly added $setOnInsert: %#v", withoutSet)
	}

	withSet := applyMongooseTimestamps(bson.M{
		"$set": bson.M{"status": "live"},
	}, now, false)
	set = doc.Map(withSet, "$set")
	if doc.String(set, "status") != "live" || !doc.Time(set, "updated_at").Equal(now) {
		t.Fatalf("existing $set not preserved: %#v", withSet)
	}

	upsert := applyMongooseTimestamps(bson.M{
		"$set":         bson.M{"status": "live"},
		"$setOnInsert": bson.M{"channelID": "ch-1"},
	}, now, true)
	set = doc.Map(upsert, "$set")
	insert := doc.Map(upsert, "$setOnInsert")
	if !doc.Time(set, "updated_at").Equal(now) ||
		!doc.Time(insert, "created_at").Equal(now) ||
		doc.String(insert, "channelID") != "ch-1" {
		t.Fatalf("upsert timestamps = %#v", upsert)
	}
}

func TestJSNumberBSONMatchesNodeDriver(t *testing.T) {
	negativeZero := math.Copysign(0, -1)
	intCases := []struct {
		value float64
		want  int32
	}{
		{0, 0},
		{1, 1},
		{-42, -42},
		{math.MaxInt32, math.MaxInt32},
		{math.MinInt32, math.MinInt32},
	}
	for _, tc := range intCases {
		decoded := roundTripStreamBSON(t, bson.M{"value": jsNumberBSON(tc.value)})
		got, ok := decoded["value"].(int32)
		if !ok || got != tc.want {
			t.Fatalf("jsNumberBSON(%v) = %T(%v), want int32(%d)", tc.value, decoded["value"], decoded["value"], tc.want)
		}
	}
	doubleCases := []struct {
		value float64
		check func(float64) bool
	}{
		{1.5, func(v float64) bool { return v == 1.5 }},
		{float64(math.MaxInt32) + 1, func(v float64) bool { return v == float64(math.MaxInt32)+1 }},
		{float64(math.MinInt32) - 1, func(v float64) bool { return v == float64(math.MinInt32)-1 }},
		{negativeZero, func(v float64) bool { return v == 0 && math.Signbit(v) }},
		{math.NaN(), math.IsNaN},
		{math.Inf(1), func(v float64) bool { return math.IsInf(v, 1) }},
	}
	for _, tc := range doubleCases {
		decoded := roundTripStreamBSON(t, bson.M{"value": jsNumberBSON(tc.value)})
		got, ok := decoded["value"].(float64)
		if !ok || !tc.check(got) {
			t.Fatalf("jsNumberBSON(%v) = %T(%v), want BSON double", tc.value, decoded["value"], decoded["value"])
		}
	}
}

func TestHistoricalSessionUpdateTimestampsNumbersAndReplayShape(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 456_000_000, time.UTC)
	started := now.Add(-90 * time.Minute)
	ended := now.Add(-30 * time.Minute)
	input := HistoricalSessionInput{
		ChannelID:       "channel-é🎬",
		StreamID:        "stream-old",
		StartedAt:       started,
		EndedAt:         ended,
		Channel:         "Canal Ñandú 漢字 😀",
		DurationMinutes: 60,
	}
	decoded := roundTripStreamBSON(t, historicalSessionUpdate(input, now))
	set := doc.Map(decoded, "$set")
	insert := doc.Map(decoded, "$setOnInsert")
	if set == nil || insert == nil {
		t.Fatalf("historical update missing $set/$setOnInsert: %#v", decoded)
	}
	if !doc.Time(set, "updated_at").Equal(now) {
		t.Fatalf("updated_at = %#v, want %s", set["updated_at"], now)
	}
	if !doc.Time(insert, "created_at").Equal(now) {
		t.Fatalf("created_at = %#v, want %s", insert["created_at"], now)
	}
	if doc.String(insert, "channel") != "Canal Ñandú 漢字 😀" {
		t.Fatalf("channel = %q", doc.String(insert, "channel"))
	}
	if got, ok := insert["duration_minutes"].(int32); !ok || got != 60 {
		t.Fatalf("duration_minutes = %T(%v), want int32(60)", insert["duration_minutes"], insert["duration_minutes"])
	}
	if got, ok := insert["peak_viewers"].(int32); !ok || got != 0 {
		t.Fatalf("peak_viewers = %T(%v), want int32(0)", insert["peak_viewers"], insert["peak_viewers"])
	}
	if _, exists := decoded["$addToSet"]; exists {
		t.Fatalf("unkeyed historical update has $addToSet: %#v", decoded)
	}

	input.DurationMinutes = 1.5
	input.EventKey = "online:🎬"
	decoded = roundTripStreamBSON(t, historicalSessionUpdate(input, now))
	insert = doc.Map(decoded, "$setOnInsert")
	if got, ok := insert["duration_minutes"].(float64); !ok || got != 1.5 {
		t.Fatalf("fractional duration_minutes = %T(%v), want double 1.5", insert["duration_minutes"], insert["duration_minutes"])
	}
	addToSet := doc.Map(decoded, "$addToSet")
	if got, ok := doc.Get(addToSet, "applied_domain_event_keys").(string); !ok || got != "online:🎬" {
		t.Fatalf("event key addToSet = %#v", addToSet)
	}
}

func TestCreateLiveSessionUpdateTimestampsAndNumbers(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 789_000_000, time.UTC)
	input := CreateSessionInput{
		ChannelID:    "channel-é🎬",
		StreamID:     "stream-1",
		Channel:      "Streamer 漢字 😀",
		StartedAt:    now.Add(-time.Hour),
		FilterStatus: "live",
		EventKey:     "online:漢字",
		Now:          now,
	}
	decoded := roundTripStreamBSON(t, createLiveSessionUpdate(input))
	set := doc.Map(decoded, "$set")
	insert := doc.Map(decoded, "$setOnInsert")
	if set == nil || insert == nil {
		t.Fatalf("create update missing $set/$setOnInsert: %#v", decoded)
	}
	if !doc.Time(set, "updated_at").Equal(now) || !doc.Time(set, "last_seen_live_at").Equal(now) {
		t.Fatalf("create timestamps = %#v", set)
	}
	if !doc.Time(insert, "created_at").Equal(now) || !doc.Time(insert, "started_at").Equal(now.Add(-time.Hour)) {
		t.Fatalf("create insert timestamps = %#v", insert)
	}
	for _, field := range []string{"peak_viewers", "average_viewers", "sample_count", "sample_total_viewers", "duration_minutes", "follows", "subs", "bits", "donations", "messages", "commands"} {
		if got, ok := insert[field].(int32); !ok || got != 0 {
			t.Fatalf("%s = %T(%v), want int32(0)", field, insert[field], insert[field])
		}
	}
	if got, ok := set["consecutive_offline_checks"].(int32); !ok || got != 0 {
		t.Fatalf("consecutive_offline_checks = %T(%v), want int32(0)", set["consecutive_offline_checks"], set["consecutive_offline_checks"])
	}
	if got := doc.Map(decoded, "$unset"); got == nil || len(got) != 1 {
		t.Fatalf("$unset = %#v", decoded["$unset"])
	}
	addToSet := doc.Map(decoded, "$addToSet")
	if got, ok := doc.Get(addToSet, "applied_domain_event_keys").(string); !ok || got != "online:漢字" {
		t.Fatalf("event key addToSet = %#v", addToSet)
	}

	input.EventKey = ""
	unkeyed := createLiveSessionUpdate(input)
	if _, exists := unkeyed["$addToSet"]; exists {
		t.Fatalf("unkeyed create has $addToSet: %#v", unkeyed)
	}
}

func TestSessionUpdateBuildersApplyTimestampsAndNodeNumbers(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	started := now.Add(-90 * time.Minute)
	ended := now.Add(-30 * time.Minute)
	session := &Session{ID: bson.NewObjectID(), StartedAt: started, StreamID: "stream-1"}

	closed := roundTripStreamBSON(t, closedOnlineReceiptUpdate("streamer", "ev:1", false, now))
	closedSet := doc.Map(closed, "$set")
	if closedSet == nil || len(closedSet) != 1 || !doc.Time(closedSet, "updated_at").Equal(now) {
		t.Fatalf("non-recovering closed update = %#v", closed)
	}
	recovered := roundTripStreamBSON(t, closedOnlineReceiptUpdate("streamer-🎬", "ev:2", true, now))
	recoveredSet := doc.Map(recovered, "$set")
	if doc.String(recoveredSet, "channel") != "streamer-🎬" || doc.String(recoveredSet, "status") != "live" ||
		!doc.Time(recoveredSet, "updated_at").Equal(now) || doc.Map(recovered, "$unset") == nil {
		t.Fatalf("recovering closed update = %#v", recovered)
	}

	touched := roundTripStreamBSON(t, touchLiveSessionUpdate("streamer", "ev:3", now))
	touchSet := doc.Map(touched, "$set")
	if !doc.Time(touchSet, "updated_at").Equal(now) || doc.String(touchSet, "status") != "live" {
		t.Fatalf("touch update = %#v", touched)
	}

	orphaned := roundTripStreamBSON(t, orphanLiveSessionUpdate(session, ended, now))
	orphanSet := doc.Map(orphaned, "$set")
	if doc.String(orphanSet, "status") != "orphaned" ||
		orphanSet["duration_minutes"] != int32(60) ||
		!doc.Time(orphanSet, "updated_at").Equal(now) {
		t.Fatalf("orphan update = %#v", orphanSet)
	}

	offline := roundTripStreamBSON(t, markSessionOfflineUpdate(session, ended, "offline:1", now))
	offlineSet := doc.Map(offline, "$set")
	if doc.String(offlineSet, "status") != "offline" ||
		offlineSet["duration_minutes"] != int32(60) ||
		!doc.Time(offlineSet, "updated_at").Equal(now) {
		t.Fatalf("offline update = %#v", offlineSet)
	}

	inc := roundTripStreamBSON(t, incrementSessionUpdate("bits", 42, "bits:1", now))
	incSet := doc.Map(inc, "$inc")
	incUpdateSet := doc.Map(inc, "$set")
	if incSet["bits"] != int32(42) || !doc.Time(incUpdateSet, "updated_at").Equal(now) {
		t.Fatalf("metric increment = %#v", inc)
	}
	incFraction := roundTripStreamBSON(t, incrementSessionUpdate("donations", 1.5, "", now))
	if got := doc.Map(incFraction, "$inc")["donations"]; got != float64(1.5) {
		t.Fatalf("fractional increment = %T(%v)", got, got)
	}

	tracking := roundTripStreamBSON(t, timelineTrackingUpdate(ended, now))
	if !doc.Time(doc.Map(tracking, "$set"), "updated_at").Equal(now) ||
		!doc.Time(doc.Map(tracking, "$min"), "chat_tracking_started_at").Equal(ended) {
		t.Fatalf("tracking update = %#v", tracking)
	}

	snapshot := roundTripStreamBSON(t, viewerSnapshotDocument(ViewerSnapshot{
		ChannelID: "ch", SessionID: session.ID, StreamID: "s", CapturedAt: ended,
		Viewers: 42, Title: "T", GameName: "G", Messages: 3, Commands: 1,
	}, now))
	if snapshot["viewers"] != int32(42) || snapshot["messages"] != int32(3) ||
		!doc.Time(snapshot, "created_at").Equal(now) || !doc.Time(snapshot, "updated_at").Equal(now) {
		t.Fatalf("viewer snapshot = %#v", snapshot)
	}

	sample := roundTripStreamBSON(t, liveSessionSampleUpdate(SampleUpdate{
		SessionID: session.ID, SessionStreamID: "s", LiveStreamID: "s2",
		SampleCount: 2, SampleTotal: 100, Average: 50, Peak: 60, CapturedAt: ended,
	}, now))
	sampleSet := doc.Map(sample, "$set")
	if sampleSet["sample_count"] != int32(2) || sampleSet["sample_total_viewers"] != int32(100) ||
		sampleSet["average_viewers"] != int32(50) || sampleSet["peak_viewers"] != int32(60) ||
		!doc.Time(sampleSet, "updated_at").Equal(now) {
		t.Fatalf("sample update = %#v", sampleSet)
	}

	checks := roundTripStreamBSON(t, offlineChecksUpdate(now))
	if doc.Map(checks, "$inc")["consecutive_offline_checks"] != int32(1) ||
		!doc.Time(doc.Map(checks, "$set"), "updated_at").Equal(now) {
		t.Fatalf("offline checks update = %#v", checks)
	}

	closedSnapshot := roundTripStreamBSON(t, closeSnapshotSessionUpdate(session, ended))
	closedSnapshotSet := doc.Map(closedSnapshot, "$set")
	if closedSnapshotSet["duration_minutes"] != int32(60) ||
		!doc.Time(closedSnapshotSet, "updated_at").Equal(ended) {
		t.Fatalf("snapshot close update = %#v", closedSnapshotSet)
	}
}
