package widgets

import (
	"errors"
	"testing"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func bitsFixture() (*memoryStore, domain.Event) {
	m := testChannel("idle")
	rule := func(kind, role string, n int) bson.M {
		return bson.M{"event": bitsEvent, "enabled": true, "minBits": 30, "maxBits": 30, "action": bson.M{"type": kind, "role": role, "amount": n}}
	}
	m.row["eventSettings"] = bson.M{"enabled": true, "active": true, "activeSince": 1000, "rules": bson.A{rule("set-win-target", "current", 2), rule("add-win-target", "both", 3), rule("remove-wins", "killer", 1)}}
	m.row["eventReceipts"] = bson.A{bson.M{"at": -86400000, "key": "expired"}}
	doc.Map(m.row, "state.wins")["killer"] = 4
	event := domain.Event{Source: "twitch-eventsub", Type: bitsEvent, ChannelID: "42", Topic: "channel", SchemaVersion: 1, EventKey: "event", OccurredAt: time.UnixMilli(1000), JournaledAt: time.UnixMilli(1001), Payload: bson.M{"event": bson.M{"bits": 30}}}
	return m, event
}

func TestBitsCASAndReplay(t *testing.T) {
	m, e := bitsFixture()
	clock := func() float64 { return 301000 }
	m.before = func(row bson.M) {
		if m.updates == 1 {
			row["revision"] = 5
		}
	}
	for range 2 {
		if err := applyEvent(t.Context(), m, e, clock, first); err != nil {
			t.Fatal(err)
		}
	}
	if m.updates != 2 || doc.Int(m.row, "revision") != 6 || doc.Int(m.row, "state.wins.killer") != 1 || doc.Int(m.row, "state.config.targets.killer") != 5 || doc.Int(m.row, "state.config.targets.survivor") != 7 {
		t.Fatal(m.row)
	}
	if len(doc.Array(m.row, "eventReceipts")) != 1 || doc.String(m.row, "eventReceipts.0.key") != "event" || m.lastFilter["eventSettings.active"] != true || m.lastFilter["eventSettings.enabled"] != true {
		t.Fatal(m.row, m.lastFilter)
	}
	m, e = bitsFixture()
	m.before = func(row bson.M) { doc.Map(row, "eventSettings")["active"] = false; row["revision"] = 5 }
	if err := applyEvent(t.Context(), m, e, clock, first); err != nil || m.updates != 1 || doc.Int(m.row, "state.wins.killer") != 4 {
		t.Fatal(err, m.row)
	}
	m, e = bitsFixture()
	m.before = func(row bson.M) { row["revision"] = int(doc.Int(row, "revision")) + 1 }
	if err := applyEvent(t.Context(), m, e, clock, first); err == nil || m.updates != 20 {
		t.Fatal(err, m.updates)
	}
	m.fail = errors.New("write")
	if err := applyEvent(t.Context(), m, e, clock, first); !errors.Is(err, m.fail) {
		t.Fatal(err)
	}
}

func TestSuppressedBitsActions(t *testing.T) {
	for _, scenario := range []string{"test", "inactive", "stale", "reactivated", "free", "fractional", "string", "under", "over"} {
		t.Run(scenario, func(t *testing.T) {
			m, e := bitsFixture()
			now := float64(2000)
			settings := doc.Map(m.row, "eventSettings")
			switch scenario {
			case "test":
				e.Source = "twitch-eventsub-test"
			case "inactive":
				settings["active"] = false
			case "stale":
				now = 301001
			case "reactivated":
				settings["activeSince"] = 1001
			case "free":
				m.free = true
			case "fractional":
				doc.Map(e.Payload, "event")["bits"] = 30.1
			case "string":
				doc.Map(e.Payload, "event")["bits"] = "30"
			case "under":
				doc.Map(e.Payload, "event")["bits"] = 29
			case "over":
				doc.Map(e.Payload, "event")["bits"] = 31
			}
			if err := applyEvent(t.Context(), m, e, func() float64 { return now }, first); err != nil || m.updates != 0 {
				t.Fatal(err, m.updates)
			}
		})
	}
}

func TestMiniWheelAndFallback(t *testing.T) {
	state := doc.Map(testChannel("reveal").row, "state")
	run, cfg := doc.Map(state, "run"), doc.Map(state, "config")
	ids := perks["killer"]
	run["perkCount"] = 1
	cfg["excludedIds"] = ids[3:]
	cfg["subWheels"] = bson.A{bson.M{"id": "mini", "role": "killer", "copies": 1, "weight": 4, "perkIds": ids[:2]}}
	cfg["perkTuning"] = bson.M{ids[1]: bson.M{"copies": 2, "weight": 3}}
	last := func(n int) int { return n - 1 }
	if _, err := settle(state, 1000, last); err != nil || doc.String(run, "draw.itemId") != "wheel:mini" || doc.Int(state, "nextAt") != 5000 {
		t.Fatal(err, state)
	}
	if changed, _ := settle(state, 4999, last); changed {
		t.Fatal("early settlement")
	}
	if _, err := settle(state, 5000, last); err != nil || state["phase"] != "perk-result" || len(doc.Array(run, "perkIds")) != 0 {
		t.Fatal(err, state)
	}
	alt := doc.Map(doc.Clone(state))
	doc.Map(alt, "config")["excludedIds"] = append(append([]string{}, ids[3:]...), ids[:2]...)
	if _, err := settle(alt, 8000, last); err != nil || doc.String(alt, "run.draw.itemId") != ids[2] || doc.Get(alt, "run.draw.wheelId") != nil {
		t.Fatal(err, alt)
	}
	if _, err := settle(state, 8000, func(n int) int {
		if n != 7 {
			t.Fatal(n)
		}
		return 6
	}); err != nil || doc.String(run, "draw.wheelId") != "mini" || doc.String(run, "draw.itemId") != ids[1] || len(doc.Array(run, "draw.poolIds")) != 3 {
		t.Fatal(err, state)
	}
	for _, at := range []float64{12000, 15000} {
		if _, err := settle(state, at, first); err != nil {
			t.Fatal(err)
		}
	}
	if state["phase"] != "complete" || doc.String(state, "loadouts.killer.perkIds.0") != ids[1] {
		t.Fatal(state)
	}
}

func TestPerkRulesRespectRoleAndFourPerkFloor(t *testing.T) {
	m, e := bitsFixture()
	state := doc.Map(m.row, "state")
	cfg := doc.Map(state, "config")
	ids := perks["survivor"]
	cfg["excludedIds"] = ids[5:]
	cfg["perkTuning"] = bson.M{ids[0]: bson.M{"copies": 4, "weight": 7}}
	changePerks(cfg, "survivor", false, 20, nil, first)
	if len(enabledPerks(cfg, "survivor")) != 4 || tuning(cfg, ids[0]).copies != 1 {
		t.Fatal(cfg)
	}
	chosen := bson.A{ids[0]}
	rule := bson.M{"event": bitsEvent, "minBits": 1, "enabled": true, "action": bson.M{"type": "add-perks", "role": "current", "amount": 3, "perkIds": chosen}}
	if _, err := applyRules(state, []any{rule, rule}, e, first); err != nil {
		t.Fatal(err)
	}
	cfg = doc.Map(state, "config")
	tuned := tuning(cfg, ids[0])
	if tuned.weight != 7 || tuned.copies != 5 || len(enabledPerks(cfg, "survivor")) != 5 {
		t.Fatal(tuned)
	}
}

func TestFrozenSequenceAndStandaloneDraws(t *testing.T) {
	for _, tc := range []struct {
		phase, operation string
		poll, perks      bool
		count            int
		want             string
	}{
		{"character-result", "challenge", false, true, 1, "perk-spin"},
		{"character-result", "challenge", false, false, 1, "complete"},
		{"character-result", "characters", true, true, 4, "complete"},
		{"character-result", "challenge", true, false, 0, "poll-starting"},
		{"reveal", "poll", true, true, 2, "complete"},
		{"reveal", "challenge", true, false, 2, "complete"},
		{"reveal", "challenge", true, true, 0, "complete"},
		{"perk-spin", "perks", true, true, 1, "complete"},
	} {
		state := doc.Map(testChannel(tc.phase).row, "state")
		run := doc.Map(state, "run")
		run["sequence"] = bson.M{"poll": tc.poll, "perks": tc.perks}
		run["operation"], run["perkCount"] = tc.operation, tc.count
		run["draw"] = bson.M{"itemId": perks["killer"][0]}
		if changed, err := settle(state, 1000, first); err != nil || !changed || state["phase"] != tc.want {
			t.Fatal(tc, err, state)
		}
		if tc.want == "complete" && state["nextAt"] != nil {
			t.Fatal("completion still scheduled")
		}
	}
}
