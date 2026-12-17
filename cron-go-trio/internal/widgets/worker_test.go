package widgets

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Each read produces an independent snapshot. Mutations only reach the
// stored copy after the actual Mongo predicates match, including dotted keys.
type memoryStore struct {
	row                    bson.M
	free                   bool
	updates, reads         int
	before                 func(bson.M)
	fail                   error
	lastFilter, lastUpdate bson.M
}

func (m *memoryStore) read(_ context.Context, filter, projection bson.M) (bson.M, error) {
	m.reads++
	for k, v := range filter {
		if doc.Get(m.row, k) != v {
			return nil, nil
		}
	}
	return doc.Map(doc.Clone(m.row)), nil
}

func (m *memoryStore) insert(_ context.Context, row bson.M) error    { m.row = row; return nil }
func (m *memoryStore) premium(context.Context, string) (bool, error) { return !m.free, nil }
func (m *memoryStore) update(_ context.Context, filter, update bson.M) (bool, error) {
	m.updates++
	m.lastFilter, m.lastUpdate = filter, update
	if m.before != nil {
		m.before(m.row)
	}
	if m.fail != nil {
		return false, m.fail
	}
	for key, value := range filter {
		if doc.Get(m.row, key) != value {
			return false, nil
		}
	}
	for key, value := range doc.Map(update, "$set") {
		parts := strings.Split(key, ".")
		dst := m.row
		for _, part := range parts[:len(parts)-1] {
			dst = doc.Map(dst, part)
		}
		dst[parts[len(parts)-1]] = value
	}
	m.row["revision"] = int(doc.Int(m.row, "revision") + doc.Int(update, "$inc.revision"))
	return true, nil
}

func first(int) int { return 0 }
func testChannel(stage string) *memoryStore {
	state := initial()
	state["run"] = bson.M{"id": "run", "pollTitle": "DBD: Elige una carta (ñ🎯)", "cards": bson.A{4, 1, 3, 2, 0}, "perkIds": bson.A{}, "joker": true}
	doc.Map(state, "config")["language"] = "es"
	phase(state, stage, 1000)
	return &memoryStore{row: bson.M{"_id": "42", "revision": 4, "state": state, "dueAt": 1000}}
}

func newWorker(m *memoryStore) *worker {
	return &worker{store: m, clock: func() float64 { return 1000 }, pick: first}
}

func activePoll() *poll {
	return &poll{ID: "poll", Title: "DBD: Elige una carta (ñ🎯)", Status: "ACTIVE", Choices: []choice{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}}}
}

func TestPollClaimLaunchRecoveryAndRetry(t *testing.T) {
	m := testChannel("character-result")
	w := newWorker(m)
	reads, starts := 0, 0
	w.poll = func(_ context.Context, channel, id string) *poll {
		reads++
		if channel != "42" || id != "" {
			t.Fatal(channel, id)
		}
		if reads == 1 {
			return nil
		}
		return activePoll()
	}
	w.render = func(_ context.Context, id, pack, source string) (string, error) {
		starts++
		if doc.String(m.row, "state.phase") != "poll-starting" || doc.Int(m.row, "revision") != 5 || doc.Int(m.row, "dueAt") != 31000 {
			t.Fatal("unclaimed launch", m.row)
		}
		if id != "42" || pack != "dbd-killer-challenge" || source != `$(start.poll "DBD: Elige una carta (ñ🎯);Carta 1/Carta 2/Carta 3/Carta 4/Carta 5;30;100")` {
			t.Fatal(source)
		}
		return "", nil
	}
	if err := w.advance(t.Context(), "42"); err != nil {
		t.Fatal(err)
	}
	if reads != 2 || starts != 1 || m.lastFilter["state.run.id"] != "run" || m.lastFilter["state.phase"] != "poll-starting" || doc.Int(m.row, "revision") != 6 || doc.Int(m.row, "state.run.pollEndsAt") != 31000 || doc.String(m.row, "state.run.choiceIds.4") != "e" {
		t.Fatal(m.row)
	}
	w.poll = func(_ context.Context, channel, id string) *poll {
		if id != "poll" {
			t.Fatal(id)
		}
		return nil
	}
	if err := w.advance(t.Context(), "42"); err != nil || doc.Int(m.row, "dueAt") != 6000 || doc.String(m.row, "state.run.error") != "Poll results temporarily unavailable" {
		t.Fatal(err, m.row)
	}
	if err := w.advance(t.Context(), "42"); err != nil || m.updates != 3 {
		t.Fatal(err, m.updates)
	}
	for _, found := range []bool{false, true} {
		m = testChannel("poll-starting")
		w = newWorker(m)
		w.poll = func(context.Context, string, string) *poll {
			if found {
				return activePoll()
			}
			return nil
		}
		// No renderer is installed. Recovery must only look up the accepted poll.
		if err := w.advance(t.Context(), "42"); err != nil {
			t.Fatal(err)
		}
		if found && doc.String(m.row, "state.phase") != "polling" || !found && (doc.String(m.row, "state.phase") != "poll-error" || m.row["dueAt"] != nil) {
			t.Fatal(m.row)
		}
	}
}

func TestLaunchFailureAndLostClaims(t *testing.T) {
	m := testChannel("character-result")
	w := newWorker(m)
	w.poll = func(context.Context, string, string) *poll { return nil }
	w.render = func(context.Context, string, string, string) (string, error) { return strings.Repeat("🃏", 301), nil }
	if err := w.advance(t.Context(), "42"); err != nil || doc.String(m.row, "state.run.error") != strings.Repeat("🃏", 300) || m.row["dueAt"] != nil {
		t.Fatal(err, m.row)
	}
	m = testChannel("character-result")
	w = newWorker(m)
	m.before = func(row bson.M) { row["revision"] = 5; phase(doc.Map(row, "state"), "poll-starting", 31000) }
	if err := w.advance(t.Context(), "42"); err != nil || m.updates != 1 || m.reads != 2 {
		t.Fatal(err, m.row)
	}
	m = testChannel("poll-starting")
	w = newWorker(m)
	w.poll = func(context.Context, string, string) *poll { return activePoll() }
	m.before = func(row bson.M) { doc.Map(row, "state.run")["id"] = "new" }
	if err := w.advance(t.Context(), "42"); err != nil || doc.String(m.row, "state.phase") != "poll-starting" {
		t.Fatal(err, m.row)
	}
	m.fail = errors.New("storage unavailable")
	if err := w.advance(t.Context(), "42"); !errors.Is(err, m.fail) {
		t.Fatal(err)
	}
}

func TestFreeDeferralAndLegacyLoad(t *testing.T) {
	m := testChannel("character-spin")
	m.free = true
	if err := newWorker(m).advance(t.Context(), "42"); err != nil || doc.Int(m.row, "dueAt") != 61000 || doc.Int(m.row, "state.nextAt") != 1000 || doc.Int(m.row, "revision") != 4 {
		t.Fatal(err, m.row)
	}
	state := doc.Map(m.row, "state")
	delete(state, "loadouts")
	state["config"] = bson.M{"language": "es"}
	doc.Map(state, "run")["perkIds"] = bson.A{"old"}
	doc.Map(state, "run")["draw"] = bson.M{"itemId": "killer:character:K40"}
	m.free = false
	if err := newWorker(m).advance(t.Context(), "42"); err != nil || doc.String(m.row, "state.loadouts.killer.characterId") != "killer:character:K40" || doc.String(m.row, "state.loadouts.killer.perkIds.0") != "old" || doc.Int(m.row, "state.config.targets.survivor") != 4 {
		t.Fatal(err, m.row)
	}
	m.row = nil
	if err := newWorker(m).advance(t.Context(), "42"); err != nil || doc.String(m.row, "state.phase") != "idle" {
		t.Fatal(err, m.row)
	}
}

func TestResultsMatchChoiceIDsBeforeReveal(t *testing.T) {
	p := activePoll()
	p.Status = "ARCHIVED"
	p.Choices = []choice{{"e", 0, 0}, {"d", 8, 5}, {"a", 1, 0}, {"b", 8, 2}, {"c", 0, 0}}
	state := doc.Map(testChannel("polling").row, "state")
	run := doc.Map(state, "run")
	run["choiceIds"] = bson.A{"a", "b", "c", "d", "e"}
	run["pollId"] = "poll"
	if err := pollResult(state, p, 100, func(n int) int {
		if n != 2 {
			t.Fatal(n)
		}
		return 1
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(run["votes"], bson.A{int32(1), int32(8), int32(0), int32(8), int32(0)}) || doc.Int(run, "channelPointsVotes.3") != 5 || run["winningCard"] != 3 || run["perkCount"] != 2 || doc.Int(state, "nextAt") != 3600 {
		t.Fatal(state)
	}
	for _, status := range []string{"COMPLETED", "TERMINATED", "ACTIVE"} {
		p.Status = status
		p.Choices = p.Choices[:4]
		run["winningCard"] = nil
		phase(state, "polling", 0)
		if err := pollResult(state, p, 100, nil); err != nil || run["winningCard"] != nil {
			t.Fatal(err, state)
		}
		if status == "ACTIVE" {
			if doc.Int(state, "nextAt") != 3100 || doc.Int(run, "votes.2") != 0 {
				t.Fatal(state)
			}
		} else if state["phase"] != "poll-error" || state["nextAt"] != nil {
			t.Fatal(state)
		}
	}
}

func TestPollProviderSelection(t *testing.T) {
	res := &twitch.Response{Status: 200, Body: []byte(`{"data":[{"id":"old","status":"COMPLETED","choices":[]},{"id":"new","status":"ACTIVE","choices":[{"id":"a","votes":4,"channel_points_votes":2}]}]}`)}
	if p := decodePoll(res, ""); p == nil || p.ID != "new" || p.Choices[0].Points != 2 {
		t.Fatal(p)
	}
	if p := decodePoll(res, "old"); p == nil || p.ID != "old" {
		t.Fatal(p)
	}
	res.Status = 503
	if decodePoll(res, "") != nil {
		t.Fatal("accepted failed provider response")
	}
	res.Status = 200
	res.Body = []byte(`{"error":"unauthorized","data":[{"id":"old","choices":[]}]}`)
	if decodePoll(res, "") != nil {
		t.Fatal("accepted error body")
	}
}

func TestMixedBSONChannel(t *testing.T) {
	raw, err := bson.Marshal(testChannel("character-spin").row)
	if err != nil {
		t.Fatal(err)
	}
	row, err := decodeChannel(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc.Map(row, "state.run")["draw"] = bson.M{"itemId": "killer:character:K33"}
	if changed, err := settle(doc.Map(row, "state"), 1000, first); err != nil || !changed {
		t.Fatal(err)
	}
	raw, err = bson.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	row, err = decodeChannel(raw)
	if err != nil || doc.String(row, "state.loadouts.killer.characterId") != "killer:character:K33" || doc.String(row, "state.run.pollTitle") != "DBD: Elige una carta (ñ🎯)" {
		t.Fatal(err, row)
	}
}
