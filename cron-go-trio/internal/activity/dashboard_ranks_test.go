package activity

import (
	"reflect"
	"testing"
	"time"

	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func dashboardRankDoc(t *testing.T, d bson.D) bson.Raw {
	t.Helper()
	data, err := bson.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return bson.Raw(data)
}

func TestDashboardRanksEmpty(t *testing.T) {
	empty, err := loadDashboardRanks(t.Context(), nil, nil, time.Time{})
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty request = %v, %v", empty, err)
	}
	var r dashboardRanks
	if r.size() != 0 || !r.minExpiry().IsZero() {
		t.Fatal("empty channel has cached keys or an expiry")
	}
	now := time.Date(2026, 3, 1, 0, 0, 0, 123000000, time.UTC)
	raw := dashboardRankDoc(t, r.payload(now, unavailableCatalog(), false, true))
	for _, period := range []string{"7", "30"} {
		doc := raw.Lookup(period).Document()
		for _, field := range []string{"streamerEmotes", "streamerEmoteUses", "coverageStartedAt"} {
			if doc.Lookup(field).Type != bson.TypeNull {
				t.Errorf("%s.%s must be null", period, field)
			}
		}
		for _, field := range []string{"commands", "emotes"} {
			items, err := doc.Lookup(field).Array().Values()
			if err != nil || len(items) != 0 {
				t.Errorf("%s.%s = %v, %v", period, field, items, err)
			}
		}
		if doc.Lookup("commandRuns").Int32() != 0 || doc.Lookup("emoteUses").Int32() != 0 ||
			doc.Lookup("pending").Boolean() != (period == "30") || doc.Lookup("to").DateTime() != now.UnixMilli() {
			t.Errorf("unexpected empty period: %s", doc)
		}
	}
	ready := dashboardRankDoc(t, r.payload(now, EmoteCatalog{Status: "ready"}, false, false))
	if ready.Lookup("7", "streamerEmotes").Type != bson.TypeArray || ready.Lookup("7", "streamerEmoteUses").Int32() != 0 {
		t.Fatalf("ready empty catalog: %s", ready)
	}
}

func TestDashboardRanksWindowLabelsAndCoverage(t *testing.T) {
	// Local time is still February, but the UTC day is March 1.
	now := time.Date(2026, 2, 28, 17, 0, 0, 123000000, time.FixedZone("west", -7*3600))
	month := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	week := time.Date(2026, 2, 23, 0, 0, 0, 0, time.UTC)
	exp := now.Add(day)
	rig := wt.New(t)
	cmds := rig.Script(t, wt.Find(CollDaily,
		bson.M{"channelID": "1", "day": month, "kind": "command", "key": "twitch:1", "label": "", "count": int64(10), "expiresAt": exp},
		bson.M{"channelID": "1", "day": month, "kind": "coverage", "firstAt": month.Add(time.Hour), "expiresAt": exp},
		bson.M{"channelID": "1", "day": week, "kind": "command", "key": "twitch:1", "label": "!漢🦊", "count": 2.0, "expiresAt": exp},
		bson.M{"channelID": "1", "day": week, "kind": "coverage", "firstAt": week.Add(time.Millisecond), "expiresAt": exp},
	), wt.Find(CollDaily), wt.Fail("find", CollDaily))
	db, err := DB(rig.Ctx, rig.Env, "dashboard-activity")
	if err != nil {
		t.Fatal(err)
	}
	ranks, err := loadDashboardRanks(rig.Ctx, db, []string{"1", "1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	filter := cmds[0].Lookup("filter").Document()
	if filter.Lookup("day", "$gte").DateTime() != month.UnixMilli() || filter.Lookup("day", "$lte").DateTime() != now.UnixMilli() ||
		filter.Lookup("expiresAt", "$gt").DateTime() != now.UnixMilli() || cmds[0].Lookup("sort", "day").AsInt64() != 1 {
		t.Fatalf("wrong daily read: %s", cmds[0])
	}
	r := ranks["1"]
	r.addToday(&dailyChange{kind: "command", key: "twitch:1", label: "renamed", count: 3, expiresAt: exp})
	r.addToday(&dailyChange{kind: "coverage", firstAt: now, expiresAt: exp.Add(-time.Hour)})
	r.addToday(&dailyChange{kind: "emote", key: "twitch:1", label: "😺", count: 1 << 32, expiresAt: exp})
	if r.size() != 2 || !r.minExpiry().Equal(exp.Add(-time.Hour)) {
		t.Fatalf("size=%d expiry=%v", r.size(), r.minExpiry())
	}

	raw := dashboardRankDoc(t, r.payload(now, EmoteCatalog{Status: "ready"}, true, false))
	for _, tc := range []struct {
		period      string
		days        int32
		from, first time.Time
		label       string
		count       int32
	}{
		{"7", 7, week, week.Add(time.Millisecond), "!漢🦊", 5},
		{"30", 30, month, month.Add(time.Hour), "", 15},
	} {
		doc := raw.Lookup(tc.period).Document()
		if doc.Lookup("days").Int32() != tc.days || doc.Lookup("from").DateTime() != tc.from.UnixMilli() ||
			doc.Lookup("coverageStartedAt").DateTime() != tc.first.UnixMilli() || doc.Lookup("to").DateTime() != now.UnixMilli() ||
			doc.Lookup("pending").Boolean() != (tc.days == 7) {
			t.Errorf("wrong UTC window: %s", doc)
		}
		cmd := doc.Lookup("commands", "0").Document()
		if cmd.Lookup("key").StringValue() != "twitch:1" || cmd.Lookup("label").StringValue() != tc.label ||
			cmd.Lookup("count").Int32() != tc.count || doc.Lookup("commandRuns").Int32() != tc.count ||
			doc.Lookup("emoteUses").Double() != 1<<32 {
			t.Errorf("unexpected merged scores: %s", doc)
		}
	}
	empty, err := loadDashboardRanks(rig.Ctx, db, []string{"1"}, now.Add(day))
	if err != nil || empty["1"] == nil || empty["1"].size() != 0 || !empty["1"].minExpiry().IsZero() ||
		cmds[1].Lookup("filter", "day", "$gte").DateTime() != month.Add(day).UnixMilli() {
		t.Fatalf("next day's empty channel = %v, %v", empty, err)
	}
	if failed, err := loadDashboardRanks(rig.Ctx, db, []string{"1"}, now); err == nil || failed != nil {
		t.Fatalf("read failed but returned %v, %v", failed, err)
	}
}

func TestDashboardRanksTopFiveAndCatalogChanges(t *testing.T) {
	var r dashboardRanks
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	add := func(id string, count float64) {
		r.addToday(&dailyChange{kind: "emote", key: "twitch:" + id, label: "same", count: count, expiresAt: now.Add(day)})
	}
	for _, id := range []string{"z", "f", "e", "d", "c", "b", "a"} {
		add(id, 10)
	}
	add("z", 1) // Enters from outside the five.
	add("d", 3) // Moves from fifth to first.
	add("d", 1) // Stays first without a duplicate.
	r.add(&dailyChange{kind: "emote", key: "twitch:old", label: "old", count: 40, expiresAt: now.Add(day)}, false)
	want := bson.A{}
	for i, id := range []string{"d", "z", "a", "b", "c"} {
		count := []int32{14, 11, 10, 10, 10}[i]
		want = append(want, bson.D{{Key: "key", Value: "twitch:" + id}, {Key: "label", Value: "same"}, {Key: "count", Value: count}})
	}
	if got := r.emotes.week.list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("top five = %v, want %v", got, want)
	}
	checked := ISO(now.Add(-day))
	cat := EmoteCatalog{Status: "stale", CheckedAt: &checked, Emotes: []CatalogEmote{{ID: "f"}, {ID: "f"}, {ID: "old"}}}
	raw := dashboardRankDoc(t, r.payload(now, cat, false, false))
	if raw.Lookup("7", "emoteUses").Int32() != 75 || raw.Lookup("30", "emoteUses").Int32() != 115 ||
		raw.Lookup("7", "streamerEmoteUses").Int32() != 10 || raw.Lookup("30", "streamerEmoteUses").Int32() != 50 ||
		raw.Lookup("7", "streamerEmotes", "0", "key").StringValue() != "twitch:f" ||
		raw.Lookup("30", "streamerEmotes", "0", "key").StringValue() != "twitch:old" ||
		raw.Lookup("7", "emoteCatalog", "checkedAt").StringValue() != checked {
		t.Fatalf("wrong ownership or totals: %s", raw)
	}
	cat.Emotes = []CatalogEmote{{ID: "d"}}
	changed := dashboardRankDoc(t, r.payload(now, cat, false, false))
	if changed.Lookup("30", "streamerEmoteUses").Int32() != 14 || changed.Lookup("7", "emoteUses").Int32() != 75 {
		t.Fatalf("catalog refresh changed global ranks or kept stale ownership: %s", changed)
	}
}
