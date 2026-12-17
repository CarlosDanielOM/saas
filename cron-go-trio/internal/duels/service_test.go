package duels

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeStore struct {
	store
	enabledChecks []bool
	events        []string
	dueAt         float64
	hasLock       bool
	released      int
	receipts      bson.M
	failedRecord  bool
}

func (m *fakeStore) enabled(context.Context, string) (bool, error) {
	on := m.enabledChecks[0]
	m.enabledChecks = m.enabledChecks[1:]
	return on, nil
}

func (m *fakeStore) insert(_ context.Context, r restore) error {
	m.events = append(m.events, "insert")
	m.dueAt = r.DueAt
	return nil
}

func (m *fakeStore) reschedule(_ context.Context, _ string, due float64) error {
	m.events = append(m.events, "reschedule")
	m.dueAt = due
	return nil
}

func (m *fakeStore) lock(_ context.Context, r restore, now float64) (bool, error) {
	return m.hasLock && r.Lease == now+30000, nil
}

func (m *fakeStore) ack(context.Context, restore) error {
	m.events = append(m.events, "ack")
	return nil
}

func (m *fakeStore) retry(_ context.Context, _ restore, due float64) error {
	m.events = append(m.events, "retry")
	m.dueAt = due
	return nil
}

func (m *fakeStore) record(context.Context, string, *battle) error {
	if m.failedRecord {
		return errors.New("db down")
	}
	m.events = append(m.events, "record")
	return nil
}

func (m *fakeStore) update(_ context.Context, filter, set, inc bson.M) (bool, error) {
	if _, ok := set["leaseUntil"]; ok {
		if filter["leaseUntil"] != float64(31000) {
			return false, errors.New("unfenced release")
		}
		m.released++
		return true, nil
	}
	for _, key := range []string{"run.timeoutAttempted", "run.announcementAttempted", "run.completedAt", "run.phraseIndex"} {
		if before, ok := filter[key]; ok && m.receipts[key] != before {
			return false, nil
		}
	}
	for k, v := range set {
		m.receipts[k] = v
	}
	return true, nil
}

type fakeRoles struct {
	m              *fakeStore
	mod, protected bool
	user, fail     string
}

func (f *fakeRoles) editor(context.Context, string, string) (bool, error)    { return f.protected, nil }
func (f *fakeRoles) lookup(context.Context, string) (string, error)          { return f.user, nil }
func (f *fakeRoles) moderator(context.Context, string, string) (bool, error) { return f.mod, nil }
func (f *fakeRoles) effect(name string) error {
	f.m.events = append(f.m.events, name)
	if f.fail == name {
		return errors.New("Twitch refused " + name)
	}
	return nil
}

func (f *fakeRoles) remove(context.Context, string, string) error   { return f.effect("remove") }
func (f *fakeRoles) ban(context.Context, string, string, int) error { return f.effect("ban") }
func (f *fakeRoles) add(context.Context, string, string) error      { return f.effect("add") }
func (f *fakeRoles) Send(_ context.Context, _, text string, delivery ast.ChatDelivery) (ast.SendResult, error) {
	if delivery.Origin != "system" {
		panic("unexpected origin")
	}
	f.m.events = append(f.m.events, "chat")
	return ast.SendResult{Error: true, Message: strings.Repeat("💥", 301)}, nil
}

func setup() (*Service, *fakeStore, *fakeRoles, *battle) {
	m := &fakeStore{enabledChecks: []bool{true, true}, receipts: bson.M{"run.announcementAttempted": false, "run.timeoutAttempted": false, "run.phraseIndex": 0}}
	p := &fakeRoles{m: m, mod: true, user: "8"}
	s := &Service{store: m, roles: p, chat: p, now: func() float64 { return 1000 }, ended: func(context.Context, string, *battle) { m.events = append(m.events, "ended") }}
	b := &battle{ID: "a", Winner: "left", Mode: "overlay", Challenger: "ñ", Opponent: "猫", TimeoutEnabled: true, TimeoutSeconds: 60}
	return s, m, p, b
}

func TestTimeoutRecovery(t *testing.T) {
	for _, test := range []struct {
		name, fail string
		disable    bool
		want       []string
		due        float64
	}{
		{"demotion refused", "remove", false, []string{"insert", "remove", "reschedule"}, 1000},
		{"timeout refused", "ban", false, []string{"insert", "remove", "ban", "reschedule"}, 1000},
		{"switched off", "", true, []string{"insert", "remove", "reschedule"}, 1000},
		{"success", "", false, []string{"insert", "remove", "ban", "reschedule"}, 71000},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, m, p, b := setup()
			p.fail = test.fail
			m.enabledChecks[1] = !test.disable
			err := s.timeout(t.Context(), "7", b)
			if (err != nil) != (test.fail != "") || !slices.Equal(m.events, test.want) || m.dueAt != test.due {
				t.Fatal(err, m.events, m.dueAt)
			}
		})
	}
}

func TestProtectedLosers(t *testing.T) {
	for _, protected := range []string{"editor", "streamer", "bot", "upset", "disabled"} {
		s, m, p, b := setup()
		switch protected {
		case "editor":
			p.protected = true
		case "bot":
			p.user = twitch.BotAccountID
		case "streamer":
			p.user = "7"
		case "upset":
			b.Enraged = "right"
		case "disabled":
			b.TimeoutEnabled = false
		}
		if err := s.timeout(t.Context(), "7", b); err != nil || len(m.events) != 0 {
			t.Fatal(protected, err, m.events)
		}
	}
}

func TestRestoreLeaseAndRetry(t *testing.T) {
	s, m, p, _ := setup()
	r := restore{ID: "a", Channel: "7", User: "8"}
	p.mod = false
	p.fail = "add"
	if err := s.restore(t.Context(), r); err != nil || len(m.events) != 0 {
		t.Fatal("lost lock", err, m.events)
	}
	m.hasLock = true
	if err := s.restore(t.Context(), r); err != nil || m.dueAt != 31000 {
		t.Fatal(err, m.dueAt)
	}
	p.mod = true
	if err := s.restore(t.Context(), r); err != nil || !slices.Equal(m.events, []string{"add", "retry", "ack"}) {
		t.Fatal(err, m.events)
	}
}

func TestLostRecordRetriedWithoutReplayingEffects(t *testing.T) {
	s, m, p, b := setup()
	p.mod = false
	p.fail = "ban"
	row := &channel{ID: "7", Lease: 31000, Run: b}
	m.failedRecord = true
	if err := s.settle(t.Context(), row, 1000); err != nil || m.receipts["run.completedAt"] != nil {
		t.Fatal(err, m.receipts)
	}
	if m.receipts["run.announcementError"] != strings.Repeat("💥", 300) || m.receipts["run.timeoutError"] != "Twitch refused ban" {
		t.Fatal(m.receipts)
	}
	m.failedRecord = false
	// A stale read still loses both attempt guards.
	if err := s.settle(t.Context(), row, 1000); err != nil || m.released != 2 || !slices.Equal(m.events, []string{"chat", "ban", "record", "ended"}) {
		t.Fatal(err, m.events)
	}
	if m.receipts["run.completedAt"] != float64(1000) {
		t.Fatal(m.receipts)
	}
	if doc.String(event("7", b, 1000), "data.winner") != "ñ" {
		t.Fatal("event")
	}
}

func TestPhraseReceiptedBeforeChat(t *testing.T) {
	s, m, _, b := setup()
	b.EndsAt = 9000
	b.Phrases = []phrase{{500, "¡Hola!"}, {2000, "💥"}}
	row := &channel{ID: "7", Lease: 31000, Run: b}
	for range 2 {
		if err := s.settle(t.Context(), row, 1000); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.events) != 1 || m.receipts["dueAt"] != float64(2000) || m.receipts["run.phraseIndex"] != 1 {
		t.Fatal(m.events, m.receipts)
	}
}

func TestWinnerHealthAndLegacyMessage(t *testing.T) {
	_, _, _, b := setup()
	if b.message() != "@ñ has won the duel against @猫." {
		t.Fatal(b.message())
	}
	b.Language = "es"
	b.Enraged = "right"
	b.MaxHP = 150
	b.Turns = []turn{{Attacker: "right", Damage: 90, ComboHeal: 20}, {Attacker: "left", Heal: 30}}
	if b.message() != "¡IMPOSIBLE! @ñ ha derrotado al streamer enfurecido @猫 con 110 HP restantes!" {
		t.Fatal(b.message())
	}
}

func TestRestoredCache(t *testing.T) {
	got, err := addCached(`{"data":[],"logins":[],"ids":[],"displayNames":[],"status":200}`, user{ID: "123", Login: "viewer", Name: "🎉"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := doc.Parse(got)
	if err != nil || doc.Int(parsed, "status") != 200 || doc.String(parsed, "data.0.user_name") != "🎉" || doc.String(parsed, "ids.0") != "123" {
		t.Fatal(err, string(got))
	}
}

func TestFailedWidgetPublishDoesNotReopenCompletedDuel(t *testing.T) {
	s, _, _, b := setup()
	b.AnnouncementAttempted, b.TimeoutAttempted = true, true
	var calls int
	s.ended = s.notifyEnded(func(_ context.Context, topic, message string) error {
		calls++
		if topic != "widget-feed" || message != `{"channel":"7","data":{"at":1000,"challenger":"ñ","endsAt":0,"id":"a","loser":"猫","mode":"overlay","opponent":"猫","phase":"ended","test":false,"winner":"ñ"},"timestamp":1000,"type":"duel"}` {
			t.Errorf("event %s %s", topic, message)
		}
		return errors.New("response lost")
	})
	row := &channel{ID: "7", Lease: 31000, Run: b}
	for range 2 {
		if err := s.settle(t.Context(), row, 1000); err != nil {
			t.Fatal(err)
		}
	}
	s.Flush()
	s.Flush()
	if calls != 1 {
		t.Fatalf("duel publications %d", calls)
	}
}
