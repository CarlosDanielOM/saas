package growth

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type heartbeat struct {
	env                 *core.Env
	mu                  sync.Mutex
	queued, dropped     int
	lastEvent, lastBeat time.Time
}

func (h *heartbeat) count(stored bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if stored {
		h.queued++
		if at := h.env.Clock.Now(); at.After(h.lastEvent) {
			h.lastEvent = at
		}
	} else {
		h.dropped++
	}
}

func healthWrite(ctx context.Context, db *mongo.Database, id string, at time.Time, counts, dates M) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := db.Collection("growth_health").UpdateOne(ctx, M{"_id": id}, M{"$inc": counts, "$max": dates, "$setOnInsert": M{"since": at}}, options.UpdateOne().SetUpsert(true))
	return err == nil
}

func (h *heartbeat) beat(ctx context.Context, db *mongo.Database, force bool) {
	h.flush(force, func(at time.Time, counts, dates M) bool {
		return healthWrite(ctx, db, "producer:cron", at, counts, dates)
	})
}

func (h *heartbeat) flush(force bool, write func(time.Time, M, M) bool) {
	at := h.env.Clock.Now()
	h.mu.Lock()
	if !force && !h.lastBeat.IsZero() && at.Sub(h.lastBeat) < time.Minute {
		h.mu.Unlock()
		return
	}
	q, d, last := h.queued, h.dropped, h.lastEvent
	h.lastBeat, h.queued, h.dropped, h.lastEvent = at, 0, 0, time.Time{}
	h.mu.Unlock()
	dates := M{"last_seen_at": at}
	if !last.IsZero() {
		dates["last_event_at"] = last
	}
	if !write(at, M{"queued": q, "dropped": d}, dates) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.queued += q
		h.dropped += d
		if last.After(h.lastEvent) {
			h.lastEvent = last
		}
	}
}

type queueCounts struct{ accepted, duplicates, rejected, exhausted int }

func (q *queueCounts) settle(ctx context.Context, db *mongo.Database, at time.Time) {
	if *q == (queueCounts{}) {
		return
	}
	counts := M{"accepted": q.accepted, "deduplicated": q.duplicates, "rejected": q.rejected, "exhausted": q.exhausted}
	if healthWrite(ctx, db, "queue:runtime", at, counts, M{"updated_at": at}) {
		*q = queueCounts{}
	}
}
