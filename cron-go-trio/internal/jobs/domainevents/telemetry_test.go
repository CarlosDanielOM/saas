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
