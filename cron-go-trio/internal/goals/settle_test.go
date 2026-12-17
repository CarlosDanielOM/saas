package goals

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestCalendarAndExclusiveBounds(t *testing.T) {
	zone, err := location("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	p, err := month("2026-03", zone)
	if err != nil || p.next != "2026-04" || p.start != doc.Time("2026-03-01T05:00:00Z").UnixMilli() || p.end != doc.Time("2026-04-01T04:00:00Z").UnixMilli() {
		t.Fatalf("%+v %v", p, err)
	}
	if monthKey(p.start-1, zone) != "2026-02" || monthKey(p.end, zone) != p.next {
		t.Fatal("rollover")
	}
	bounds := doc.Map(contributionFilter("42", goal{StartsAt: p.start + 10}, p.end+1, &p), "occurredAt")
	if bounds["$gte"] != float64(p.start+10) || bounds["$lt"] != float64(p.end) || bounds["$lte"] != float64(p.end+1) {
		t.Fatal(bounds)
	}
	if _, err := month("2026-13", zone); err == nil {
		t.Fatal("invalid month")
	}
	if _, err := location("+04:00"); err == nil {
		t.Fatal("invalid zone")
	}
}

func TestMultipleMissedMonthsAndIndependentCompletion(t *testing.T) {
	env := offline()
	now := env.Clock.Now().UnixMilli()
	msg := bson.M{"type": "message", "text": "完了🎉"}
	initial := bson.M{"revision": 4, "monthlyCursors": bson.M{"g": "2026-01"}, "goals": bson.A{
		bson.M{"id": "g", "mode": "monthly", "timeZone": "UTC", "target": 10, "actions": bson.M{"completion": msg, "failure": msg}},
	}}
	user := scripted{find: func(bson.M) (any, error) { return bson.M{"plan_tier": "premium"}, nil }}
	var calls, writes int
	s := store{env: env, users: user, sets: scripted{
		find: func(bson.M) (any, error) { return initial, nil },
		update: func(f, u bson.M) (int64, error) {
			writes++
			set := doc.Map(u, "$set")
			switch writes {
			case 1:
				key := "outcomes.g:2026-01"
				if f["monthlyCursors.g"] != "2026-01" || f["goals.id"] != "g" || set["monthlyCursors.g"] != "2026-02" || doc.Get(f[key+".sequence"], "$exists") != false ||
					doc.String(set[key], "phase") != "failed" || doc.String(set[key], "actionSuppressed") != "historical_catchup" || doc.String(set[key], "actionStatus") != "none" {
					t.Fatalf("history %v %v", f, u)
				}
			case 2:
				if f["revision"] != 4 || doc.String(set["outcomes.g:2026-03"], "actionStatus") != "running" {
					t.Fatal(f, u)
				}
			case 3:
				if set["outcomes.g:2026-03.actionStatus"] != "finished" {
					t.Fatal(u)
				}
			}
			return 1, nil
		}},
		contributions: scripted{total: func(match bson.M) (int64, error) {
			if doc.Int(match, "occurredAt.$gte") == doc.Time("2026-03-01").UnixMilli() {
				return 10, nil
			}
			return 9, nil
		}},
	}
	err := s.settle(t.Context(), "42", now, func(_ context.Context, channel, scope, plan string, a Action) error {
		calls++
		if scope != "g" || a.Text != "完了🎉" {
			t.Fatal(scope, a)
		}
		return nil
	})
	if err != nil || calls != 1 || writes != 3 {
		t.Fatalf("%v %d %d", err, calls, writes)
	}
}

func TestActionLockFailedDeliveryAndReplay(t *testing.T) {
	env := offline()
	now := env.Clock.Now().UnixMilli()
	var writes, calls int
	refused := errors.New("provider declined")
	s := settlement{channel: "42", revision: 5, now: now, store: &store{env: env, sets: scripted{update: func(f, u bson.M) (int64, error) {
		writes++
		if writes == 2 {
			if f["outcomes.g.sequence"] != int32(3) || f["outcomes.g.actionStatus"] != "running" || doc.Map(u, "$set")["outcomes.g.actionStatus"] != "error" {
				t.Fatal(f, u)
			}
			return 1, nil
		}
		if f["revision"] != 5 || f["goals.id"] != "g" || f["outcomes.g.sequence"] != int32(2) || doc.String(doc.Map(u, "$set")["outcomes.g"], "actionStatus") != "running" {
			t.Fatal(f, u)
		}
		if writes > 2 {
			return 0, nil
		}
		return 1, nil
	}}, users: scripted{find: func(bson.M) (any, error) { return bson.M{"plan_tier": "pro"}, nil }}},
		deliver: func(_ context.Context, _, _, tier string, _ Action) error {
			calls++
			if tier != "pro" || writes != 1 {
				t.Fatal(tier, writes)
			}
			return refused
		}}
	prev := outcome{Phase: "completed", ActionStatus: "running", At: now - 300000, Sequence: 2}
	initial := state{Outcomes: map[string]outcome{"g": prev}, Goals: []goal{{ID: "g", Mode: "rolling", Target: 5}}}
	s.contributions = scripted{total: func(bson.M) (int64, error) { return 1, nil }}
	for _, at := range []int64{now, now + 1} {
		rows, err := s.snapshot(t.Context(), "42", initial, at)
		if err != nil {
			t.Fatal(err)
		}
		if phase := rows[0].next(at); (phase == "failed") != (at > now) {
			t.Fatal(at, phase)
		}
	}
	for range 2 {
		if err := s.claim(t.Context(), s.filter("g"), nil, "g", "g", "failed", &prev, &Action{Type: "ast"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || writes != 3 {
		t.Fatal(calls, writes)
	}
	s.sets = scripted{update: func(bson.M, bson.M) (int64, error) { return 0, refused }}
	if err := s.claim(t.Context(), s.filter("g"), nil, "g", "g", "failed", &prev, &Action{Type: "ast"}, ""); !errors.Is(err, refused) || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestLedgerCountsAndFixedLatch(t *testing.T) {
	calls := 0
	s := store{follows: scripted{count: func(f bson.M) (int64, error) {
		if f["followed_id"] != "42" || f["status"] != "active" || f["platform"] != "twitch" {
			t.Fatal(f)
		}
		calls++
		return 7, nil
	}}}
	g := goal{Mode: "current", Metric: "follows", Target: 7}
	rows, err := s.snapshot(t.Context(), "42", state{Goals: []goal{g, g}}, 100)
	if err != nil || calls != 1 || rows[0].next(100) != "completed" {
		t.Fatal(rows, calls, err)
	}
	r := progress{goal: goal{Mode: "fixed", EndsAt: 10, Target: 2}}
	if r.next(9) != "" || r.next(10) != "failed" {
		t.Fatal("deadline")
	}
	r.previous = &outcome{Phase: "failed"}
	r.current = 4
	if r.next(11) != "" {
		t.Fatal("late contribution reopened a fixed outcome")
	}
}

func TestTwitchActionSuppression(t *testing.T) {
	now := offline().Clock.Now()
	s := settlement{planTier: "free", now: now.UnixMilli()}
	action := &Action{ArmedAt: now.Add(-8 * time.Hour).UnixMilli()}
	r := rule{Type: "new_bit", Actions: actions{Completion: action, Failure: action}}
	for _, row := range []struct {
		age         time.Duration
		via, reason string
		skip        bool
	}{
		{time.Hour, "event", "plan", false}, {7 * time.Hour, "event", "historical_catchup", false}, {7 * time.Hour, "baseline", "not_seen", false}, {9 * time.Hour, "event", "", true},
	} {
		g := bson.M{"reachedAt": doc.ISOTime(now.Add(-row.age)), "reachedBy": row.via}
		_, a, reason := s.twitchAction(g, r)
		if (a == nil) != row.skip || reason != row.reason {
			t.Fatal(row, a, reason)
		}
	}
	s.planTier = "pro"
	g := bson.M{"phase": "ended", "endedAt": doc.ISOTime(now), "achieved": false}
	if phase, a, why := s.twitchAction(g, r); phase != "failed" || a == nil || why != "" {
		t.Fatal(phase, a, why)
	}
	g["aboveSeenAt"] = g["endedAt"]
	if _, a, _ := s.twitchAction(g, r); a != nil {
		t.Fatal("failed a previously reached goal")
	}
}

func TestRulesOnlySettlementPrunesAndFences(t *testing.T) {
	env := offline()
	now := env.Clock.Now()
	old := number(now.Add(-31 * 24 * time.Hour).UnixMilli())
	existing := bson.M{"at": old, "sequence": 1, "phase": "completed", "actionStatus": "finished"}
	rule := bson.M{"type": "follow", "completion": bson.M{"type": "message", "text": "🎉", "armedAt": number(now.Add(-time.Hour).UnixMilli())}}
	current := bson.M{"revision": 7, "twitchActions": bson.A{rule}, "outcomes": bson.M{"twitch:gone": existing, "twitch:existing": existing, "local:2026-01": existing}}
	live := bson.M{"state": bson.M{"goals": bson.A{
		bson.M{"id": "existing", "type": "follow", "reachedAt": doc.ISOTime(now), "reachedBy": "event"},
		bson.M{"id": "new", "type": "follow", "reachedAt": doc.ISOTime(now), "reachedBy": "event"},
	}}}
	writes, calls := 0, 0
	s := store{env: env, users: scripted{find: func(bson.M) (any, error) { return bson.M{}, nil }},
		live: scripted{find: func(f bson.M) (any, error) {
			if f["_id"] != "42:twitchgoals" {
				t.Fatal(f)
			}
			return live, nil
		}},
		sets: scripted{find: func(bson.M) (any, error) { return current, nil }, update: func(f, u bson.M) (int64, error) {
			writes++
			switch writes {
			case 1:
				unset := doc.Map(u, "$unset")
				if len(unset) != 1 || unset["outcomes.twitch:gone"] != 1 {
					t.Fatal(u)
				}
			case 2:
				if f["revision"] != 7 || f["goals.id"] != nil || doc.Get(f["outcomes.twitch:new.sequence"], "$exists") != false {
					t.Fatal(f, u)
				}
			case 3:
				if doc.Map(u, "$set")["outcomes.twitch:new.actionStatus"] != "finished" {
					t.Fatal(f, u)
				}
			}
			return 1, nil
		}}}
	err := s.settle(t.Context(), "42", now.UnixMilli(), func(_ context.Context, _, scope, _ string, a Action) error {
		calls++
		if scope != "twitch-follow" || a.Text != "🎉" {
			t.Fatal(scope, a)
		}
		return nil
	})
	if err != nil || writes != 3 || calls != 1 {
		t.Fatal(err, writes, calls)
	}
}
