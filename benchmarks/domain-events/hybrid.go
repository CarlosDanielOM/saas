package main

// Valkey selects candidates only. A durable MongoDB delivery exists before
// publication, and only the MongoDB claim can authorize the handler.
import (
	"context"
	"sync/atomic"
	"time"

	"dimacron/internal/domain"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type scheduler struct {
	c                               *redis.Client
	retryAt                         atomic.Int64
	hits, fallback, stale, failures atomic.Int64
}

func (s *scheduler) available() bool { return time.Now().UnixMilli() >= s.retryAt.Load() }
func (s *scheduler) failed(err error) bool {
	if err == nil {
		return false
	}
	s.failures.Add(1)
	s.retryAt.Store(time.Now().Add(time.Second).UnixMilli())
	return true
}

var publishIDs = redis.NewScript(`
for i=1,#ARGV,3 do
 redis.call('ZADD',ARGV[i],'NX',ARGV[i+1],ARGV[i+2])
end
return 1`)

func (s *scheduler) publish(c context.Context, args []any) {
	if len(args) > 0 && s.available() {
		s.failed(publishIDs.Run(c, s.c, nil, args...).Err())
	}
}

func (s *scheduler) ready(c context.Context, q *nativeQueue, d domain.Definition) ([]receipt, []string, error) {
	var ids []string
	if s.available() {
		found, err := s.c.ZRange(c, "ready:"+d.ID, 0, int64(q.Batch)-1).Result()
		if !s.failed(err) {
			ids = found
		}
	}
	if len(ids) > 0 {
		keys := make([]bson.ObjectID, len(ids))
		for i, key := range ids {
			keys[i] = oid(key)
		}
		// Never run an old, expired or already-completed hint on its own authority.
		rows, err := q.mongoReady(c, d, keys...)
		if err != nil {
			return nil, nil, err
		}
		s.hits.Add(int64(len(rows)))
		s.stale.Add(int64(len(ids) - len(rows)))
		if len(rows) > 0 {
			return rows, ids, nil
		}
	}
	// No usable hint. This also covers lost Redis state and expired claims.
	rows, err := q.mongoReady(c, d)
	s.fallback.Add(int64(len(rows)))
	return rows, ids, err
}

func (s *scheduler) ack(c context.Context, d domain.Definition, ids []string) {
	// Cleanup is optional and happens only after durable MongoDB results.
	if len(ids) > 0 && s.available() {
		s.failed(s.c.ZRem(c, "ready:"+d.ID, ids).Err())
	}
}

func (s *scheduler) verify(defs []domain.Definition, t *totals) {
	for _, d := range defs {
		n, err := s.c.ZCard(ctx, "ready:"+d.ID).Result()
		check(err)
		assert(n == 0, "undrained hints ", d.ID, n)
	}
	t.Hinted = s.hits.Load()
	assert(t.Hinted == int64(t.Deliveries) && s.failures.Load() == 0 && s.stale.Load() == 0 && s.fallback.Load() == 0, "expected healthy scheduling in throughput test")
	valkeyStats(s.c, t)
}
