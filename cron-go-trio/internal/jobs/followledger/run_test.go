package followledger

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/ledger"
	"dimacron/internal/queue"
)

type fakeRedis struct {
	queue.Redis
	mu      sync.Mutex
	owners  map[string]string
	pushes  map[string][]string
	deleted []string
	pop     func(context.Context) (string, bool, error)
}

func (f *fakeRedis) SetNX(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners[key] != "" {
		return false, nil
	}
	f.owners[key] = owner
	return true, nil
}

func (f *fakeRedis) Eval(_ context.Context, script *queue.Script, keys []string, args ...string) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners[keys[0]] != args[0] {
		return int64(0), nil
	}
	if script == queue.ReleaseLock {
		delete(f.owners, keys[0])
	}
	return int64(1), nil
}

func (f *fakeRedis) Del(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, key)
	return nil
}

func (f *fakeRedis) RPush(_ context.Context, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushes[key] = append(f.pushes[key], value)
	return nil
}

func (f *fakeRedis) BLPop(ctx context.Context, key string, timeout time.Duration) (string, bool, error) {
	return f.pop(ctx)
}

type clock struct {
	core.RealClock
	waits []time.Duration
}

func (c *clock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	return nil
}

func (c *clock) After(time.Duration) <-chan time.Time { return nil }

func newRunner() (*runner, *fakeRedis) {
	client := &fakeRedis{owners: map[string]string{}, pushes: map[string][]string{}}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{}
	env.Clock = &clock{}
	q := queue.New(queue.Deps{Redis: func(context.Context) (queue.Redis, error) { return client, nil }})
	return &runner{config: configure(env), env: env, q: q, jobs: q.Transport(queue.JobsQueueKey, "", queue.JobsDeadLetterKey, nil)}, client
}

func TestQueueBusyLostReplayAndFailure(t *testing.T) {
	r, f := newRunner()
	key := channelPrefix + ":42"
	f.owners[key] = "busy"
	raw := `{"job":"follow-ledger-sync","id":"j","userID":"42","data":{"reason":"再試行🎤","channelID":"wrong"},"dedupeKey":"marker"}`
	if err := r.handle(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	if len(f.pushes[queue.JobsQueueKey]) != 1 || f.owners[key] != "busy" || len(f.deleted) > 0 || !slices.Equal(r.env.Clock.(*clock).waits, []time.Duration{1500 * time.Millisecond}) {
		t.Fatal(f)
	}
	delete(f.owners, key)
	calls := 0
	r.syncChannel = func(_ context.Context, id string) ledger.Result {
		calls++
		if id != "42" || !strings.Contains(f.owners[key], `"reason":"queue:再試行🎤"`) {
			t.Fatal(id, f.owners)
		}
		if calls == 1 {
			f.owners[key] = "new owner"
		}
		return ledger.Result{Error: true, Message: "provider failure"}
	}
	if err := r.handle(t.Context(), f.pushes[queue.JobsQueueKey][0]); !errors.Is(err, queue.ErrLeaseLost) || f.owners[key] != "new owner" || len(f.deleted) > 0 || len(f.pushes[queue.JobsQueueKey]) != 2 {
		t.Fatal(err, f)
	}
	delete(f.owners, key)
	if err := r.handle(t.Context(), f.pushes[queue.JobsQueueKey][1]); err != nil || calls != 2 || f.owners[key] != "" || !slices.Equal(f.deleted, []string{"marker"}) {
		t.Fatal(err, f)
	}
	for _, value := range []string{"{", `{"job":"unsupported","dedupeKey":"dead"}`, `{"job":"follow-ledger-sync","dedupeKey":"missing"}`} {
		if err := r.handle(t.Context(), value); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.pushes[queue.JobsDeadLetterKey]) != 1 || !slices.Equal(f.deleted, []string{"marker", "dead", "missing"}) {
		t.Fatal(f)
	}
}

func TestQueueRunsDuringStartupSweep(t *testing.T) {
	r, f := newRunner()
	r.start = true
	r.env.Clock = core.RealClock{}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	dailyStarted := make(chan struct{})
	queued := make(chan struct{})
	r.channels = func(context.Context) ([]string, error) { return []string{"daily"}, nil }
	r.syncChannel = func(ctx context.Context, id string) ledger.Result {
		switch id {
		case "daily":
			close(dailyStarted)
			select {
			case <-queued:
				cancel()
			case <-ctx.Done():
			}
		case "queue":
			close(queued)
		}
		return ledger.Result{}
	}
	f.pop = func(ctx context.Context) (string, bool, error) {
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-dailyStarted:
		}
		f.pop = func(ctx context.Context) (string, bool, error) { <-ctx.Done(); return "", false, ctx.Err() }
		return `{"job":"follow-ledger-sync","channelID":"queue"}`, true, nil
	}
	if err := r.run(ctx); err != nil || ctx.Err() != context.Canceled || len(f.owners) != 0 {
		t.Fatal(err, ctx.Err(), f.owners)
	}
}

func TestOnceSkipsQueueAndBusyChannels(t *testing.T) {
	r, f := newRunner()
	r.once = true
	f.owners[channelPrefix+":busy"] = "someone"
	r.channels = func(context.Context) ([]string, error) { return []string{"busy", "ok"}, nil }
	var ids []string
	r.syncChannel = func(_ context.Context, id string) ledger.Result { ids = append(ids, id); return ledger.Result{} }
	if err := r.run(t.Context()); err != nil || !slices.Equal(ids, []string{"ok"}) || len(f.owners) != 1 {
		t.Fatal(ids, f.owners, err)
	}
	var out bytes.Buffer
	env := &core.Env{Args: []string{"--dry-run"}, Vars: core.MapVars{"FOLLOW_LEDGER_REQUEST_DELAY_MS": "1"}, Stdout: &out}
	if err := Run(t.Context(), env); err != nil || !strings.Contains(out.String(), `"REQUEST_DELAY_MS": 1000`) || !strings.Contains(out.String(), queue.JobsQueueKey) {
		t.Fatal(err, out.String())
	}
}

type leaseClock struct {
	core.RealClock
	pulse chan time.Time
}

func (c leaseClock) After(time.Duration) <-chan time.Time { return c.pulse }

func TestRenewalLossStopsInFlightSync(t *testing.T) {
	r, f := newRunner()
	clock := leaseClock{pulse: make(chan time.Time, 1)}
	r.env.Clock = clock
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	l := r.channelLock("1", "daily_utc_sweep")
	ok, err := r.locked(ctx, l, func(run context.Context) error {
		f.mu.Lock()
		f.owners[l.Key] = "successor"
		f.mu.Unlock()
		clock.pulse <- time.Now()
		<-run.Done()
		return run.Err()
	})
	if !ok || !errors.Is(err, queue.ErrLeaseLost) || ctx.Err() != nil || f.owners[l.Key] != "successor" {
		t.Fatal(ok, err, ctx.Err(), f.owners)
	}
}
