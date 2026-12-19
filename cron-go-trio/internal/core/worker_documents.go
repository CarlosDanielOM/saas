package core

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// QueueCount describes an indexed, read-only view of waiting documents.
// A hint makes missing indexes fail closed instead of scanning a collection.
type QueueCount struct {
	Collection, Metric string
	Filter             any
	Hint               bson.D
}

// Never connect, create indexes or wait for startup for a health reading.
func (p *mongoProvider) connected() *mongo.Database {
	p.db.mu.Lock()
	defer p.db.mu.Unlock()
	if a := p.db.current; a != nil && !p.db.closed {
		select {
		case <-a.done:
			return a.value
		default:
		}
	}
	return nil
}

// Run only in the existing sampler, never the work path. One deadline for
// all counts. If a probe fails, do not report the prefix of a partial sum.
func (s *workerStats) probeDocuments(now time.Time) {
	if s.consumer || s.queue.Documents == nil {
		return
	}
	p, ok := s.t.env.Mongo.(*mongoProvider)
	if !ok {
		return
	}
	db := p.connected()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Millisecond)
	defer cancel()
	values := Health{}
	const limit = 10000
	for _, q := range s.queue.Documents(now) {
		// The optional last probe examines error text, so never fetch an
		// unbounded set of documents or lose other readings if it times out.
		if q.Metric == "dead_auth" {
			total, known := values["dead"].(int64)
			if !known || total > limit {
				continue
			}
			if total == 0 {
				values[q.Metric] = int64(0)
				continue
			}
		}
		opts := options.Count().SetHint(q.Hint)
		// Pending scans can fetch rows. Only the single-field status index
		// covers dead and processing counts, bounded by the same deadline.
		if q.Metric == "pending" {
			opts.SetLimit(limit + 1)
		}
		n, err := db.Collection(q.Collection).CountDocuments(ctx, q.Filter, opts)
		if err != nil {
			s.record("probe_errors", 1, err)
			if q.Metric == "dead_auth" {
				continue
			}
			return
		}
		prev, _ := values[q.Metric].(int64)
		values[q.Metric] = prev + n
	}
	if n, ok := values["pending"].(int64); ok && n > limit {
		values["pending_min"] = n
		delete(values, "pending")
	}
	workerHealth(s.t.env, values, true)
}
