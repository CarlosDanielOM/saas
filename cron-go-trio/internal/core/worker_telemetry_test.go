package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func workerFixture(args ...string) (*Env, *telemetry, *loopClock) {
	e, m := offlineMetrics()
	c := newLoopClock()
	e.Args = args
	e.Clock = c
	e.BindWorker("sample-worker", WorkerQueue{})
	return e, m, c
}

func series(m *telemetry, name, outcome string) (count int, sum float64) {
	for k, v := range m.rows {
		if k.Kind == "cron_worker" && k.Name == "sample-worker."+name && k.Outcome == outcome && k.Channel == "" {
			count += v.Count
			sum += v.Sum
		}
	}
	return
}

func TestWorkerProgressAndTiming(t *testing.T) {
	e, m, c := workerFixture()
	s := stats(e)
	stop := BeginWorkerPass(e)
	c.Advance(4 * time.Millisecond)
	stop(0, nil)
	stop = BeginWorkerPass(e)
	finish := BeginWorkerItem(e, c.Now().Add(-40*time.Millisecond))
	c.Advance(26 * time.Millisecond)
	finish(nil)
	c.Advance(4 * time.Millisecond)
	stop(1, nil)
	c.Advance(3 * time.Second)
	s.sample(c.Now())
	stop = BeginWorkerPass(e)
	finish = BeginWorkerItem(e, time.Time{})
	c.Advance(5 * time.Minute)
	s.sample(c.Now())
	finish(ErrPassFailed)
	stop(0, ErrPassFailed)
	WorkerRetry(e)
	WorkerWatchdog(e)
	for _, tc := range []struct {
		name, outcome string
		count         int
		sum           float64
	}{
		{"pass_ms", "ok", 1, 30}, {"idle_ms", "ok", 1, 4}, {"items", "ok", 1, 1}, {"item_ms", "ok", 1, 26}, {"wait_ms", "ok", 1, 40}, {"item_ms", "error", 1, 300000}, {"pass_ms", "error", 1, 300000}, {"active", "ok", 2, 1}, {"active_ms", "ok", 2, 300000}, {"heartbeat", "ok", 2, 2}, {"processing", "ok", 2, 1}, {"stalled", "ok", 3, 2}, {"watchdogs", "error", 1, 1}, {"retries", "ok", 1, 1}, {"last_success_age_ms", "ok", 2, 306000},
	} {
		if count, sum := series(m, tc.name, tc.outcome); count != tc.count || sum != tc.sum {
			t.Errorf("%v: got %d %g", tc, count, sum)
		}
	}
	m.drain(func(raw []byte) error {
		var batch struct {
			Service string
			Metrics []metric
		}
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Fatal(err)
		}
		if batch.Service != "cron" || len(batch.Metrics) == 0 {
			t.Fatal("empty worker batch")
		}
		for _, r := range batch.Metrics {
			if r.Kind != "cron_worker" || !strings.HasPrefix(r.Name, "sample-worker.") || r.Channel != "" {
				t.Fatal(r.metricKey)
			}
			if r.Name == "sample-worker.item_ms" && r.Outcome == "ok" && r.Histogram[4] != 1 {
				t.Error("wrong latency bucket")
			}
		}
		return nil
	})
}

func TestConsumerContributesOnlyAdditiveObservations(t *testing.T) {
	e, m, c := workerFixture("--worker=domain-events", "--consumer=raid-history-v1")
	BeginWorkerPass(e)(1, nil)
	BeginWorkerItem(e, c.Now())(nil)
	stats(e).sample(c.Now())
	if len(m.rows) != 2 || processName(e) != "domain_events.raid-history-v1.worker" {
		t.Fatal("dispatcher series collision")
	}
}

func TestParallelWorkerMeasurements(t *testing.T) {
	e, m, c := workerFixture()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 500 {
				end := BeginWorkerPass(e)
				finish := BeginWorkerItem(e, c.Now())
				finish(nil)
				end(1, nil)
			}
		})
	}
	for range 100 {
		stats(e).sample(c.Now())
	}
	wg.Wait()
	if n, _ := series(m, "item_ms", "ok"); n != 2000 || len(m.rows) > 12 || len(stats(e).items) != 0 || len(stats(e).passes) > 0 {
		t.Fatal(n, len(m.rows))
	}
}

type fakeProbe struct {
	t    *testing.T
	fail bool
}

func (f fakeProbe) Close() error { return nil }
func (f fakeProbe) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	if _, ok := ctx.Deadline(); !ok || script != queueSample || strings.Join(keys, ",") != "q,past,busy" || args[0] != int64(-1) {
		f.t.Fatal("incorrect probe")
	}
	if f.fail {
		return redis.NewCmdResult(nil, errors.New("secret"))
	}
	return redis.NewCmdResult([]any{int64(10), int64(2), int64(3), time.Unix(1_799_999_998, 0).UTC().Format(time.RFC3339)}, nil)
}
func TestQueueSnapshotAndUnavailableProbe(t *testing.T) {
	e, m, _ := workerFixture()
	s := stats(e)
	s.queue = WorkerQueue{Pending: "q", Processing: "busy", Dead: "past", Tail: true}
	m.sender.client = fakeProbe{t, true}
	s.probeQueue()
	workerHealth(e, Health{"backlog": 33}, false)
	if len(m.rows) != 1 {
		t.Fatal("failed probe reported values")
	}
	m.sender.client = fakeProbe{t, false}
	s.probeQueue()
	for k, v := range map[string]float64{"pending": 10, "processing": 2, "dead": 3, "oldest_ms": 2000} {
		if count, sum := series(m, k, "ok"); count != 1 || sum != v {
			t.Fatal(k, count, sum)
		}
	}
	workerHealth(e, Health{"polar_backlog": 10000, "usage_backlog": 3, "sensitive": 1}, true)
	if _, sum := series(m, "pending_min", "ok"); sum != 10003 {
		t.Fatal(sum)
	}
	if len(m.rows) != 6 {
		t.Fatal("unknown labels exported")
	}
}

func TestWorkerMetricsOffAndDryRun(t *testing.T) {
	for _, args := range [][]string{nil, {"--dry-run"}} {
		e := NewEnv(args)
		e.Vars = MapVars{"DRAGONFLY_HOST": "invalid"}
		if args == nil {
			e.Vars = MapVars{"OBSERVABILITY_DISABLED": "true", "DRAGONFLY_HOST": "invalid"}
		}
		e.StartTelemetry()
		e.BindWorker("timer", WorkerQueue{})
		BeginWorkerPass(e)(1, nil)
		BeginWorkerItem(e, time.Time{})(nil)
		WorkerRetry(e)
		if stats(e) != nil || e.Metrics.(*telemetry).active.Load() {
			t.Fatal("unexpected telemetry")
		}
	}
}

func TestOnlyLiveItemsContributeToTheStallWindow(t *testing.T) {
	e, m, c := workerFixture()
	slow := BeginWorkerItem(e, time.Time{})
	c.Advance(4 * time.Minute)
	recent := BeginWorkerItem(e, time.Time{})
	slow(nil)
	c.Advance(90 * time.Second)
	stats(e).sample(c.Now())
	if _, v := series(m, "active_ms", "ok"); v != 90000 {
		t.Fatal("old work carried into new activity", v)
	}
	if _, v := series(m, "stalled", "ok"); v != 0 {
		t.Fatal("false stall")
	}
	recent(nil)
}

func BenchmarkWorkerItem(b *testing.B) {
	e, m, c := workerFixture()
	due := c.Now().Add(-1 * time.Second)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		BeginWorkerItem(e, due)(nil)
	}
	b.StopTimer()
	if len(m.rows) != 2 {
		b.Fatal("series grew with item count")
	}
}

func TestDeadLettersAreAdditiveEvenWhenDepthIsUnchanged(t *testing.T) {
	e, m, c := workerFixture()
	stats(e).queue.Dead = "test"
	stats(e).sample(c.Now())
	if n, sum := series(m, "dead_added", "ok"); n != 1 || sum != 0 {
		t.Fatal(n, sum)
	}
	WorkerDeadAdded(e, 0)
	WorkerDeadAdded(e, -1)
	WorkerDeadAdded(e, 2)
	WorkerDeadAdded(e, 1)
	workerHealth(e, Health{"dead": int64(682), "dead_auth": int64(677)}, true)
	if n, sum := series(m, "dead_added", "ok"); n != 3 || sum != 3 {
		t.Fatal(n, sum)
	}
	if n, sum := series(m, "dead_auth", "ok"); n != 1 || sum != 677 {
		t.Fatal(n, sum)
	}
	consumer, metrics, clock := workerFixture("--consumer=stream-operations-v1")
	WorkerDeadAdded(consumer, 1)
	stats(consumer).sample(clock.Now())
	if n, sum := series(metrics, "dead_added", "ok"); n != 1 || sum != 1 {
		t.Fatal(n, sum)
	}
}
