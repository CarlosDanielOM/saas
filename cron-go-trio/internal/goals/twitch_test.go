package goals

import (
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestTwitchOrderingCrossingAndFinalEnd(t *testing.T) {
	now := offline().Clock.Now()
	at := func(n int) string { return doc.ISOTime(now.Add(time.Duration(n) * time.Minute)) }
	raw := bson.M{"id": "f_1", "type": "follower", "current_amount": "4", "target_amount": "5", "started_at": at(-60), "description": "  " + strings.Repeat("🎉", 42)}
	e := domain.Event{Payload: bson.M{"subscription": bson.M{"type": "channel.goal.progress"}, "event": raw}}
	o, err := parseObservation(e)
	if err != nil || o.kind != "follow" || o.description != strings.Repeat("🎉", 40) {
		t.Fatal(o, err)
	}
	first := reduce(nil, o, at(-10), "a", now)
	if !doc.Bool(first, "goals.0.seenBelow") || first["access"] != nil {
		t.Fatal(first)
	}
	o.current = 5
	if reduce(first, o, at(-9), "a", now) != nil || reduce(first, o, at(-11), "b", now) != nil {
		t.Fatal("duplicate or stale event applied")
	}
	second := reduce(first, o, at(-8), "b", now)
	if doc.String(second, "goals.0.reachedBy") != "event" || doc.Int(first, "goals.0.current") != 4 {
		t.Fatal(first, second)
	}
	o.current = 2
	o.ending = true
	last := reduce(second, o, at(-12), "c", now)
	if doc.String(last, "goals.0.eventAt") != at(-8) || doc.String(last, "goals.0.phase") != "ended" || doc.Int(last, "goals.0.current") != 2 ||
		doc.String(last, "goals.0.reachedAt") != at(-8) || reduce(last, o, at(-1), "d", now) != nil {
		t.Fatal(last)
	}
	raw["id"] = "bad.path"
	if _, err := parseObservation(e); err == nil {
		t.Fatal("Mongo path accepted")
	}
}

func TestHelixMissingAndLateCrossing(t *testing.T) {
	now := offline().Clock.Now()
	at := doc.ISOTime(now)
	prior := doc.ISOTime(now.Add(-11 * time.Minute))
	o := observation{id: "g", kind: "follow", current: 1, target: 3, startedAt: prior}
	state := reduce(nil, o, prior, "1", now)
	g := doc.Map(state, "goals.0")
	g["aboveSeenAt"], g["phase"], g["missingSince"] = prior, "missing", at
	o.current = 3
	state = reduce(state, o, at, "2", now)
	if len(visible(state, now)) != 0 || doc.String(state, "goals.0.reachedAt") != prior || doc.String(state, "goals.0.reachedBy") != "baseline" {
		t.Fatal(state)
	}
	state = reduce(state, o, doc.ISOTime(now.Add(time.Millisecond)), "3", now)
	if len(visible(state, now)) != 1 {
		t.Fatal(state)
	}
}

func TestLiveRevisionRetryAndBound(t *testing.T) {
	env := offline()
	at := doc.ISOTime(env.Clock.Now())
	o := observation{id: "g", kind: "follow", current: 1, target: 3, startedAt: at}
	calls := 0
	s := store{env: env, live: scripted{
		find: func(bson.M) (any, error) {
			calls++
			if calls == 1 {
				return nil, nil
			}
			return bson.M{"revision": calls, "state": bson.M{"access": "permission"}}, nil
		},
		insert: func(any) error { return dup() },
		update: func(f, u bson.M) (int64, error) {
			if f["revision"] != calls || doc.Int(u, "$set.revision") != int64(calls+1) || doc.String(u, "$set.state.access") != "permission" {
				t.Fatal(f, u)
			}
			if calls == 3 {
				return 1, nil
			}
			return 0, nil
		}}}
	if err := s.saveLive(t.Context(), "42", o, at, "r"); err != nil || calls != 3 {
		t.Fatal(calls, err)
	}
	if err := s.saveLive(t.Context(), "42", o, at, "r"); err == nil || calls != 15 {
		t.Fatal(calls, err)
	}
	failure := errors.New("read unavailable")
	s.live = scripted{find: func(bson.M) (any, error) { return nil, failure }}
	if err := s.saveLive(t.Context(), "42", o, at, "r"); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}
