package roulette

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Each read crosses the BSON boundary so a losing CAS cannot accidentally
// mutate the authoritative copy through a shared slice or pointer.
type memory struct {
	row                       channelDoc
	conflicts, saves, queries int
	failSave, failFinish      bool
}

func (m *memory) read(context.Context, string, bool) (*channelDoc, error) {
	wire, err := bson.Marshal(m.row)
	if err != nil {
		return nil, err
	}
	var copy channelDoc
	err = bson.Unmarshal(wire, &copy)
	return &copy, err
}

func (m *memory) save(_ context.Context, _ string, revision int, set bson.M) (bool, error) {
	m.saves++
	if m.failSave {
		return false, errors.New("write unavailable")
	}
	if m.conflicts > 0 {
		m.conflicts--
		m.row.Revision++
		return false, nil
	}
	if revision != m.row.Revision {
		return false, nil
	}
	if state, ok := set["state"].(State); ok {
		m.row.State = state
		m.row.DueAt = set["dueAt"].(*float64)
	}
	if actions, ok := set["actions"].([]WinnerAction); ok {
		m.row.Actions = actions
	}
	m.row.Revision++
	return true, nil
}

func (m *memory) finish(_ context.Context, _, id, status string, now float64) error {
	if m.failFinish {
		return errors.New("lost acknowledgement")
	}
	for i := range m.row.Actions {
		a := &m.row.Actions[i]
		if a.DrawID == id && a.Status == "running" {
			a.Status = status
			a.FinishedAt = &now
			m.row.Revision++
		}
	}
	return nil
}

func (m *memory) due(context.Context, string, float64, int64) ([]string, error) {
	m.queries++
	return []string{"7"}, nil
}

func spin(t *testing.T, source string) (*Service, *memory) {
	t.Helper()
	m := &memory{row: channelDoc{State: State{Roulettes: []*Wheel{}, History: []Draw{}}}}
	s := &Service{store: m, now: func() float64 { return 1000 }, roll: func(n int) int { return n - 1 }}
	do := func(a Action) {
		t.Helper()
		if _, err := s.Execute(t.Context(), "7", a); err != nil {
			t.Fatal(err)
		}
	}
	do(Action{Operation: "create", Reference: "premios", Name: "🎉"})
	do(Action{Operation: "add", Label: "A", Multiplier: 1, Weight: 3})
	do(Action{Operation: "add", Label: "☀️猫", Multiplier: 2, Weight: 4})
	r := m.row.State.Roulettes[0]
	r.Settings.WinnerAction = "remove-copy"
	hide := 2
	r.Settings.HideAfter = &hide
	r.Items[1].Action = &source
	m.conflicts = 1
	argument := "猫"
	do(Action{Operation: "start", Actor: &Actor{UserID: "8", Argument: &argument}})
	if m.saves != 5 || m.row.State.Draw.Winner.Copy != 2 || m.row.State.Draw.Winner.Label != "☀️猫" {
		t.Fatalf("draw %+v saves %d", m.row.State.Draw, m.saves)
	}
	s.now = func() float64 { return 8000 }
	return s, m
}

func TestWinnerClaimsAfterSettlementAndNeverReplays(t *testing.T) {
	for _, lost := range []bool{false, true} {
		s, m := spin(t, "$(script)")
		*m.row.State.Roulettes[0].Items[1].Action = "changed"
		m.failSave = true
		calls := 0
		execute := func(_ context.Context, id string, job WinnerAction) error {
			calls++
			if id != "7" || job.Status != "running" || job.Actor.ArgumentText() != "猫" || job.Source != "$(script)" || m.row.Actions[0].Status != "running" {
				t.Fatal(job)
			}
			state := m.row.State
			if state.Draw.CompletedAt == nil || *state.Draw.CompletedAt != 5000 || state.Visible || state.HideAt != nil || len(state.History) != 1 || state.History[0].Slots != nil || len(state.Roulettes[0].Order) != 2 {
				t.Fatalf("side effect preceded settlement %+v", state)
			}
			return errors.New("provider rejected")
		}
		if err := s.runOne(t.Context(), "7", execute); err == nil || calls != 0 || m.row.Actions[0].Status != "pending" {
			t.Fatal("preclaim failure lost job")
		}
		m.failSave = false
		m.failFinish = lost
		err := s.runOne(t.Context(), "7", execute)
		if (err != nil) != lost {
			t.Fatal(err)
		}
		want := "failed"
		if lost {
			want = "running"
		}
		if m.row.Actions[0].Status != want {
			t.Fatal(m.row.Actions)
		}
		if err := s.runOne(t.Context(), "7", execute); err != nil || calls != 1 {
			t.Fatalf("replayed after %s: %v calls %d", want, err, calls)
		}
	}
}

func TestClaimContentionAndNoScript(t *testing.T) {
	s, m := spin(t, "")
	if len(m.row.Actions) != 0 || actionDue(m.row.Actions) != nil {
		t.Fatal("invented action")
	}
	m.row.Actions = []WinnerAction{{Status: "running", DueAt: 1}, {Status: "pending", DrawID: "a", DueAt: 200}, {Status: "pending", DrawID: "b", DueAt: 100}}
	m.conflicts = 20
	if job, err := s.claim(t.Context(), "7"); err != nil || job != nil || m.conflicts != 0 {
		t.Fatal(job, err)
	}
	if m.row.Actions[1].Status != "pending" {
		t.Fatal("leaked rejected claim")
	}
	m.conflicts = 1
	job, err := s.claim(t.Context(), "7")
	if err != nil || job == nil || job.DrawID != "a" || *actionDue(m.row.Actions) != 100 {
		t.Fatal(job, err)
	}
}

func TestSettlementBacklogAndStaleDeadline(t *testing.T) {
	s, m := spin(t, "")
	o, err := s.SettleDue(t.Context(), t.Context())
	if err != nil || o.Events != 1 || !o.Ready || m.queries != 2 {
		t.Fatal(o, err)
	}
	stale := float64(1)
	m.row.DueAt = &stale
	o, err = s.SettleDue(t.Context(), t.Context())
	if err != nil || o.Events != 0 || o.Ready || m.queries != 3 {
		t.Fatal(o, err)
	}
}

func TestLimitsAndWireNumbers(t *testing.T) {
	label := strings.Repeat("🎲", 120)
	if s, err := Text(" \ufeff"+label, "label", 120); err != nil || s != label {
		t.Fatal(err)
	}
	if _, err := Text(label+"猫", "label", 120); err == nil {
		t.Fatal("length")
	}
	raw, err := bson.Marshal(bson.M{"small": Weight(1), "large": Weight(MaxSafe)})
	if err != nil || bson.Raw(raw).Lookup("small").Type != bson.TypeInt32 || bson.Raw(raw).Lookup("large").Type != bson.TypeDouble {
		t.Fatal(err, bson.Raw(raw))
	}
	r := Wheel{Design: "cards", CardSize: "large", Settings: Settings{Duplicate: "increase"}}
	if _, err := r.fill([]string{"猫", "猫", "B"}, ticket); err != nil || len(r.Items) != 2 || r.Items[0].Multiplier != 2 {
		t.Fatal(err)
	}
	if _, err := r.fill(strings.Fields(strings.Repeat("x ", 51)), ticket); err == nil || len(r.Order) != 3 {
		t.Fatal("capacity")
	}
	r.Items[0].Weight = MaxSafe
	if r.validate() == nil {
		t.Fatal("weight overflow")
	}
}

func TestWeightedTicketsAndEditsDuringSpin(t *testing.T) {
	_, m := spin(t, "")
	state := &m.row.State
	r := state.Roulettes[0]
	counts := map[string]int{}
	for n := range 11 {
		state.Draw = nil
		_, err := state.apply(Action{Operation: "start"}, 1000, func(int) int { return n })
		if err != nil {
			t.Fatal(err)
		}
		counts[state.Draw.Winner.Key]++
	}
	if counts[r.Order[0]] != 3 || counts[r.Order[1]] != 4 || counts[r.Order[2]] != 4 {
		t.Fatal(counts)
	}
	for _, op := range []string{"start", "clear", "switch", "shuffle", "delete", "fill"} {
		if _, err := state.apply(Action{Operation: op}, 1100, ticket); err != Error("Roulette is spinning") {
			t.Fatal(op, err)
		}
	}
	winner := state.Draw.Winner
	if _, err := state.apply(Action{Operation: "update", ItemID: winner.ItemID, Multiplier: 3, Weight: 9}, 1200, ticket); err != nil {
		t.Fatal(err)
	}
	if state.settle(4999) || !state.settle(5000) || state.settle(5001) || state.History[0].Winner != winner || r.Items[1].Multiplier != 2 || !state.Visible {
		t.Fatal(state)
	}
	if !state.settle(7000) || state.Visible || len(state.History) != 1 {
		t.Fatal("did not hide once")
	}
}
