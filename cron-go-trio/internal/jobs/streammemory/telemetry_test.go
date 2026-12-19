package streammemory

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/memory"
	"dimacron/internal/queue"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestStreamMemoryTelemetryScheduleDeferSuccessAndRetry(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 45, 0, 0, time.UTC)
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = &testClock{now: now}
	env.Log = silent{}
	env.Redis = offline{}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("stream-memory", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	cfg := readConfig(env)

	// 1. Scheduler tick on due UTC minute emits pass_ms + items=1.
	sched := scheduler{
		env:      env,
		channels: func(context.Context) ([]string, error) { return []string{"17"}, nil },
		enqueue: func(context.Context, queue.MaintenanceInput) (queue.ProducerResult, error) {
			return queue.ProducerResult{Enqueued: true}, nil
		},
	}
	if err := sched.tick(t.Context(), queue.Weekly, cfg.weekly, now); err != nil {
		t.Fatal(err)
	}

	// 2. Consumer: future notBeforeUnix deferral emits neither item_ms nor retries.
	c, intents, lists, _ := harness()
	c.env = env
	c.config = cfg
	futureJob := queue.Job{
		ID: "future", ChannelID: "17", Job: queue.StreamMemorySummaryJob,
		RequestedAt: doc.ISOTime(now),
		Data:        bson.D{{Key: "notBeforeUnix", Value: float64(now.Add(5 * time.Minute).Unix())}},
	}
	rawFuture := queue.Serialize(futureJob)
	lists.processing = []string{rawFuture}
	if err := c.process(t.Context(), rawFuture, queue.ClaimResult{Status: queue.Claimed, Job: futureJob, Claim: queue.Claim{Token: "token"}}); err != nil {
		t.Fatal(err)
	}

	// 3. Consumer: due claimed job succeeds -> wait_ms (>= 4s), item_ms ok.
	dueJob := queue.Job{
		ID: "due-ok", ChannelID: "17", Job: queue.StreamMemorySummaryJob,
		RequestedAt: doc.ISOTime(now.Add(-4 * time.Second)),
	}
	rawDue := queue.Serialize(dueJob)
	lists.processing = []string{rawDue}
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		return memory.Result{Status: "completed"}, nil
	}
	if err := c.process(t.Context(), rawDue, queue.ClaimResult{Status: queue.Claimed, Job: dueJob, Claim: queue.Claim{Token: "token"}}); err != nil {
		t.Fatal(err)
	}

	// 4. Consumer: failed retryable job -> item_ms error, retries=1.
	intents.terminal = false
	lists.processing = []string{rawDue}
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		return memory.Result{Failed: true, Message: "transient"}, nil
	}
	if err := c.process(t.Context(), rawDue, queue.ClaimResult{Status: queue.Claimed, Job: dueJob, Claim: queue.Claim{Token: "token"}}); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("stream-memory.pass_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.items", "ok"); !ok || r.Count != 1 || r.Sum != 1 {
		t.Fatalf("items = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum < 8000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
}

func assertDeadAdded(t *testing.T, sink *workertest.TelemetrySink, want int64) {
	t.Helper()
	r, ok := sink.Find("stream-memory.dead_added", "ok")
	if want == 0 {
		if ok {
			t.Fatalf("dead_added = %+v, want none", r)
		}
		return
	}
	if !ok || r.Sum != float64(want) {
		t.Fatalf("dead_added = %+v (ok=%v), want sum %d", r, ok, want)
	}
}

type deadTestLists struct {
	*fakeLists
	deadReply int64
	deadErr   error
	rpushErr  error
}

func (l *deadTestLists) Eval(ctx context.Context, script *queue.Script, keys []string, args ...string) (any, error) {
	if script == queue.DeadLetterClaim {
		if l.deadErr != nil {
			return nil, l.deadErr
		}
		if l.deadReply == 1 {
			if len(l.processing) == 0 || args[1] != l.processing[0] {
				return int64(0), nil
			}
			l.processing = l.processing[1:]
			l.dead = append(l.dead, args[2])
		}
		return l.deadReply, nil
	}
	return l.fakeLists.Eval(ctx, script, keys, args...)
}

func (l *deadTestLists) RPush(ctx context.Context, k, v string) error {
	if l.rpushErr != nil {
		return l.rpushErr
	}
	return l.fakeLists.RPush(ctx, k, v)
}

type deadTestIntents struct {
	*fakeIntents
	deadLost bool
	deadErr  error
}

func (i *deadTestIntents) Dead(context.Context, queue.Claim, string) (bool, error) {
	if i.deadErr != nil {
		return false, i.deadErr
	}
	if i.deadLost {
		return false, nil
	}
	i.dead++
	i.terminal = true
	return true, nil
}

func deadHarness(t *testing.T, vars core.MapVars) (*consumer, *deadTestIntents, *deadTestLists, *workertest.TelemetrySink) {
	t.Helper()
	now := time.Date(2026, 6, 1, 0, 45, 0, 0, time.UTC)
	if vars == nil {
		vars = core.MapVars{}
	}
	vars["DRAGONFLY_HOST"] = "offline"
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = vars
	env.Clock = &testClock{now: now}
	env.Log = silent{}
	env.Redis = offline{}
	env.TelemetryPhase = 10 * time.Second
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("stream-memory", core.WorkerQueue{})
	t.Cleanup(func() { _ = env.DrainTelemetry(context.Background()) })

	job := queue.Job{ID: "intent", ChannelID: "17", Job: queue.StreamMemorySummaryJob, RequestedAt: doc.ISOTime(now)}
	intents := &deadTestIntents{fakeIntents: &fakeIntents{job: job}}
	lists := &deadTestLists{fakeLists: &fakeLists{}, deadReply: 1}
	channel := &fakeLock{}
	q := queue.New(queue.Deps{Redis: func(context.Context) (queue.Redis, error) { return lists, nil }})
	tr := q.Transport(queue.StreamMemoryQueueKey, queue.StreamMemoryProcessingKey, queue.StreamMemoryDeadLetterKey, q.Lock("lock", "worker", time.Minute))
	c := &consumer{
		env: env, owner: "worker", config: readConfig(env), transport: tr, intents: intents, lease: &fakeLock{},
		channelLock: func(string, string, time.Duration) lock { return channel },
	}
	return c, intents, lists, sink
}

func TestStreamMemoryTelemetryDeadAdded(t *testing.T) {
	t.Run("unsupported raw transfer counts and invalid payload discard does not", func(t *testing.T) {
		c, _, lists, sink := deadHarness(t, nil)
		lists.ready = []string{"{bad", `{"id":"u1","job":"other-job","channelID":"17"}`}
		if err := c.pass(t.Context(), t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := c.pass(t.Context(), t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(lists.dead) != 1 {
			t.Fatalf("dead = %v", lists.dead)
		}
		_ = c.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("unmoved or failed raw dead-letter transfer does not count", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			reply   int64
			err     error
			wantErr error
		}{
			{name: "not in processing", reply: 0},
			{name: "lease lost", reply: -1, wantErr: queue.ErrLeaseLost},
			{name: "redis error", err: errors.New("valkey down")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, _, lists, sink := deadHarness(t, nil)
				lists.deadReply, lists.deadErr = tc.reply, tc.err
				lists.ready = []string{`{"id":"u1","job":"other-job","channelID":"17"}`}
				err := c.pass(t.Context(), t.Context())
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if tc.err != nil && err == nil {
					t.Fatal("expected redis error")
				}
				_ = c.env.DrainTelemetry(context.Background())
				assertDeadAdded(t, sink, 0)
			})
		}
	})

	t.Run("durable missing channel ID counts only on confirmed dead write", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			deadLost bool
			deadErr  error
			want     int64
		}{
			{name: "confirmed", want: 1},
			{name: "claim lost", deadLost: true, want: 0},
			{name: "mongo error", deadErr: errors.New("mongo down"), want: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, intents, lists, sink := deadHarness(t, nil)
				intents.deadLost, intents.deadErr = tc.deadLost, tc.deadErr
				noChan := queue.Job{ID: "no-chan", Job: queue.StreamMemorySummaryJob}
				raw := queue.Serialize(noChan)
				lists.processing = []string{raw}
				err := c.process(t.Context(), raw, queue.ClaimResult{Status: queue.Claimed, Job: noChan, Claim: queue.Claim{Token: "token"}})
				if (tc.want == 1) != (err == nil) {
					t.Fatalf("err = %v, want dead %d", err, tc.want)
				}
				_ = c.env.DrainTelemetry(context.Background())
				assertDeadAdded(t, sink, tc.want)
			})
		}
	})

	t.Run("durable exhausted workflow counts once without mirror double-count or terminal redelivery", func(t *testing.T) {
		c, intents, lists, sink := deadHarness(t, core.MapVars{"STREAM_MEMORY_JOB_MAX_ATTEMPTS": "1"})
		c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
			return memory.Result{Status: "failed", Failed: true, Message: "exhausted"}, nil
		}
		raw := queue.Serialize(intents.job)
		lists.ready = []string{raw, raw}
		if err := c.pass(t.Context(), t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := c.pass(t.Context(), t.Context()); err != nil {
			t.Fatal(err)
		}
		if intents.dead != 1 || len(lists.dead) != 1 {
			t.Fatalf("dead=%d mirror=%v", intents.dead, lists.dead)
		}
		_ = c.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("durable exhausted workflow still counts when best-effort mirror fails", func(t *testing.T) {
		c, intents, lists, sink := deadHarness(t, core.MapVars{"STREAM_MEMORY_JOB_MAX_ATTEMPTS": "1"})
		lists.rpushErr = errors.New("valkey down")
		c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
			return memory.Result{Status: "failed", Failed: true, Message: "exhausted"}, nil
		}
		lists.ready = []string{queue.Serialize(intents.job)}
		if err := c.pass(t.Context(), t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = c.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("durable exhausted workflow does not count when mongo dead fails or loses claim", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			deadLost bool
			deadErr  error
		}{
			{name: "claim lost", deadLost: true},
			{name: "mongo error", deadErr: errors.New("mongo down")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, intents, lists, sink := deadHarness(t, core.MapVars{"STREAM_MEMORY_JOB_MAX_ATTEMPTS": "1"})
				intents.deadLost, intents.deadErr = tc.deadLost, tc.deadErr
				c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
					return memory.Result{Status: "failed", Failed: true, Message: "exhausted"}, nil
				}
				lists.ready = []string{queue.Serialize(intents.job)}
				if err := c.pass(t.Context(), t.Context()); err == nil {
					t.Fatal("expected dead transition error")
				}
				_ = c.env.DrainTelemetry(context.Background())
				assertDeadAdded(t, sink, 0)
			})
		}
	})

	t.Run("uncertain workflow does not count dead", func(t *testing.T) {
		c, intents, lists, sink := deadHarness(t, core.MapVars{"STREAM_MEMORY_JOB_MAX_ATTEMPTS": "1"})
		c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
			return memory.Result{Uncertain: true, Message: "ambiguous"}, nil
		}
		lists.ready = []string{queue.Serialize(intents.job)}
		if err := c.pass(t.Context(), t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = c.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})
}

func TestStreamMemoryTelemetryMaintenanceSkipNoRetries(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 45, 0, 0, time.UTC)
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = &testClock{now: now}
	env.Log = silent{}
	env.Redis = offline{}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("stream-memory", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	c, intents, lists, _ := harness()
	c.env = env
	c.config = readConfig(env)
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		return memory.Result{Status: "skipped", Message: "No closed stream session found"}, nil
	}
	for _, jobName := range []string{queue.StreamMemoryWeeklyJob, queue.StreamMemoryMonthlyJob} {
		intents.terminal = false
		job := queue.Job{
			ID: "skip-" + jobName, ChannelID: "17", Job: jobName,
			RequestedAt: doc.ISOTime(now.Add(-2 * time.Second)),
		}
		raw := queue.Serialize(job)
		lists.processing = []string{raw}
		if err := c.process(t.Context(), raw, queue.ClaimResult{Status: queue.Claimed, Job: job, Claim: queue.Claim{Token: "token"}}); err != nil {
			t.Fatal(err)
		}
	}
	_ = env.DrainTelemetry(context.Background())

	if intents.complete != 2 || intents.retry != 0 || intents.dead != 0 || intents.uncertain != 0 {
		t.Fatalf("unexpected intent transitions: %+v", intents)
	}
	if r, ok := sink.Find("stream-memory.item_ms", "ok"); !ok || r.Count != 2 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.item_ms", "error"); ok {
		t.Fatalf("unexpected item_ms error = %+v", r)
	}
	if r, ok := sink.Find("stream-memory.retries", "ok"); ok {
		t.Fatalf("unexpected retries = %+v", r)
	}
}
