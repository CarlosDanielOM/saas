package growth

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/platform"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	GrowthHealthCollection = "growth_health"
	GrowthHeartbeatMs      = int64(60_000)
	healthWriteTimeoutMs   = int64(3_000)
)

var growthProducers = []string{"api", "bot", "cron"}
var growthQueues = []string{"runtime", "product"}

var growthQueueCollections = map[string]string{
	"runtime": "growth_outbox",
	"product": "growth_product_outbox",
}

type healthWriter interface {
	UpdateOne(ctx context.Context, id string, update bson.M) error
}

type queueTotals struct {
	Accepted     int64
	Deduplicated int64
	Rejected     int64
	Exhausted    int64
}

type healthCounterDeps struct {
	collection func(ctx context.Context) (healthWriter, error)
	now        func() int64
	vars       platform.Vars
	intervalMs int64
}

type healthCounters struct {
	mu         sync.Mutex
	collection func(ctx context.Context) (healthWriter, error)
	now        func() int64
	vars       platform.Vars
	intervalMs int64

	name     string
	started  bool
	stopped  bool
	stopDone chan struct{}

	timerStop chan struct{}
	timerDone chan struct{}
	inflight  chan struct{}

	lastBeatSet bool
	lastBeat    int64

	pendingQueued  int64
	pendingDropped int64
	lastEventAt    int64

	queues map[string]*queueTotals
}

func growthAddCount(n int64) int64 {
	if n > 0 && n <= 9007199254740991 {
		return n
	}
	return 0
}

func growthEnvNowMs(env *platform.Env) int64 {
	if env != nil && env.Clock != nil {
		return env.Clock.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func newHealthCounters(deps healthCounterDeps) *healthCounters {
	now := deps.now
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	interval := deps.intervalMs
	if interval <= 0 {
		interval = GrowthHeartbeatMs
	}
	return &healthCounters{
		collection: deps.collection,
		now:        now,
		vars:       deps.vars,
		intervalMs: interval,
		queues: map[string]*queueTotals{
			"runtime": {},
			"product": {},
		},
	}
}

func newEnvHealthCounters(env *platform.Env) *healthCounters {
	var vars platform.Vars
	if env != nil {
		vars = env.Vars
	}
	return newHealthCounters(healthCounterDeps{
		now:  func() int64 { return growthEnvNowMs(env) },
		vars: vars,
		collection: func(ctx context.Context) (healthWriter, error) {
			if env == nil {
				return nil, newGrowthError("growth database unavailable")
			}
			db, err := growthDatabase(ctx, env)
			if err != nil {
				return nil, err
			}
			return &mongoHealthUpdateWriter{coll: db.Collection(GrowthHealthCollection)}, nil
		},
	})
}

type mongoHealthUpdateWriter struct {
	coll *mongo.Collection
}

func (w *mongoHealthUpdateWriter) UpdateOne(ctx context.Context, id string, update bson.M) error {
	_, err := w.coll.UpdateOne(ctx, bson.M{"_id": id}, update, options.UpdateOne().SetUpsert(true))
	return err
}

// identify mirrors counters.identify: first name wins.
func (hc *healthCounters) identify(service string) {
	if !containsString(growthProducers, service) {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.name == "" {
		hc.name = service
	}
}

func (hc *healthCounters) producerLocked() string {
	if hc.name == "" && hc.vars != nil && hc.vars.Get("CRON_SUPERVISOR") == "true" {
		hc.name = "cron"
	}
	return hc.name
}

func (hc *healthCounters) producer() string {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	return hc.producerLocked()
}

func (hc *healthCounters) armLocked() {
	if hc.timerStop != nil || hc.stopped {
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	hc.timerStop = stop
	hc.timerDone = done
	interval := time.Duration(hc.intervalMs) * time.Millisecond
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = hc.flush(context.Background())
			case <-stop:
				return
			}
		}
	}()
}

func (hc *healthCounters) start(ctx context.Context) error {
	hc.mu.Lock()
	if hc.producerLocked() == "" || hc.stopped || hc.started {
		hc.mu.Unlock()
		return nil
	}
	hc.started = true
	hc.armLocked()
	hc.mu.Unlock()
	return hc.flush(ctx)
}

func (hc *healthCounters) flush(ctx context.Context) error {
	hc.mu.Lock()
	who := hc.producerLocked()
	if who == "" {
		hc.mu.Unlock()
		return nil
	}
	if hc.inflight != nil {
		done := hc.inflight
		hc.mu.Unlock()
		<-done
		return nil
	}
	queued := hc.pendingQueued
	dropped := hc.pendingDropped
	last := hc.lastEventAt
	hc.pendingQueued = 0
	hc.pendingDropped = 0
	hc.lastEventAt = 0
	at := hc.now()
	atTime := time.UnixMilli(at).UTC()
	hc.lastBeat = at
	hc.lastBeatSet = true
	done := make(chan struct{})
	hc.inflight = done
	hc.mu.Unlock()

	update := bson.M{
		"$inc":         bson.M{"queued": queued, "dropped": dropped},
		"$max":         bson.M{"last_seen_at": atTime},
		"$setOnInsert": bson.M{"since": atTime},
	}
	if last > 0 {
		update["$max"].(bson.M)["last_event_at"] = time.UnixMilli(last).UTC()
	}
	var writeErr error
	if hc.collection == nil {
		writeErr = newGrowthError("growth database unavailable")
	} else {
		writeCtx, cancel := context.WithTimeout(ctx, time.Duration(healthWriteTimeoutMs)*time.Millisecond)
		writer, err := hc.collection(writeCtx)
		if err != nil {
			writeErr = err
		} else {
			writeErr = writer.UpdateOne(writeCtx, "producer:"+who, update)
		}
		cancel()
	}
	hc.mu.Lock()
	if writeErr != nil {
		hc.pendingQueued += queued
		hc.pendingDropped += dropped
		if last > hc.lastEventAt {
			hc.lastEventAt = last
		}
	}
	if hc.inflight == done {
		hc.inflight = nil
		close(done)
	}
	hc.mu.Unlock()
	return nil
}

func (hc *healthCounters) queued(at int64) {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.producerLocked() == "" {
		return
	}
	hc.pendingQueued++
	if at > hc.lastEventAt {
		hc.lastEventAt = at
	}
	hc.armLocked()
}

func (hc *healthCounters) dropped(counts ...int64) {
	n := int64(1)
	if len(counts) > 0 {
		n = counts[0]
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.producerLocked() == "" {
		return
	}
	hc.pendingDropped += growthAddCount(n)
	hc.armLocked()
}

func (hc *healthCounters) beat(ctx context.Context) error {
	hc.mu.Lock()
	if hc.producerLocked() == "" || hc.stopped || (hc.lastBeatSet && hc.now()-hc.lastBeat < hc.intervalMs) {
		hc.mu.Unlock()
		return nil
	}
	hc.mu.Unlock()
	return hc.flush(ctx)
}

func (hc *healthCounters) stop(ctx context.Context) error {
	hc.mu.Lock()
	if hc.stopped {
		done := hc.stopDone
		hc.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	var timerDone chan struct{}
	if hc.timerStop != nil {
		close(hc.timerStop)
		timerDone = hc.timerDone
		hc.timerStop = nil
		hc.timerDone = nil
	}
	hc.stopped = true
	done := make(chan struct{})
	hc.stopDone = done
	hc.mu.Unlock()
	if timerDone != nil {
		<-timerDone
	}

	for {
		hc.mu.Lock()
		inf := hc.inflight
		hc.mu.Unlock()
		if inf == nil {
			break
		}
		<-inf
	}
	_ = hc.flush(ctx)
	_ = hc.settled(ctx, "runtime", 0, 0)
	_ = hc.settled(ctx, "product", 0, 0)
	close(done)
	return nil
}

func (hc *healthCounters) ack(queue string, accepted, deduplicated int64) {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	q := hc.queues[queue]
	if q == nil {
		return
	}
	q.Accepted += growthAddCount(accepted)
	q.Deduplicated += growthAddCount(deduplicated)
}

func (hc *healthCounters) settled(ctx context.Context, queue string, rejected, exhausted int64) error {
	hc.mu.Lock()
	q := hc.queues[queue]
	if q == nil {
		hc.mu.Unlock()
		return nil
	}
	q.Rejected += growthAddCount(rejected)
	q.Exhausted += growthAddCount(exhausted)
	if q.Accepted == 0 && q.Deduplicated == 0 && q.Rejected == 0 && q.Exhausted == 0 {
		hc.mu.Unlock()
		return nil
	}
	snap := *q
	hc.queues[queue] = &queueTotals{}
	at := hc.now()
	atTime := time.UnixMilli(at).UTC()
	hc.mu.Unlock()

	update := bson.M{
		"$inc": bson.M{
			"accepted": snap.Accepted, "deduplicated": snap.Deduplicated,
			"rejected": snap.Rejected, "exhausted": snap.Exhausted,
		},
		"$max":         bson.M{"updated_at": atTime},
		"$setOnInsert": bson.M{"since": atTime},
	}
	var writeErr error
	if hc.collection == nil {
		writeErr = newGrowthError("growth database unavailable")
	} else {
		writeCtx, cancel := context.WithTimeout(ctx, time.Duration(healthWriteTimeoutMs)*time.Millisecond)
		writer, err := hc.collection(writeCtx)
		if err != nil {
			writeErr = err
		} else {
			writeErr = writer.UpdateOne(writeCtx, "queue:"+queue, update)
		}
		cancel()
	}
	if writeErr != nil {
		hc.mu.Lock()
		cur := hc.queues[queue]
		cur.Accepted += snap.Accepted
		cur.Deduplicated += snap.Deduplicated
		cur.Rejected += snap.Rejected
		cur.Exhausted += snap.Exhausted
		hc.mu.Unlock()
	}
	return nil
}

func (hc *healthCounters) unsaved() map[string]any {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	rt := *hc.queues["runtime"]
	pr := *hc.queues["product"]
	return map[string]any{
		"queued": hc.pendingQueued, "dropped": hc.pendingDropped, "lastEventAt": hc.lastEventAt,
		"queues": map[string]any{
			"runtime": map[string]int64{"accepted": rt.Accepted, "deduplicated": rt.Deduplicated, "rejected": rt.Rejected, "exhausted": rt.Exhausted},
			"product": map[string]int64{"accepted": pr.Accepted, "deduplicated": pr.Deduplicated, "rejected": pr.Rejected, "exhausted": pr.Exhausted},
		},
	}
}
