package activationreminder

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/email"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type stubSender struct {
	failFor map[string]error
}

func (s stubSender) From() string             { return email.DefaultFrom }
func (s stubSender) EmailAuthBaseURL() string { return "https://api.domdimabot.com/email/auth" }
func (s stubSender) Send(_ context.Context, msg email.Message) (email.SendResult, error) {
	if len(msg.To) > 0 {
		if err := s.failFor[msg.To[0]]; err != nil {
			return email.SendResult{}, err
		}
	}
	return email.SendResult{ID: "em_ok"}, nil
}

func TestSweepTelemetryIdleActiveAndPartialFailure(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 5, 0, time.UTC)
	clock := &fakeClock{now: now}
	sink := &workertest.TelemetrySink{}

	env := core.NewEnv(nil)
	env.Vars = core.MapVars{
		"DRAGONFLY_HOST":        "offline",
		"EMAIL_AUTH_JWT_SECRET": "jwt-test-secret",
	}
	env.Clock = clock
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("activation-reminder", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	cfg := LoadConfig(env)
	locker := &fakeLocker{refreshOwned: true}

	// 1. Idle sweep (no eligible users): records idle_ms, no item_ms.
	idleStore := &fakeStore{}
	sweeper := NewSweeper(env, cfg, locker, idleStore, stubSender{})
	if _, err := sweeper.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}

	// 2. Partial-failure sweep: 1 sent (created 4d ago => 24h due delay), 1 failed, 1 skipped.
	oid1, oid2 := bson.NewObjectID(), bson.NewObjectID()
	partialStore := &fakeStore{
		users: []User{
			{
				RawID: oid1, ID: oid1.Hex(), Name: "Ok", Email: "ok@example.test", Language: "en",
				CreatedAt: now.AddDate(0, 0, -4),
				Accounts:  []Account{{Type: "twitch", Name: "ok", Actived: false}},
			},
			{
				RawID: oid2, ID: oid2.Hex(), Name: "Fail", Email: "fail@example.test", Language: "en",
				CreatedAt: now.AddDate(0, 0, -5),
				Accounts:  []Account{{Type: "twitch", Name: "fail", Actived: false}},
			},
			{
				RawID: "skip", ID: "skip", Name: "Skip", Email: "", Language: "en",
				CreatedAt: now.AddDate(0, 0, -5),
				Accounts:  []Account{{Type: "twitch", Name: "skip", Actived: false}},
			},
		},
	}
	sweeper = NewSweeper(env, cfg, locker, partialStore, stubSender{failFor: map[string]error{"fail@example.test": errors.New("resend 503")}})
	if _, err := sweeper.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}

	// 3. Clean active sweep: 1 sent user.
	okStore := &fakeStore{
		users: []User{
			{
				RawID: oid2, ID: oid2.Hex(), Name: "Ok2", Email: "ok2@example.test", Language: "en",
				CreatedAt: now.AddDate(0, 0, -4),
				Accounts:  []Account{{Type: "twitch", Name: "ok2", Actived: false}},
			},
		},
	}
	sweeper = NewSweeper(env, cfg, locker, okStore, stubSender{})
	if _, err := sweeper.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("activation-reminder.idle_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("idle_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("activation-reminder.pass_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("activation-reminder.pass_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("activation-reminder.items", "ok"); !ok || r.Count != 1 || r.Sum != 1 {
		t.Fatalf("items = %+v %v", r, ok)
	}
	if r, ok := sink.Find("activation-reminder.item_ms", "ok"); !ok || r.Count != 2 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("activation-reminder.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("activation-reminder.wait_ms", "ok"); !ok || r.Count != 3 || r.Sum <= 0 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
}
