package growth

import (
	"context"
	"errors"
	"sync"
	"time"

	"dimacron/internal/platform"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func growthInt64Ptr(v int64) *int64 { return &v }

func (c *Client) drainRole(ctx context.Context, role string) (platform.GrowthDrain, error) {
	if c == nil {
		return platform.GrowthDrain{}, newGrowthError("missing growth delivery role")
	}
	url := growthVar(c.env, "GROWTH_URL")
	keyVar := "GROWTH_INGEST_KEY"
	if role == "product" {
		keyVar = "GROWTH_PRODUCT_KEY"
	}
	key := growthVar(c.env, keyVar)
	if key == "" || url != ExpectedGrowthURL {
		return platform.GrowthDrain{}, newGrowthError("missing growth delivery role")
	}
	cols, err := c.growthCollections(ctx)
	if err != nil {
		return platform.GrowthDrain{}, err
	}
	coll := cols.runtime
	if role == "product" {
		coll = cols.product
	}
	var doer growthHTTPDoer
	if c.env != nil {
		doer = c.env.HTTP
	}
	var deduplicatedTotal int64
	send, err := NewFetchDelivery(FetchDeliveryConfig{
		Role:      role,
		URL:       url,
		IngestKey: key,
		TimeoutMs: 4_000,
		Doer:      doer,
		OnAck: func(accepted, deduplicated int64) {
			c.counters.ack(role, accepted, deduplicated)
			deduplicatedTotal += deduplicated
		},
	})
	if err != nil {
		return platform.GrowthDrain{}, err
	}
	report, err := DeliverGrowthOutbox(ctx, newMongoOutbox(coll), send, PassOptions{
		BudgetMs:     growthInt64Ptr(12_000),
		LeaseMs:      growthInt64Ptr(90_000),
		MaxAttempts:  growthInt64Ptr(100),
		BackoffMaxMs: growthInt64Ptr(7_200_000),
		Now:          func() int64 { return c.growthNowMs() },
	})
	// Preserve positive ACKs even when finalization or a later claim fails.
	_ = c.counters.settled(ctx, role, int64(report.Rejected), int64(report.Exhausted))
	if err != nil {
		return platform.GrowthDrain{}, err
	}
	failed := report.Halted || report.Retried > 0 || report.Rejected > 0 || report.Exhausted > 0
	return platform.GrowthDrain{
		Claimed:      report.Claimed,
		Sent:         report.Sent,
		Deduplicated: int(deduplicatedTotal),
		Rejected:     report.Rejected,
		Retried:      report.Retried,
		Exhausted:    report.Exhausted,
		Deferred:     report.Deferred,
		Requests:     report.Requests,
		Halted:       report.Halted,
		Failed:       failed,
	}, nil
}

// DrainRuntime drains the runtime queue once with a 12 s delivery budget and a
// 90 s lease, persisting engine ACKs and dead counts once per pass.
func (c *Client) DrainRuntime(ctx context.Context) (platform.GrowthDrain, error) {
	if c == nil {
		return platform.GrowthDrain{}, newGrowthError("missing growth delivery role")
	}
	return c.drainRole(ctx, "runtime")
}

// DeliveryHealth reports the runtime queue backlog, dead count and oldest due
// age in milliseconds. Each read is bounded to 1500 ms; errors propagate.
func (c *Client) DeliveryHealth(ctx context.Context) (map[string]any, error) {
	if c == nil {
		return nil, newGrowthError("growth database unavailable")
	}
	cols, err := c.growthCollections(ctx)
	if err != nil {
		return nil, err
	}
	now := c.growthNowMs()
	nowTime := time.UnixMilli(now).UTC()
	due := bson.M{"next_at": bson.M{"$lte": nowTime}, "expires_at": bson.M{"$gt": nowTime}}
	deadFilter := bson.M{"next_at": DeadAt()}

	var (
		backlog  int64
		dead     int64
		oldest   *time.Time
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	setErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}
	readCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, 1500*time.Millisecond)
	}
	wg.Add(3)
	go func() {
		defer wg.Done()
		opCtx, cancel := readCtx()
		defer cancel()
		n, err := cols.runtime.CountDocuments(opCtx, due, options.Count().SetLimit(1_000_000))
		if err != nil {
			setErr(err)
			return
		}
		backlog = n
	}()
	go func() {
		defer wg.Done()
		opCtx, cancel := readCtx()
		defer cancel()
		n, err := cols.runtime.CountDocuments(opCtx, deadFilter, options.Count().SetLimit(1_000_000))
		if err != nil {
			setErr(err)
			return
		}
		dead = n
	}()
	go func() {
		defer wg.Done()
		opCtx, cancel := readCtx()
		defer cancel()
		var doc struct {
			NextAt time.Time `bson:"next_at"`
		}
		err := cols.runtime.FindOne(opCtx, due,
			options.FindOne().SetSort(bson.D{{Key: "next_at", Value: 1}}).SetProjection(bson.M{"next_at": 1}),
		).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return
		}
		if err != nil {
			setErr(err)
			return
		}
		t := doc.NextAt
		oldest = &t
	}()
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	var oldestMs any
	if oldest != nil {
		oldestMs = now - oldest.UnixMilli()
	}
	return map[string]any{
		"backlog":       backlog,
		"dead":          dead,
		"oldest_due_ms": oldestMs,
	}, nil
}
