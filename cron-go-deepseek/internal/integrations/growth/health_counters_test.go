package growth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"dimacron/internal/platform"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type growthTestHealthWrite struct {
	id     string
	update bson.M
}

type growthTestHealthWriter struct {
	mu       sync.Mutex
	writes   []growthTestHealthWrite
	failNext int
}

func (w *growthTestHealthWriter) UpdateOne(_ context.Context, id string, update bson.M) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failNext > 0 {
		w.failNext--
		return errors.New("database down")
	}
	w.writes = append(w.writes, growthTestHealthWrite{id: id, update: update})
	return nil
}

func growthTestMapField(t *testing.T, update bson.M, key, sub string) any {
	t.Helper()
	parent, ok := update[key].(bson.M)
	if !ok {
		t.Fatalf("%s is not bson.M in %#v", key, update)
	}
	return parent[sub]
}

func growthTestUnsavedValue(t *testing.T, unsaved map[string]any, key string) int64 {
	t.Helper()
	switch v := unsaved[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	default:
		t.Fatalf("unsaved %s = %#v", key, unsaved[key])
		return 0
	}
}

func TestHealthCountersProducerHeartbeatAndRetry(t *testing.T) {
	clock := int64(1_800_000_000_000)
	writer := &growthTestHealthWriter{}
	counters := newHealthCounters(healthCounterDeps{
		collection: func(context.Context) (healthWriter, error) { return writer, nil },
		now:        func() int64 { return clock },
		vars:       platform.MapVars{},
		intervalMs: 60_000,
	})
	defer func() { _ = counters.stop(context.Background()) }()
	counters.queued(clock)
	counters.dropped(1)
	if len(writer.writes) != 0 || growthTestUnsavedValue(t, counters.unsaved(), "queued") != 0 {
		t.Fatal("process without producer identity counted events")
	}
	counters.identify("api")
	counters.identify("bot")
	if counters.producer() != "api" {
		t.Fatalf("producer = %q", counters.producer())
	}
	if err := counters.start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := counters.start(context.Background()); err != nil {
		t.Fatalf("start again: %v", err)
	}
	if len(writer.writes) != 1 || writer.writes[0].id != "producer:api" {
		t.Fatalf("start writes = %#v", writer.writes)
	}
	first := writer.writes[0].update
	if growthTestMapField(t, first, "$inc", "queued").(int64) != 0 || growthTestMapField(t, first, "$inc", "dropped").(int64) != 0 {
		t.Fatalf("first inc = %#v", first)
	}
	if !growthTestMapField(t, first, "$max", "last_seen_at").(time.Time).Equal(time.UnixMilli(clock)) {
		t.Fatalf("first last_seen_at = %#v", first)
	}
	if _, ok := first["$max"].(bson.M)["last_event_at"]; ok {
		t.Fatal("absent last_event_at was written")
	}
	if !growthTestMapField(t, first, "$setOnInsert", "since").(time.Time).Equal(time.UnixMilli(clock)) {
		t.Fatalf("first since = %#v", first)
	}
	for i := 0; i < 500; i++ {
		counters.queued(clock + int64(i))
	}
	counters.dropped(2)
	counters.dropped(-5)
	if len(writer.writes) != 1 {
		t.Fatal("queued/dropped wrote before heartbeat")
	}
	clock += 30_000
	_ = counters.beat(context.Background())
	if len(writer.writes) != 1 {
		t.Fatal("beat wrote inside interval")
	}
	clock += 30_000
	writer.failNext = 1
	_ = counters.beat(context.Background())
	if len(writer.writes) != 1 {
		t.Fatal("failed beat wrote")
	}
	if growthTestUnsavedValue(t, counters.unsaved(), "queued") != 500 {
		t.Fatalf("failed flush lost counts: %#v", counters.unsaved())
	}
	_ = counters.beat(context.Background())
	if len(writer.writes) != 1 {
		t.Fatal("failed beat did not throttle retry")
	}
	counters.queued(clock + 1_000)
	clock += 60_000
	_ = counters.beat(context.Background())
	if len(writer.writes) != 2 {
		t.Fatalf("writes = %d", len(writer.writes))
	}
	inc := writer.writes[1].update["$inc"].(bson.M)
	if inc["queued"].(int64) != 501 || inc["dropped"].(int64) != 2 {
		t.Fatalf("retry inc = %#v", inc)
	}
	lastEvent := writer.writes[1].update["$max"].(bson.M)["last_event_at"].(time.Time)
	if !lastEvent.Equal(time.UnixMilli(clock - 59_000)) {
		t.Fatalf("last_event_at = %v", lastEvent)
	}
	counters.queued(clock)
	clock += 10_000
	done := make(chan error, 2)
	go func() { done <- counters.stop(context.Background()) }()
	go func() { done <- counters.stop(context.Background()) }()
	<-done
	<-done
	if len(writer.writes) != 3 {
		t.Fatalf("stop writes = %d", len(writer.writes))
	}
	if err := counters.start(context.Background()); err != nil {
		t.Fatalf("start after stop: %v", err)
	}
	if len(writer.writes) != 3 {
		t.Fatal("start after stop wrote")
	}
}

func TestHealthCountersCronLazyAndQueueSettlement(t *testing.T) {
	clock := int64(1_800_000_000_000)
	writer := &growthTestHealthWriter{}
	counters := newHealthCounters(healthCounterDeps{
		collection: func(context.Context) (healthWriter, error) { return writer, nil },
		now:        func() int64 { return clock },
		vars:       platform.MapVars{"CRON_SUPERVISOR": "true"},
		intervalMs: 60_000,
	})
	counters.dropped()
	if counters.producer() != "cron" {
		t.Fatalf("producer = %q", counters.producer())
	}
	_ = counters.stop(context.Background())
	if len(writer.writes) != 1 || writer.writes[0].id != "producer:cron" {
		t.Fatalf("cron writes = %#v", writer.writes)
	}
	if writer.writes[0].update["$inc"].(bson.M)["dropped"].(int64) != 1 {
		t.Fatalf("cron dropped = %#v", writer.writes[0].update)
	}

	queueWriter := &growthTestHealthWriter{}
	queues := newHealthCounters(healthCounterDeps{
		collection: func(context.Context) (healthWriter, error) { return queueWriter, nil },
		now:        func() int64 { return clock },
		vars:       platform.MapVars{},
	})
	_ = queues.settled(context.Background(), "runtime", 0, 0)
	if len(queueWriter.writes) != 0 {
		t.Fatal("idle settled wrote")
	}
	queues.ack("runtime", 98, 2)
	queues.ack("runtime", 1, -1)
	queues.ack("product", 3, 0)
	_ = queues.settled(context.Background(), "runtime", 1, 2)
	if len(queueWriter.writes) != 1 || queueWriter.writes[0].id != "queue:runtime" {
		t.Fatalf("runtime settled = %#v", queueWriter.writes)
	}
	inc := queueWriter.writes[0].update["$inc"].(bson.M)
	if inc["accepted"].(int64) != 99 || inc["deduplicated"].(int64) != 2 ||
		inc["rejected"].(int64) != 1 || inc["exhausted"].(int64) != 2 {
		t.Fatalf("runtime inc = %#v", inc)
	}
	queueWriter.failNext = 1
	_ = queues.settled(context.Background(), "product", 0, 0)
	unsaved := queues.unsaved()["queues"].(map[string]any)["product"].(map[string]int64)
	if unsaved["accepted"] != 3 || unsaved["deduplicated"] != 0 || unsaved["rejected"] != 0 || unsaved["exhausted"] != 0 {
		t.Fatalf("failed product settle = %#v", unsaved)
	}
	_ = queues.settled(context.Background(), "product", 0, 1)
	if len(queueWriter.writes) != 2 || queueWriter.writes[1].id != "queue:product" {
		t.Fatalf("product settled = %#v", queueWriter.writes)
	}
	productInc := queueWriter.writes[1].update["$inc"].(bson.M)
	if productInc["accepted"].(int64) != 3 || productInc["deduplicated"].(int64) != 0 ||
		productInc["rejected"].(int64) != 0 || productInc["exhausted"].(int64) != 1 {
		t.Fatalf("product inc = %#v", productInc)
	}
	if _, ok := queueWriter.writes[1].update["$max"].(bson.M)["updated_at"]; !ok {
		t.Fatalf("updated_at missing: %#v", queueWriter.writes[1].update)
	}
	if !growthTestMapField(t, queueWriter.writes[1].update, "$setOnInsert", "since").(time.Time).Equal(time.UnixMilli(clock)) {
		t.Fatalf("since = %#v", queueWriter.writes[1].update)
	}

	stopWriter := &growthTestHealthWriter{}
	stopping := newHealthCounters(healthCounterDeps{
		collection: func(context.Context) (healthWriter, error) { return stopWriter, nil },
		now:        func() int64 { return clock },
		vars:       platform.MapVars{},
	})
	stopping.ack("product", 2, 1)
	stopWriter.failNext = 1
	_ = stopping.settled(context.Background(), "product", 0, 0)
	_ = stopping.stop(context.Background())
	if len(stopWriter.writes) != 1 || stopWriter.writes[0].id != "queue:product" {
		t.Fatalf("stop retry = %#v", stopWriter.writes)
	}
	inc = stopWriter.writes[0].update["$inc"].(bson.M)
	if inc["accepted"].(int64) != 2 || inc["deduplicated"].(int64) != 1 {
		t.Fatalf("stop inc = %#v", inc)
	}
}
