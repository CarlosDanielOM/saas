package streammemory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/memory"
	"dimacron/internal/queue"
	"github.com/redis/go-redis/v9"
)

type testClock struct {
	core.RealClock
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }

type silent struct{}

func (silent) Info(string, core.Fields)  {}
func (silent) Warn(string, core.Fields)  {}
func (silent) Error(string, core.Fields) {}

type offline struct{}

func (offline) Client(context.Context, string) (*redis.Client, error) {
	return nil, errors.New("metrics disabled")
}

func testEnv() *core.Env {
	return &core.Env{Clock: &testClock{now: time.Date(2026, 6, 1, 0, 45, 0, 0, time.UTC)}, Vars: core.MapVars{}, Log: silent{}, Redis: offline{}}
}

func TestDryRunNoServices(t *testing.T) {
	env := testEnv()
	env.Redis = nil
	env.Args = []string{"--once", "--dry-run"}
	env.Vars = core.MapVars{"STREAM_MEMORY_RUN_ON_START": "false", "STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC": "31", "STREAM_MEMORY_CHANNEL_LOCK_SECONDS": "1"}
	var buf bytes.Buffer
	env.Stdout = &buf
	if err := Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if doc.String(result, "mode") != "once" ||
		doc.Bool(result, "flags.RUN_ON_START") ||
		doc.Int(result, "intervals.CHANNEL_LOCK_SECONDS") != 60 ||
		doc.Int(result, "schedule.monthly.utcDay") != 28 ||
		doc.String(result, "schedule.weekly.currentPeriodToken") != "2026-W23" {
		t.Fatal(buf.String())
	}
}

func TestConcurrentSchedules(t *testing.T) {
	env := testEnv()
	cfg := readConfig(env)
	calls := make(chan queue.MaintenanceInput, 8)
	var once sync.Once
	entered, release := make(chan struct{}), make(chan struct{})
	defer once.Do(func() { close(release) })
	s := scheduler{env: env, channels: func(context.Context) ([]string, error) { return []string{"17", "29"}, nil },
		enqueue: func(_ context.Context, in queue.MaintenanceInput) (queue.ProducerResult, error) {
			if in.Cadence == queue.Weekly && in.ChannelID == "17" {
				close(entered)
				<-release
			}
			calls <- in
			return queue.ProducerResult{Enqueued: true}, nil
		}}
	now := env.Clock.Now()
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := s.tick(t.Context(), queue.Weekly, cfg.weekly, now); err != nil {
			t.Error(err)
		}
	})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("weekly tick not started")
	}
	var generated atomic.Int32
	for range 4 {
		wg.Go(func() {
			if err := s.tick(t.Context(), queue.Monthly, cfg.monthly, now); err != nil {
				t.Error(err)
			}
			if err := s.tick(t.Context(), queue.Weekly, cfg.weekly, now); err != nil {
				t.Error(err)
			}
			generated.Add(1)
		})
	}
	for range 2 {
		select {
		case got := <-calls:
			if got.Cadence != queue.Monthly || got.PeriodToken != "2026-06" || got.RequestedBy != "stream_memory_worker_scheduler" {
				t.Fatal(got)
			}
		case <-time.After(time.Second):
			t.Fatal("monthly tick blocked by weekly enqueue")
		}
	}
	once.Do(func() { close(release) })
	wg.Wait()
	if generated.Load() != 4 || len(calls) != 2 {
		t.Fatal("period scheduled twice")
	}
	for range 2 {
		got := <-calls
		if got.Cadence != queue.Weekly || got.PeriodToken != "2026-W23" {
			t.Fatal(got)
		}
	}
}

type fakeLists struct {
	queue.Redis
	processing, ready, dead []string
}

func (l *fakeLists) Eval(_ context.Context, script *queue.Script, keys []string, args ...string) (any, error) {
	if keys[1] != queue.StreamMemoryProcessingKey || args[0] != "worker" {
		panic("unfenced list operation")
	}
	switch script {
	case queue.RecoverClaim:
		if len(l.processing) == 0 {
			return nil, nil
		}
		raw := l.processing[len(l.processing)-1]
		l.processing = l.processing[:len(l.processing)-1]
		l.ready = append([]string{raw}, l.ready...)
		return raw, nil
	case queue.RequeueClaim, queue.AcknowledgeClaim:
		if len(l.processing) == 0 || args[1] != l.processing[0] {
			panic("wrong ack")
		}
		l.processing = l.processing[1:]
		if script == queue.RequeueClaim {
			l.ready = append([]string{args[2]}, l.ready...)
		}
		return int64(1), nil
	}
	panic(script.Name)
}

func (l *fakeLists) BLMove(_ context.Context, from, to string, a, b queue.Side, d time.Duration) (string, bool, error) {
	if a != queue.Left || b != queue.Right || from != queue.StreamMemoryQueueKey || to != queue.StreamMemoryProcessingKey || d != 5*time.Second {
		panic("queue contract")
	}
	if len(l.ready) == 0 {
		return "", false, nil
	}
	raw := l.ready[0]
	l.ready = l.ready[1:]
	l.processing = append(l.processing, raw)
	return raw, true, nil
}

func (l *fakeLists) RPush(_ context.Context, k, v string) error {
	if k != queue.StreamMemoryDeadLetterKey {
		panic(k)
	}
	l.dead = append(l.dead, v)
	return nil
}

type fakeLock struct{ busy, lost bool }

func (l *fakeLock) Acquire(context.Context) (bool, error) { return !l.busy, nil }
func (l *fakeLock) Release(context.Context) (bool, error) { return !l.lost, nil }
func (l *fakeLock) Extend(context.Context) (bool, error)  { return !l.lost, nil }

type fakeIntents struct {
	job                                         queue.Job
	recovered, complete, uncertain, dead, retry int
	due                                         time.Time
	claimErr, completeErr                       error
	terminal                                    bool
}

func (i *fakeIntents) Recover(_ context.Context, k string, limit int) (queue.RecoverResult, error) {
	if k != queue.StreamMemoryQueueKey || limit != 100 {
		panic("recovery bound")
	}
	i.recovered++
	return queue.RecoverResult{}, nil
}

func (i *fakeIntents) Claim(_ context.Context, j queue.Job, key, owner string) (queue.ClaimResult, error) {
	if i.terminal {
		return queue.ClaimResult{Status: queue.Terminal}, nil
	}
	return queue.ClaimResult{Status: queue.Claimed, Job: i.job, Claim: queue.Claim{QueueKey: key, Owner: owner, Token: "token"}}, i.claimErr
}

func (i *fakeIntents) Active(context.Context, queue.Claim) (bool, error) { return true, nil }
func (i *fakeIntents) Renew(context.Context, queue.Claim) (bool, error)  { return true, nil }
func (i *fakeIntents) Retry(_ context.Context, _ queue.Claim, j queue.Job, due time.Time) (bool, error) {
	i.retry++
	i.job = j
	i.due = due
	return true, nil
}

func (i *fakeIntents) Dead(context.Context, queue.Claim, string) (bool, error) {
	i.dead++
	return true, nil
}

func (i *fakeIntents) Complete(context.Context, queue.Claim) (bool, error) {
	i.complete++
	i.terminal = true
	return true, i.completeErr
}

func (i *fakeIntents) Uncertain(context.Context, queue.Claim, string) (bool, error) {
	i.uncertain++
	i.terminal = true
	return true, nil
}

func harness() (*consumer, *fakeIntents, *fakeLists, *fakeLock) {
	env := testEnv()
	job := queue.Job{ID: "intent", ChannelID: "17", Job: queue.StreamMemorySummaryJob}
	i := &fakeIntents{job: job}
	l := &fakeLists{processing: []string{queue.Serialize(job)}}
	channel := &fakeLock{}
	q := queue.New(queue.Deps{Redis: func(context.Context) (queue.Redis, error) { return l, nil }})
	tr := q.Transport(queue.StreamMemoryQueueKey, queue.StreamMemoryProcessingKey, queue.StreamMemoryDeadLetterKey, q.Lock("lock", "worker", time.Minute))
	c := &consumer{env: env, owner: "worker", config: readConfig(env), transport: tr, intents: i, lease: &fakeLock{}, channelLock: func(key, owner string, ttl time.Duration) lock {
		if key != "cron:stream-memory:running:17" || owner != "worker:token" || ttl != 1200*time.Second {
			panic("invalid channel fence")
		}
		return channel
	}}
	return c, i, l, channel
}

func TestRecoveryAdoptionAndAmbiguousAcknowledgement(t *testing.T) {
	ctx := t.Context()
	c, i, l, _ := harness()
	calls := 0
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		calls++
		return memory.Result{Status: "noop"}, nil
	}
	i.claimErr = errors.New("adoption failed")
	if c.pass(ctx, ctx) == nil || len(l.ready) != 1 || len(l.processing) != 0 || calls != 0 {
		t.Fatal("legacy job lost")
	}
	i.claimErr = nil
	i.completeErr = errors.New("lost acknowledgement")
	if c.pass(ctx, ctx) == nil || len(l.processing) != 1 || calls != 1 || i.uncertain != 0 || i.retry != 0 {
		t.Fatal("second transition attempted")
	}
	clock := c.env.Clock.(*testClock)
	clock.now = clock.now.Add(30 * time.Second)
	if err := c.pass(ctx, ctx); err != nil || len(l.processing) != 0 || i.recovered != 2 || calls != 1 {
		t.Fatal("replayed accepted effect", err)
	}
}

func TestLeaseLossAndAmbiguousDeliveryNeverRetry(t *testing.T) {
	for _, leaseLost := range []bool{false, true} {
		c, i, l, ch := harness()
		c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
			if leaseLost {
				ch.lost = true
				return memory.Result{Status: "applied"}, nil
			}
			return memory.Result{}, errors.New("ambiguous resend")
		}
		if err := c.pass(t.Context(), t.Context()); err != nil || i.uncertain != 1 || i.retry+i.complete+i.dead != 0 || len(l.processing) > 0 {
			t.Fatal(err, i)
		}
	}
}

func TestRetryTimingLockContentionAndDeadLetter(t *testing.T) {
	c, i, l, ch := harness()
	ctx := t.Context()
	now := c.env.Clock.Now()
	ch.busy = true
	if err := c.pass(ctx, ctx); err != nil || !i.due.Equal(now.Add(2500*time.Millisecond)) || queue.Attempt(i.job) != 1 {
		t.Fatal(err, i)
	}
	ch.busy = false
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		return memory.Result{Status: "failed", Failed: true, Message: "No closed stream session found"}, nil
	}
	for range 3 {
		l.ready = append(l.ready, queue.Serialize(i.job))
		if err := c.pass(ctx, ctx); err != nil {
			t.Fatal(err)
		}
	}
	if i.retry != 3 || queue.Attempt(i.job) != 3 || i.dead != 1 || len(l.dead) != 1 || len(l.processing) != 0 {
		t.Fatal(i, l)
	}
}

func TestBoundedRecovery(t *testing.T) {
	c, i, l, _ := harness()
	l.processing = make([]string, 101)
	if err := c.recover(t.Context()); err != nil || !c.nextRecovery.IsZero() || len(l.processing) != 1 {
		t.Fatal(err, c.nextRecovery)
	}
	if err := c.recover(t.Context()); err != nil || len(l.ready) != 101 || i.recovered != 2 || !c.nextRecovery.Equal(c.env.Clock.Now().Add(30*time.Second)) {
		t.Fatal(err, i)
	}
}

func TestDeferredCanonicalJobPreservesAttempt(t *testing.T) {
	c, i, l, _ := harness()
	due := c.env.Clock.Now().Add(45 * time.Second)
	i.job = i.job.WithData("notBeforeUnix", due.Unix()).WithData("attempt", 2)
	if err := c.pass(t.Context(), t.Context()); err != nil || i.retry != 1 || !i.due.Equal(due) || queue.Attempt(i.job) != 2 || len(l.processing) != 0 {
		t.Fatal(err, i)
	}
}

func TestScheduledMaintenanceSkipCompletesWithoutRetryOrDeadLetter(t *testing.T) {
	for _, tc := range []struct {
		jobName, wantSource string
	}{
		{queue.StreamMemoryWeeklyJob, memory.Weekly},
		{queue.StreamMemoryMonthlyJob, memory.Monthly},
	} {
		t.Run(tc.wantSource, func(t *testing.T) {
			c, i, l, _ := harness()
			reason := map[string]string{memory.Weekly: "weekly_scheduled", memory.Monthly: "monthly_scheduled"}[tc.wantSource]
			job := queue.Job{ID: "maint-" + tc.wantSource, ChannelID: "17", Job: tc.jobName}.WithData("reason", reason)
			i.job = job
			l.processing = []string{queue.Serialize(job)}
			var seen memory.Input
			c.workflow = func(_ context.Context, in memory.Input) (memory.Result, error) {
				seen = in
				return memory.Result{Status: "skipped", Message: "No closed stream session found"}, nil
			}
			if err := c.pass(t.Context(), t.Context()); err != nil {
				t.Fatal(err)
			}
			if seen.Source != tc.wantSource || seen.Reason != reason || seen.SessionID != "" || seen.StreamID != "" {
				t.Fatalf("unexpected workflow input: %+v", seen)
			}
			if i.complete != 1 || i.retry != 0 || i.dead != 0 || i.uncertain != 0 || len(l.dead) != 0 || len(l.processing) != 0 {
				t.Fatalf("unexpected transitions: intents=%+v dead=%d processing=%d", i, len(l.dead), len(l.processing))
			}
		})
	}
}
