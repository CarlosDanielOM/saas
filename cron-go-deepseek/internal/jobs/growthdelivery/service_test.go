package growthdelivery

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type fakeStore struct {
	calls        []string
	initErr      error
	heartbeatErr error
	drainErr     error
	drain        DrainResult
	health       map[string]any
	healthErr    error
}

func (s *fakeStore) Initialize(context.Context) error {
	s.calls = append(s.calls, "init")
	return s.initErr
}
func (s *fakeStore) IdentifyCron() { s.calls = append(s.calls, "identify") }
func (s *fakeStore) Heartbeat(context.Context) error {
	s.calls = append(s.calls, "heartbeat")
	return s.heartbeatErr
}
func (s *fakeStore) DrainRuntime(context.Context) (DrainResult, error) {
	s.calls = append(s.calls, "drain")
	return s.drain, s.drainErr
}
func (s *fakeStore) DeliveryHealth(context.Context) (map[string]any, error) {
	s.calls = append(s.calls, "health")
	return s.health, s.healthErr
}

func TestPassSendsEventsAndWarningOnFailures(t *testing.T) {
	store := &fakeStore{drain: DrainResult{Claimed: 3, Sent: 2, Retried: 1}}
	var warnings []DrainResult
	svc := newService(store, func(_ context.Context, result DrainResult) {
		warnings = append(warnings, result)
	})
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if outcome.Events != 2 || !outcome.Failed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if !reflect.DeepEqual(store.calls, []string{"heartbeat", "drain"}) {
		t.Fatalf("calls = %v", store.calls)
	}
	if len(warnings) != 1 || warnings[0] != store.drain {
		t.Fatalf("warnings = %+v", warnings)
	}

	for _, result := range []DrainResult{
		{Rejected: 1}, {Retried: 1}, {Exhausted: 1}, {Halted: true},
	} {
		store := &fakeStore{drain: result}
		warned := false
		svc := newService(store, func(context.Context, DrainResult) { warned = true })
		outcome, err := svc.Pass(context.Background())
		if err != nil || !outcome.Failed || !warned || outcome.Events != 0 {
			t.Fatalf("result %+v: outcome=%+v err=%v warned=%v", result, outcome, err, warned)
		}
	}

	okStore := &fakeStore{drain: DrainResult{Sent: 4}}
	warned := false
	okSvc := newService(okStore, func(context.Context, DrainResult) { warned = true })
	outcome, err = okSvc.Pass(context.Background())
	if err != nil || outcome.Failed || outcome.Events != 4 || warned {
		t.Fatalf("healthy pass = %+v %v warned=%v", outcome, err, warned)
	}
}

func TestPassErrorsStopBeforeDrainAndHeartbeatErrorsPropagate(t *testing.T) {
	heartbeatErr := errors.New("heartbeat row failed")
	store := &fakeStore{heartbeatErr: heartbeatErr}
	svc := newService(store, nil)
	if _, err := svc.Pass(context.Background()); !errors.Is(err, heartbeatErr) {
		t.Fatalf("heartbeat error = %v", err)
	}
	if !reflect.DeepEqual(store.calls, []string{"heartbeat"}) {
		t.Fatalf("calls = %v", store.calls)
	}
	drainErr := errors.New("claim failed")
	store = &fakeStore{drainErr: drainErr}
	svc = newService(store, nil)
	if _, err := svc.Pass(context.Background()); !errors.Is(err, drainErr) {
		t.Fatalf("drain error = %v", err)
	}
	if !reflect.DeepEqual(store.calls, []string{"heartbeat", "drain"}) {
		t.Fatalf("calls = %v", store.calls)
	}
}

func TestDelayBackoffRules(t *testing.T) {
	svc := newService(&fakeStore{}, nil)
	if got := svc.Delay(platform.Outcome{}, errors.New("boom")); got != 5*time.Second {
		t.Fatalf("error delay = %s", got)
	}
	if got := svc.Delay(platform.Outcome{Failed: true}, nil); got != 5*time.Second {
		t.Fatalf("failed empty delay = %s", got)
	}
	if got := svc.Delay(platform.Outcome{}, nil); got != time.Second {
		t.Fatalf("idle 1 = %s", got)
	}
	if got := svc.Delay(platform.Outcome{}, nil); got != 2*time.Second {
		t.Fatalf("idle 2 = %s", got)
	}
	if got := svc.Delay(platform.Outcome{}, nil); got != 4*time.Second {
		t.Fatalf("idle 3 = %s", got)
	}
	if got := svc.Delay(platform.Outcome{}, nil); got != 5*time.Second {
		t.Fatalf("idle 4 = %s", got)
	}
	if got := svc.Delay(platform.Outcome{}, nil); got != 5*time.Second {
		t.Fatalf("idle 5 = %s", got)
	}
	if got := svc.Delay(platform.Outcome{Events: 1}, nil); got != 0 {
		t.Fatalf("work delay = %s", got)
	}
	if got := svc.Delay(platform.Outcome{}, nil); got != time.Second {
		t.Fatalf("reset delay = %s", got)
	}
	if got := svc.Delay(platform.Outcome{Events: 1, Failed: true}, nil); got != 0 {
		t.Fatalf("failed with events delay = %s", got)
	}
	if got := svc.Delay(platform.Outcome{}, nil); got != time.Second {
		t.Fatalf("reset after failed-with-events = %s", got)
	}
}

func TestHealthPassesValuesAndErrors(t *testing.T) {
	want := map[string]any{"backlog": int64(3), "dead": int64(1), "oldest_due_ms": nil}
	store := &fakeStore{health: want}
	svc := newService(store, nil)
	got, err := svc.Health(context.Background())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("health = %+v, %v", got, err)
	}
	healthErr := errors.New("health read failed")
	store = &fakeStore{healthErr: healthErr}
	svc = newService(store, nil)
	if _, err := svc.Health(context.Background()); !errors.Is(err, healthErr) {
		t.Fatalf("health error = %v", err)
	}
}
