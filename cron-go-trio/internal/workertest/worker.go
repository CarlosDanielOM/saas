// Package workertest runs worker entry points with process-independent services.
package workertest

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type Sample struct {
	Value   float64
	Outcome string
}

// Rig advances only on a worker poll. StopAfter bounds the number of sleeps
// and simulates a stop signal during the final wait.
type Rig struct {
	*fakes.Clock
	Ctx       context.Context
	stop      context.CancelFunc
	StopAfter int
	Env       *core.Env
	Out       bytes.Buffer
	Log       fakes.Log
	Samples   map[string][]Sample
	flushes   int
	mu        sync.Mutex
	timers    []time.Duration
}

func New(t *testing.T, args ...string) *Rig {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r := &Rig{Clock: fakes.NewClock(time.UnixMilli(1800000000000)), Ctx: ctx, stop: cancel, StopAfter: 1, Samples: map[string][]Sample{}}
	// No implicit providers. Unexpected HTTP and cache access must fail offline.
	r.Env = &core.Env{Args: args, Vars: core.MapVars{}, Clock: r, Metrics: r, Log: &r.Log, Stdout: &r.Out}
	return r
}

func (r *Rig) Sleep(ctx context.Context, d time.Duration) error {
	if err := r.Clock.Sleep(ctx, d); err != nil {
		return err
	}
	if len(r.Slept()) >= r.StopAfter {
		r.stop()
	}
	return ctx.Err()
}

func (r *Rig) After(d time.Duration) <-chan time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.timers = append(r.timers, d)
	return r.Clock.After(d)
}

func (r *Rig) Watchdogs(t *testing.T, duration time.Duration, want int) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	got := 0
	for _, d := range r.timers {
		if d == duration {
			got++
		}
	}
	if got != want {
		t.Errorf("armed %d %v watchdogs, want %d (timers %v)", got, duration, want, r.timers)
	}
}

func (r *Rig) Observe(kind, name string, value float64, outcome string) {
	key := kind + "/" + name
	r.Samples[key] = append(r.Samples[key], Sample{value, outcome})
}
func (r *Rig) Flush(context.Context) error { r.flushes++; return nil }

func (r *Rig) Check(t *testing.T, key string, want ...Sample) {
	t.Helper()
	if got := r.Samples[key]; !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", key, got, want)
	}
}

func (r *Rig) Sleeps(t *testing.T, want ...time.Duration) {
	t.Helper()
	if got := r.Slept(); !slices.Equal(got, want) {
		t.Errorf("poll delays = %v, want %v", got, want)
	}
}

type Worker func(context.Context, *core.Env) error

// Entry checks dry-run precedence and exact flag matching against the real
// setup. The legacy duel and defense action loops propagate startup errors
// directly. Workers using core.Run wrap them and flush on failure.
func Entry(t *testing.T, run Worker, dryRun, caller string, sharedLoop bool) {
	t.Helper()
	t.Run("dry-run", func(t *testing.T) {
		for _, args := range [][]string{{"--dry-run"}, {"--once", "--dry-run"}} {
			var out bytes.Buffer
			// Leave every service unset so a dry run cannot use even a fake provider.
			env := &core.Env{Args: args, Stdout: &out}
			if err := run(t.Context(), env); err != nil || out.String() != dryRun+"\n" {
				t.Fatalf("%v: stdout %q, error %v", args, out.String(), err)
			}
		}
	})
	t.Run("startup", func(t *testing.T) {
		r := New(t, "--dry-run=false", "--once")
		offline := errors.New("storage unavailable")
		var callers []string
		r.Env.Mongo = DatabaseFunc(func(_ context.Context, name string) (*mongo.Database, error) {
			callers = append(callers, name)
			return nil, offline
		})
		err := run(r.Ctx, r.Env)
		if !errors.Is(err, offline) || errors.Is(err, core.ErrStartup) != sharedLoop || !slices.Equal(callers, []string{caller}) {
			t.Fatalf("startup calls %q, error %v", callers, err)
		}
		if r.Out.Len() != 0 || len(r.Samples) != 0 || sharedLoop && r.flushes != 1 {
			t.Fatalf("startup stdout %q, metrics %v, flushes %d", r.Out.String(), r.Samples, r.flushes)
		}
		r.Sleeps(t)
	})
}
