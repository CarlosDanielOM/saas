package defense

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestIdentityAndLogReplay(t *testing.T) {
	ch, event := "波🌊<&>", "José\u2028\u2029\\u2028"
	want := sha256.Sum256([]byte("[\"波🌊<&>\",\"José\u2028\u2029\\\\u2028\",\"ban\"]"))
	if got := ActionID(ch, event); got != hex.EncodeToString(want[:]) || got == ActionID(ch, event, "announcement") {
		t.Fatal(got)
	}
	state := M{"channelID": ch, "modeStartedAt": float64(1700000000000)}
	first := logID(state)
	digest := sha256.Sum256([]byte(`["follow-defense-state","波🌊<&>",["legacy",1700000000000]]`))
	if first != bson.ObjectID(digest[:12]) {
		t.Fatal(first)
	}
	state["lastUpdatedAt"] = 42
	if logID(state) != first {
		t.Fatal("mutable metadata changed identity")
	}
	state["version"] = "v1"
	second := logID(state)
	if first == second {
		t.Fatal("version collision")
	}
	state["modeStartedAt"] = 1
	if logID(state) != second {
		t.Fatal("time replaced version")
	}
	state["version"] = "v2"
	if logID(state) == second {
		t.Fatal("manual rewrite collided")
	}
}

func TestDurableReplay(t *testing.T) {
	now := int64(1700000000000)
	e := domain.Event{Source: "twitch-eventsub", Type: "channel.follow.received", Topic: "channel", SchemaVersion: 1,
		Metadata: M{"durableDefenseHandled": true}, ChannelID: "11", EventKey: "follow:🌊", OccurredAt: time.UnixMilli(now - 999), JournaledAt: time.UnixMilli(now - 500),
		Payload: M{"event": M{"user_id": "12", "user_name": "日本語🦊", "broadcaster_user_name": "Árbol"}}}
	f, err := payload(e)
	if err != nil || f["followerName"] != "日本語🦊" || f["receivedAt"] != now-500 || f["channelName"] != "Árbol" {
		t.Fatal(f, err)
	}
	var recorded, applied int
	fail := errors.New("wave enqueue interrupted")
	record := func(ctx context.Context, row M) (M, error) {
		recorded++
		if row["moderationExpiresAt"] != nil {
			t.Fatal("replay mutated the input")
		}
		return M{"_id": "raid"}, nil
	}
	apply := func(ctx context.Context, row, session M) error {
		applied++
		if session["_id"] != "raid" || row["moderationExpiresAt"] != e.OccurredAt.UnixMilli()+maxAge {
			t.Fatal(row, session)
		}
		if applied == 1 {
			return fail
		}
		return nil
	}
	run := func() error { return replay(t.Context(), f, func() int64 { return now }, record, apply) }
	if !errors.Is(run(), fail) || run() != nil {
		t.Fatal("retry did not complete")
	}
	now = e.OccurredAt.UnixMilli() + maxAge
	if run() != nil || recorded != 3 || applied != 2 {
		t.Fatal("expired event must update only history")
	}
	now = e.OccurredAt.UnixMilli() - 1
	if run() != nil || recorded != 3 || applied != 2 {
		t.Fatal("future event touched history")
	}
	e.Metadata["durableDefenseHandled"] = false
	if p, err := payload(e); p != nil || err != nil {
		t.Fatal(p, err)
	}
	e.Metadata["durableDefenseHandled"] = true
	e.Type = "channel.raid.received"
	if _, err := payload(e); err == nil {
		t.Fatal("missing raider accepted")
	}
	e.Payload = M{"event": M{"from_broadcaster_user_id": "21", "viewers": "203", "from_broadcaster_user_name": "雪"}}
	p, err := payload(e)
	if err != nil || p["expiresAt"] != e.OccurredAt.UnixMilli()+300000 || p["raidViewers"] != float64(203) || p["raiderChannelName"] != "雪" {
		t.Fatal(p, err)
	}
}

func TestAutomaticAndManualAdmission(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	f := M{"channelID": "c", "eventID": "e", "followerID": "v", "followedAt": doc.ISOTime(now.Add(-time.Minute)), "moderationExpiresAt": now.UnixMilli()}
	if a, err := banAction(f, attackReason, now, nil, true); err != nil || a != nil {
		t.Fatal("expired automatic ban")
	}
	authorized := now.Add(-time.Second).UnixMilli()
	a, err := banAction(f, attackReason, now, &authorized, true)
	if err != nil || a["authorization"] != "manual" || a["nextAttemptAt"] != now || date(a["authorizedAt"]).UnixMilli() != authorized {
		t.Fatal(a, err)
	}
	if disabled(a, nil, authorized-1) || !disabled(a, nil, authorized) || !disabled(a, M{"attackModeEnabled": false}, 0) {
		t.Fatal("manual cancellation fence")
	}
	f["followedAt"] = doc.ISOTime(now)
	if late, _ := banAction(f, attackReason, now, &authorized, true); late != nil {
		t.Fatal("follow after command admitted")
	}
	b, err := banAction(f, attackReason, now, nil, true)
	if err != nil || a["_id"] != b["_id"] || b["nextAttemptAt"] != now.Add(2*time.Second) || b["expiresAt"] != now.Add(time.Hour) || b["purgeAt"] != now.Add(7*day) {
		t.Fatal(b, err)
	}
	b["mode"] = "protection"
	if !disabled(b, nil, 0) {
		t.Fatal("automatic protection ban accepted")
	}
	raw, err := bson.Marshal(insertAction(b, now))
	if err != nil {
		t.Fatal(err)
	}
	row := bson.Raw(raw)
	if row.Lookup("$setOnInsert", "attempts").Type != bson.TypeInt32 || row.Lookup("$setOnInsert", "expiresAt").Type != bson.TypeDateTime {
		t.Fatal("incompatible BSON")
	}
}

func TestThresholdsAndRaidProtection(t *testing.T) {
	p := normalize("channel", "", M{"silentThresholdX": 0, "attackThreshold": "broken", "language": "es"})
	if integer(p["silentThresholdX"]) != 10 || integer(p["attackThreshold"]) != 500 {
		t.Fatal(p)
	}
	for _, test := range []struct {
		d            detection
		mode, reason string
	}{
		{detection{recent: 9, fresh: true, threshold: 500}, "", ""},
		{detection{recent: 10, fresh: true, threshold: 500}, "silent", "silent_threshold"},
		{detection{recent: 10, wave: 105, fresh: true, threshold: 500}, "protection", "sustained_protection_threshold"},
		{detection{recent: 100, wave: 500, fresh: true, threshold: 500}, "attack", "sustained_attack_threshold"},
		{detection{recent: 500, fresh: true, threshold: 500}, "attack", "attack_threshold"},
		{detection{recent: 500, fresh: true, threshold: 500, raidProtected: true, marker: true}, "protection", "raid_protection_tracking"},
		{detection{recent: 500, fresh: true, threshold: math.Inf(1)}, "protection", "protection_threshold"},
		{detection{recent: 500, threshold: 500}, "", ""},
	} {
		if m, r := test.d.candidate(p); m != test.mode || r != test.reason {
			t.Errorf("%+v => %q %q", test.d, m, r)
		}
	}
}

func TestBaselineExclusionsAndCoverage(t *testing.T) {
	now := time.Date(2026, 1, 31, 0, 1, 0, 0, time.UTC)
	var days []M
	for i := 1; i <= 7; i++ {
		days = append(days, M{"_id": fmt.Sprintf("2026-01-%02d", i), "follows": 100})
	}
	streams := []M{{"_id": "2026-01-07", "count": 3, "follows": 901}}
	attacks := []M{{"_id": "2026-01-31"}, {"_id": "2026-01-09"}, {"_id": "2026-01-09"}}
	b := calculateBaseline(days, streams, attacks, now)
	if b["sampleDays"] != 7 || b["excludedDays"] != 1 || num(b["averageDaily"]) != 901.0/29 || num(b["attackThreshold"]) != 601 {
		t.Fatal(b)
	}
	attacks = append(attacks, M{"_id": "2026-01-07"})
	b = calculateBaseline(days, streams, attacks, now)
	if b["sampleDays"] != 6 || num(b["streamCount"]) != 0 || b["attackThreshold"] != nil {
		t.Fatal(b)
	}
	if !strings.Contains(summaryMessage(12345, "es", nil), "12.345 follows adicionales") {
		t.Fatal("wrong grouping")
	}
}
