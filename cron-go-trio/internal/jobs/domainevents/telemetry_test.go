package domainevents

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

type scriptedDispatcher struct {
	results []struct {
		n   int
		err error
	}
	cancel context.CancelFunc
	calls  int
}

func (d *scriptedDispatcher) DispatchPass(_ context.Context, _ []domain.Definition) (domain.DispatchResult, error) {
	idx := d.calls
	d.calls++
	if idx >= len(d.results) {
		d.cancel()
		return domain.DispatchResult{}, nil
	}
	res := d.results[idx]
	if d.calls >= len(d.results) {
		d.cancel()
	}
	return domain.DispatchResult{Acknowledged: res.n}, res.err
}

func TestDispatchTelemetryPassIdleAndError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("domain-events", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	cfg := config{batch: 10, poll: time.Millisecond, wakeups: false, once: true}
	store := &scriptedDispatcher{
		cancel: cancel,
		results: []struct {
			n   int
			err error
		}{{n: 0, err: nil}},
	}
	// Run 1: idle dispatch (once mode with canceled ctx right after dispatch so no child processes spawn).
	if err := dispatch(ctx, env, cfg, store, make(signal, 1)); err != nil {
		t.Fatal(err)
	}

	// Run 2: dispatched 3 events.
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	store2 := &scriptedDispatcher{
		cancel: cancel2,
		results: []struct {
			n   int
			err error
		}{{n: 3, err: nil}},
	}
	if err := dispatch(ctx2, env, cfg, store2, make(signal, 1)); err != nil {
		t.Fatal(err)
	}

	// Run 3: dispatch failure.
	ctx3, cancel3 := context.WithCancel(t.Context())
	defer cancel3()
	store3 := &scriptedDispatcher{
		cancel: cancel3,
		results: []struct {
			n   int
			err error
		}{{n: 0, err: errors.New("mongo down")}},
	}
	if err := dispatch(ctx3, env, cfg, store3, make(signal, 1)); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("domain-events.idle_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("idle_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.pass_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.items", "ok"); !ok || r.Count != 1 || r.Sum != 3 {
		t.Fatalf("items = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.pass_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms error = %+v %v", r, ok)
	}
}

type dispatcherFunc func(pass int) (domain.DispatchResult, error)

type countingDispatcher struct {
	run  dispatcherFunc
	pass int
}

func (d *countingDispatcher) DispatchPass(context.Context, []domain.Definition) (domain.DispatchResult, error) {
	d.pass++
	return d.run(d.pass)
}

func telemetryEnv(t *testing.T) (*core.Env, func(label, outcome string) (count int, sum float64)) {
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("domain-events", core.WorkerQueue{})
	return env, func(label, outcome string) (int, float64) {
		_ = env.DrainTelemetry(context.Background())
		r, _ := sink.Find("domain-events."+label, outcome)
		return int(r.Count), r.Sum
	}
}

func withoutConsumers(t *testing.T) {
	saved := definitions
	definitions = nil
	t.Cleanup(func() { definitions = saved })
}

// A receipt that needs an operator is a warning. Everything else keeps moving.
func TestIsolatedReceiptsDoNotSlowTheRest(t *testing.T) {
	withoutConsumers(t)
	env, find := telemetryEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := &countingDispatcher{run: func(pass int) (domain.DispatchResult, error) {
		if pass == 5 {
			cancel()
			return domain.DispatchResult{}, nil
		}
		return domain.DispatchResult{Acknowledged: 10, More: true}, errors.Join(nil, domain.ErrReceiptConflict)
	}}
	start := time.Now()
	if err := dispatch(ctx, env, config{poll: time.Hour}, store, make(signal, 1)); err != nil || store.pass != 5 || time.Since(start) > time.Minute {
		t.Fatal(err, store.pass)
	}
	if n, sum := find("items", "ok"); n != 4 || sum != 40 {
		t.Fatal("items", n, sum)
	}
	if n, _ := find("pass_ms", "error"); n != 0 {
		t.Fatal("recorded as failed passes:", n)
	}
}

func TestOnceFinishesHealthyWorkBeforeItFails(t *testing.T) {
	withoutConsumers(t)
	for _, test := range []struct{ err, want error }{{nil, nil}, {domain.ErrReceiptInvalid, errAttention}} {
		store := &countingDispatcher{run: func(int) (domain.DispatchResult, error) { return domain.DispatchResult{Wake: true}, test.err }}
		env := &core.Env{Log: testLog{}, Clock: core.RealClock{}}
		if err := dispatch(t.Context(), env, config{once: true}, store, make(signal, 1)); !errors.Is(err, test.want) || (err == nil) != (test.want == nil) {
			t.Fatal(test.err, err)
		}
	}
	store := &countingDispatcher{run: func(int) (domain.DispatchResult, error) { return domain.DispatchResult{}, errors.New("mongo down") }}
	if err := dispatch(t.Context(), &core.Env{Log: testLog{}, Clock: core.RealClock{}}, config{once: true}, store, make(signal, 1)); err == nil || errors.Is(err, errAttention) {
		t.Fatal(err)
	}
}

func TestWorkWithoutAcknowledgementsIsNotIdle(t *testing.T) {
	withoutConsumers(t)
	env, find := telemetryEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := &countingDispatcher{run: func(pass int) (domain.DispatchResult, error) {
		if pass == 3 {
			cancel()
			return domain.DispatchResult{}, nil
		}
		return domain.DispatchResult{Worked: true, Again: time.Millisecond}, nil
	}}
	// It comes back when the store asks for it, long before the next poll.
	if err := dispatch(ctx, env, config{poll: time.Hour}, store, make(signal, 1)); err != nil {
		t.Fatal(err)
	}
	if n, _ := find("pass_ms", "ok"); n != 2 {
		t.Fatal("pass_ms", n)
	}
	if n, _ := find("idle_ms", "ok"); n != 1 {
		t.Fatal("idle_ms", n)
	}
	if n, _ := find("items", "ok"); n != 0 {
		t.Fatal("made up", n, "items")
	}
}
