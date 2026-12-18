package main

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/supervisor"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
)

type inboxMetric struct {
	Kind, Name, Outcome string
	Count               int
	Sum                 float64
}

type inbox struct {
	t             *testing.T
	opens, closes int
	batches       [][]inboxMetric
}

func (i *inbox) open(opts *redis.Options) core.TelemetryClient {
	i.opens++
	if opts.PoolSize != 1 || opts.MaxRetries != -1 || opts.DialTimeout != time.Second {
		i.t.Error("unbounded telemetry connection")
	}
	return i
}

func (i *inbox) Close() error { i.closes++; return nil }

func (i *inbox) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil || time.Until(deadline) > 1800*time.Millisecond {
		i.t.Error("missing or expired export deadline")
	}
	if !slices.Equal(keys, []string{"observability:v1:inbox", "observability:v1:overflow"}) ||
		!strings.Contains(script, "LPUSH") || !strings.Contains(script, "LTRIM") || !strings.Contains(script, "EXPIRE") || len(args) != 1 {
		i.t.Error("unexpected telemetry command")
		return redis.NewCmdResult(nil, context.Canceled)
	}
	var batch struct {
		Version int
		Service string
		Metrics []inboxMetric
	}
	payload, _ := args[0].([]byte)
	if err := json.Unmarshal(payload, &batch); err != nil || batch.Version != 1 || batch.Service != "cron" {
		i.t.Errorf("invalid cron envelope: %v", err)
	}
	i.batches = append(i.batches, batch.Metrics)
	return redis.NewCmdResult(int64(0), nil)
}

func (i *inbox) check(batch int, kind, name, outcome string, count int) float64 {
	i.t.Helper()
	var rows []inboxMetric
	for _, r := range i.batches[batch] {
		if r.Name == name {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 || rows[0].Kind != kind || rows[0].Outcome != outcome || rows[0].Count != count {
		i.t.Fatalf("batch %d, metric %s: %+v", batch, name, rows)
	}
	return rows[0].Sum
}

type raidDatabase struct{ db *mongo.Database }

func (d raidDatabase) Database(context.Context, string) (*mongo.Database, error) { return d.db, nil }

// Supply the driver's in-memory wire responses, bypassing both default
// providers. The worker must start telemetry independently of connections.
func emptyRaids(t *testing.T, passes int) raidDatabase {
	t.Helper()
	deployment := drivertest.NewMockDeployment(bson.D{
		{Key: "ok", Value: 1},
		{Key: "cursor", Value: bson.M{"id": int64(0), "ns": "test.raid_analytics_summaries", "firstBatch": bson.A{}}},
	})
	for range passes {
		deployment.AddResponses(bson.D{{Key: "ok", Value: 1}, {Key: "value", Value: nil}})
	}
	opts := options.Client()
	opts.Deployment = deployment
	client, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	return raidDatabase{client.Database("test")}
}

func TestWorkerInbox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, signal := context.WithCancel(t.Context())
		defer signal()
		// Idle passes at 0, 1, 3 and 7 s, first runtime sample at 10 s,
		// then a final pass at 12 s to drain on SIGTERM.
		time.AfterFunc(13*time.Second, signal)
		env := core.NewEnv([]string{"--worker=raid-analytics"})
		env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline", "CRON_SUPERVISOR": "true", "CRON_WORKER_NAME": "raid-analytics"}
		env.Mongo, env.Redis, env.HTTP = emptyRaids(t, 5), nil, nil
		i := &inbox{t: t}
		env.TelemetryPhase = 10 * time.Second
		env.NewTelemetryClient = i.open
		code := run(ctx, env, io.Discard, supervisor.Run, env.Close)
		if code != 0 || i.opens != 1 || i.closes != 1 || len(i.batches) != 2 {
			t.Fatalf("exit %d, opened %d, closed %d, batches %+v", code, i.opens, i.closes, i.batches)
		}
		if i.check(0, "worker", "raid_analytics.health_query", "ok", 1) != 1 ||
			i.check(0, "worker", "raid_analytics.backlog_channels", "ok", 1) != 0 {
			t.Error("unexpected health probe")
		}
		i.check(0, "cron_worker", "raid-analytics.heartbeat", "ok", 1)
		i.check(0, "cron_worker", "raid-analytics.pending", "ok", 1)
		for batch, count := range []int{4, 1} {
			i.check(batch, "cron_worker", "raid-analytics.idle_ms", "ok", count)
			i.check(batch, "worker", "raid_analytics.batch_channels", "idle", count)
			i.check(batch, "queue_run", "raid_analytics.project_batch", "idle", count)
			i.check(batch, "queue_run", "raid_analytics.phase.claimMs", "idle", count)
		}
		for _, suffix := range []string{"rss_bytes", "heap_bytes", "cpu_cores", "event_loop_p99_ms", "telemetry_dropped"} {
			i.check(0, "runtime", "raid_analytics.worker."+suffix, "ok", 1)
		}
	})
}

func TestWorkerInboxOnceAndDryRun(t *testing.T) {
	for _, dry := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			env := core.NewEnv([]string{"--worker", "raid-analytics", "--once"})
			env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
			env.Redis, env.Mongo, env.HTTP, env.Stdout = nil, nil, nil, io.Discard
			want := 1
			if dry {
				want = 0
				env.Args = append(env.Args, "--dry-run")
			} else {
				env.Mongo = emptyRaids(t, 1)
			}
			i := &inbox{t: t}
			env.TelemetryPhase = 10 * time.Second
			env.NewTelemetryClient = i.open
			code := run(t.Context(), env, io.Discard, supervisor.Run, env.Close)
			if code != 0 || i.opens != want || i.closes != want || len(i.batches) != want {
				t.Fatalf("dry %v: exit %d, opened %d, closed %d, batches %+v", dry, code, i.opens, i.closes, i.batches)
			}
			if !dry {
				i.check(0, "worker", "raid_analytics.batch_channels", "idle", 1)
				i.check(0, "worker", "raid_analytics.health_query", "ok", 1)
			}
		})
	}
}

func TestProcessSamplingWithoutSharedLoop(t *testing.T) {
	for args, prefix := range map[string]string{
		"": "cron.index", "--worker roulette-actions": "roulette-actions.worker",
		"--worker=activation-reminder": "activation-reminder.worker",
	} {
		synctest.Test(t, func(t *testing.T) {
			env := core.NewEnv(strings.Fields(args))
			env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
			i := &inbox{t: t}
			env.TelemetryPhase = 10 * time.Second
			env.NewTelemetryClient = i.open
			code := run(t.Context(), env, io.Discard, func(context.Context, *core.Env) error {
				time.Sleep(11 * time.Second)
				return nil
			}, env.Close)
			if code != 0 || i.opens != 1 || i.closes != 1 || len(i.batches) != 1 {
				t.Fatalf("%s: exit %d, opened %d, closed %d, batches %+v", prefix, code, i.opens, i.closes, i.batches)
			}
			i.check(0, "runtime", prefix+".heap_bytes", "ok", 1)
		})
	}
}

// A caller may enter through supervisor.Run directly. An unconfigured
// growth worker idles without opening any providers, even on a real run.
func TestSupervisorWorkerWithoutConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := core.NewEnv([]string{"--worker=growth-delivery", "--once"})
		env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
		env.Mongo, env.Redis, env.HTTP = nil, nil, nil
		i := &inbox{t: t}
		env.TelemetryPhase = 10 * time.Second
		env.NewTelemetryClient = i.open
		err := supervisor.Run(t.Context(), env)
		if err != nil || len(i.batches) != 1 {
			t.Fatalf("worker error %v, batches %+v", err, i.batches)
		}
		i.check(0, "worker", "growth_delivery.batch_events", "idle", 1)
		if err := env.Close(t.Context()); err != nil || i.opens != 1 || i.closes != 1 || len(i.batches) != 1 {
			t.Fatalf("shutdown error %v, opened %d, closed %d, batches %+v", err, i.opens, i.closes, i.batches)
		}
	})
}

type delayedInbox struct {
	*inbox
}

func (i delayedInbox) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	time.Sleep(1500 * time.Millisecond)
	return i.inbox.Eval(ctx, script, keys, args...)
}

func TestNonLoopFailureDrainsBeforeStoresClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := core.NewEnv([]string{"--worker=domain-events"})
		env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
		i := &inbox{t: t}
		env.TelemetryPhase = 10 * time.Second
		env.NewTelemetryClient = func(opts *redis.Options) core.TelemetryClient {
			i.open(opts)
			return delayedInbox{i}
		}
		storesClosed := false
		start := time.Now()
		code := run(t.Context(), env, io.Discard, func(ctx context.Context, e *core.Env) error {
			e.Metrics.Observe("queue_wait", "worker", 1, "ok")
			time.Sleep(10100 * time.Millisecond)
			e.Metrics.Observe("queue_run", "worker", 1, "error")
			return context.Canceled
		}, func(ctx context.Context) error {
			if len(i.batches) != 2 || i.closes != 1 {
				t.Error("pending telemetry at store close")
			}
			storesClosed = true
			return env.Close(ctx)
		})
		if code != 1 || !storesClosed || time.Since(start) != 13*time.Second || len(i.batches) != 2 {
			t.Fatalf("exit %d, closed %v, batches %d after %v", code, storesClosed, len(i.batches), time.Since(start))
		}
		i.check(0, "queue_wait", "worker", "ok", 1)
		i.check(1, "queue_run", "worker", "error", 1)
	})
}
