package domainevents

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
)

func TestCompletionsWakeTheDispatcher(t *testing.T) {
	const poll = time.Second
	for _, test := range []struct {
		name string
		run  func(wake, completed signal)
		want time.Duration
	}{
		{"idle", func(_, _ signal) {}, poll},
		{"new event", func(wake, _ signal) { wake.post() }, 0},
		{"one result", func(_, completed signal) { completed.post() }, completionDelay},
		{"new event after a result", func(wake, completed signal) {
			completed.post()
			time.Sleep(10 * time.Millisecond)
			wake.post()
		}, 10 * time.Millisecond},
		{"burst of results", func(_, completed signal) {
			for range 10 {
				completed.post()
				time.Sleep(5 * time.Millisecond)
			}
		}, completionDelay},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wake, completed := make(signal, 1), make(signal, 1)
				start := time.Now()
				go test.run(wake, completed)
				wake.waitOr(t.Context(), core.RealClock{}, poll, completed)
				if got := time.Since(start); got != test.want {
					t.Fatal("waited", got)
				}
				// One archive pass covers the whole burst.
				synctest.Wait()
				if len(completed) != 0 {
					t.Fatal("result announced twice")
				}
			})
		})
	}
}

func TestDispatcherPollsWithoutCompletions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		make(signal, 1).waitOr(t.Context(), core.RealClock{}, time.Second, nil)
		if got := time.Since(start); got != time.Second {
			t.Fatal("waited", got)
		}
	})
}

// Every message must be one that the parent's watchdog accepts.
func TestConsumerReportsFinishedWorkOnly(t *testing.T) {
	stop, cancel := context.WithCancel(t.Context())
	defer cancel()
	env := &core.Env{Log: testLog{}, Clock: core.RealClock{}}
	c := config{batch: 2, consumer: "polar-credits-v1", poll: time.Millisecond, operation: time.Minute, grace: time.Minute}
	rt := lifecycle{}
	d := &scriptedDrain{[]domain.DrainResult{{Ready: 2, Succeeded: 2}, {}, {Ready: 1, Succeeded: 1}}}
	err := consume(stop, env, c, drainerFunc(func(ctx context.Context, def domain.Definition, rt domain.Runtime) (domain.DrainResult, error) {
		if len(d.batches) == 0 {
			cancel()
			return domain.DrainResult{}, errors.New("stopped")
		}
		return d.Drain(ctx, def, rt)
	}), make(signal, 1), &rt)
	want := lifecycle{"draining", "completed", "draining", "polling", "draining", "completed", "polling", "draining"}
	if err != nil || !slices.Equal(rt, want) {
		t.Fatal(rt, err)
	}
	now := time.Unix(1000, 0)
	w := watchdog{cfg: c, deadline: now.Add(c.operation)}
	for _, kind := range rt {
		now = now.Add(c.operation - time.Second)
		if !w.receive(message{Type: kind}, now) || w.expired(now) {
			t.Fatal("rejected", kind)
		}
	}
}

type drainerFunc func(context.Context, domain.Definition, domain.Runtime) (domain.DrainResult, error)

func (f drainerFunc) Drain(ctx context.Context, def domain.Definition, rt domain.Runtime) (domain.DrainResult, error) {
	return f(ctx, def, rt)
}

func TestCompletionRespectsEarlierDeadline(t *testing.T) {
	for _, delay := range []time.Duration{0, 5 * time.Millisecond} {
		synctest.Test(t, func(t *testing.T) {
			wake, completed := make(signal, 1), make(signal, 1)
			start := time.Now()
			go func() { time.Sleep(delay); completed.post() }()
			wake.waitOr(t.Context(), core.RealClock{}, 10*time.Millisecond, completed)
			if got := time.Since(start); got != 10*time.Millisecond {
				t.Fatal(got)
			}
		})
	}
}
