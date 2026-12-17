package overlays

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	start  = "2026-02-01T10:00:00.000Z"
	middle = "2026-02-01T10:01:00.123456Z"
	end    = "2026-02-01T10:02:00.000Z"
)

func TestPredictionLocksTerminalAndPrivacy(t *testing.T) {
	raw := bson.M{"id": "prediction", "title": strings.Repeat("🃏", 200), "started_at": start, "locks_at": middle, "locked_at": middle, "ended_at": end, "status": "resolved", "winning_outcome_id": "b", "outcomes": bson.A{
		bson.M{"id": "a", "title": "Å", "users": 1, "channel_points": 3, "top_predictors": bson.A{"private"}, "color": "pink"},
		bson.M{"id": "b", "title": "🎯", "users": 2, "channel_points": 5, "color": "unknown"}}}
	parse := func(suffix, at, id string) bson.M {
		next, err := ParseInteraction("channel.prediction."+suffix, raw, at, id)
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	active := parse("progress", middle, "a")
	if active["kind"] != "prediction" || active["receipt"] != "a" || active["occurredAt"] != middle ||
		active["revision"] != 0 || doc.Get(active, "choices.0.top_predictors") != nil {
		t.Fatal("invalid public snapshot", active)
	}
	locked := parse("lock", start, "b")
	old := reduceInteraction(nil, active)
	old = reduceInteraction(old, locked)
	if doc.Int(old, "revision") != 2 || old["phase"] != "locked" || old["deadline"] != nil || doc.Get(old, "choices.0.top_predictors") != nil || doc.String(old, "choices.1.color") != "blue" {
		t.Fatal(old)
	}
	if reduceInteraction(old, active) != nil || reduceInteraction(old, locked) != nil {
		t.Fatal("reopened locked prediction")
	}
	old = reduceInteraction(old, parse("end", end, "c"))
	if old["winnerId"] != "b" || reduceInteraction(old, locked) != nil {
		t.Fatal(old)
	}
	raw["ended_at"] = middle
	again := reduceInteraction(old, parse("end", end, "d"))
	if again["endedAt"] != end || doc.Int(again, "revision") != 4 {
		t.Fatal(again)
	}
	raw["winning_outcome_id"] = "unknown"
	if _, err := ParseInteraction("channel.prediction.end", raw, end, "e"); err == nil {
		t.Fatal("accepted foreign winner")
	}
	if err := Interactions(t.Context(), nil, domain.Event{ChannelID: "42", Source: "twitch-eventsub-test"}); err != nil {
		t.Fatal(err)
	}
}

func TestPollSnapshotValidationAndOrdering(t *testing.T) {
	a, b := bson.M{"id": "1", "title": "A"}, bson.M{"id": "2", "title": "B"}
	raw := bson.M{"id": "poll", "title": "¿Qué?", "started_at": start, "ends_at": end, "choices": bson.A{a, b}}
	first, err := ParseInteraction("channel.poll.begin", raw, middle, "r1")
	if err != nil || doc.Int(first, "choices.0.votes") != 0 || first["deadline"] != end {
		t.Fatal(err, first)
	}
	a["votes"], b["votes"], b["channel_points_votes"] = 1, 2, 3
	if _, err = ParseInteraction("channel.poll.progress", raw, middle, "r2"); err == nil {
		t.Fatal("impossible point votes")
	}
	b["channel_points_votes"] = 2
	second, err := ParseInteraction("channel.poll.progress", raw, start, "r2")
	if err != nil || reduceInteraction(first, second) != nil {
		t.Fatal(err)
	}
	second["occurredAt"] = middle
	next := reduceInteraction(first, second)
	if doc.Int(next, "choices.1.channelPointsVotes") != 2 {
		t.Fatal(next)
	}
	second["id"], second["receipt"] = "other", "r3"
	if reduceInteraction(next, second) != nil {
		t.Fatal("stale poll")
	}
	second["startedAt"] = end
	if reduceInteraction(next, second) == nil {
		t.Fatal("newer poll dropped")
	}
}

type fakeStore struct {
	current, concurrent bson.M
	writes              int
	fail                error
	busy                bool
}

func (s *fakeStore) read(context.Context, string) (bson.M, error) { return s.current, nil }
func (s *fakeStore) write(_ context.Context, id string, old, next bson.M) (bool, error) {
	s.writes++
	if s.concurrent != nil {
		s.current, s.concurrent = s.concurrent, nil
		return false, nil
	}
	if s.fail != nil || s.busy {
		return false, s.fail
	}
	s.current = next
	return true, nil
}

func TestConflictReappliesOrderingAndRevision(t *testing.T) {
	state := bson.M{"id": "p", "phase": "active", "occurredAt": end, "receipt": "new"}
	update := func(old bson.M) bson.M { return reduceInteraction(old, state) }
	m := &fakeStore{concurrent: bson.M{"revision": 7, "state": bson.M{"id": "p", "phase": "locked", "revision": 7, "receipt": "lock"}}}
	if err := save(t.Context(), m, "42:prediction", update); err != nil || m.writes != 1 || doc.Int(m.current, "revision") != 7 {
		t.Fatal(err, m)
	}
	state["phase"] = "resolved"
	if err := save(t.Context(), m, "42:prediction", update); err != nil || doc.Int(m.current, "revision") != 8 || doc.Int(m.current, "state.revision") != 8 {
		t.Fatal(err, m)
	}
	m = &fakeStore{busy: true}
	if err := save(t.Context(), m, "42:prediction", update); err == nil || m.writes != 12 {
		t.Fatal(err, m)
	}
	m.fail = errors.New("write")
	if err := save(t.Context(), m, "42:prediction", update); !errors.Is(err, m.fail) {
		t.Fatal(err)
	}
}

func TestTrainWatermarkAndEnd(t *testing.T) {
	raw := bson.M{"id": "train", "started_at": start, "level": "3", "total": "40", "progress": 2, "is_shared_train": "true", "all_time_high_level": "7",
		"top_contributions":         bson.M{"user_id": "1", "user_login": "alice", "user_name": strings.Repeat("界", 70), "total": "3", "type": "unknown"},
		"shared_train_participants": bson.A{bson.M{}, bson.M{"broadcaster_user_id": "2", "broadcaster_user_login": "bob"}}}
	train, err := parseTrain(raw, false, start)
	if err != nil || doc.String(train, "topContributions.0.type") != "other" || doc.RuneCount(doc.String(train, "topContributions.0.user.name")) != 64 || doc.String(train, "sharedParticipants.0.name") != "bob" {
		t.Fatal(err, train)
	}
	cleared := bson.M{"cleared": bson.M{"id": "train", "startedAt": start, "at": middle}}
	if reduceTrain(cleared, train, start, "1") != nil {
		t.Fatal("resurrected cleared train")
	}
	state := reduceTrain(cleared, train, end, "1")
	if state == nil || reduceTrain(state, train, end, "1") != nil || reduceTrain(state, train, middle, "2") != nil {
		t.Fatal(state)
	}
	delete(raw, "all_time_high_level")
	raw["level"], raw["total"] = 2, 35
	ended, err := parseTrain(raw, true, middle)
	if err != nil {
		t.Fatal(err)
	}
	final := reduceTrain(state, ended, middle, "2")
	if doc.Int(final, "train.level") != 3 || doc.Int(final, "train.total") != 40 || doc.Int(final, "train.allTimeHigh.level") != 7 || doc.String(final, "train.endedAt") != middle || doc.Get(final, "train.progress") != nil || reduceTrain(final, train, end, "3") != nil {
		t.Fatal(final)
	}
}

func TestAdBreakCapAndReceipts(t *testing.T) {
	ad, err := parseAd(bson.M{"started_at": middle, "duration_seconds": "700", "is_automatic": "true", "requester_user_id": "private"})
	if err != nil || len(ad) != 3 || ad["duration"] != 600 || ad["automatic"] != true {
		t.Fatal(err, ad)
	}
	current := bson.M{"ad": bson.M{"startedAt": start}, "receipts": make(bson.A, 20)}
	next := reduceAd(current, ad, end, "ad1")
	if len(doc.Array(next, "receipts")) != 20 || doc.String(next, "receipts.0") != "ad1" || reduceAd(next, ad, end, "ad2") != nil {
		t.Fatal(next)
	}
	store := &fakeStore{current: bson.M{"revision": 2, "state": current}}
	if err := save(t.Context(), store, "42:adbreak", func(old bson.M) bson.M { return reduceAd(old, ad, end, "ad1") }); err != nil || doc.Int(store.current, "revision") != 3 || doc.Get(store.current, "state.revision") != nil {
		t.Fatal(err, store)
	}
}
