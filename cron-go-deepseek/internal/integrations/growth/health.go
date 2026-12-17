package growth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const HealthCountCap = int64(1_000_000)

const (
	commercialStateCollection = "growth_commercial_state"
	healthReadTimeoutMs       = int64(1_500)
)

// GrowthHealth mirrors the owner health report shape.
type GrowthHealth struct {
	AsOf       string                   `json:"as_of"`
	Producers  []GrowthHealthProducer   `json:"producers"`
	Queues     []GrowthHealthQueue      `json:"queues"`
	Commercial []GrowthHealthCommercial `json:"commercial"`
}

type GrowthHealthProducer struct {
	Name        string  `json:"name"`
	LastSeenAt  *string `json:"last_seen_at"`
	LastEventAt *string `json:"last_event_at"`
	Queued      int64   `json:"queued"`
	Dropped     int64   `json:"dropped"`
}

type GrowthHealthQueue struct {
	Name             string `json:"name"`
	Pending          int64  `json:"pending"`
	Dead             int64  `json:"dead"`
	OldestDueSeconds *int64 `json:"oldest_due_seconds"`
	Accepted         int64  `json:"accepted"`
	Deduplicated     int64  `json:"deduplicated"`
	Rejected         int64  `json:"rejected"`
	Exhausted        int64  `json:"exhausted"`
}

type GrowthHealthCommercial struct {
	Source       string  `json:"source"`
	CutoffAt     string  `json:"cutoff_at"`
	LastScanAt   *string `json:"last_scan_at"`
	Accepted     int64   `json:"accepted"`
	Deduplicated int64   `json:"deduplicated"`
	Rejected     int64   `json:"rejected"`
	Failures     int64   `json:"failures"`
	Halted       bool    `json:"halted"`
	LagSeconds   *int64  `json:"lag_seconds"`
}

// HealthReadCollection is the narrow read-only collection surface used by the
// health report; offline tests provide an in-memory implementation.
type HealthReadCollection interface {
	Find(ctx context.Context, filter, projection any) ([]bson.M, error)
	FindOne(ctx context.Context, filter, sort, projection any) (bson.M, error)
	CountDocuments(ctx context.Context, filter any, limit int64) (int64, error)
}

// HealthDB is the database used by the health report.
type HealthDB interface {
	Collection(name string) HealthReadCollection
}

// GrowthHealthOptions allows tests to inject a fake database and clock.
type GrowthHealthOptions struct {
	DB  HealthDB
	Now func() int64
}

type mongoHealthReadCollection struct {
	coll *mongo.Collection
}

func (c *mongoHealthReadCollection) Find(ctx context.Context, filter, projection any) ([]bson.M, error) {
	opts := options.Find()
	if projection != nil {
		opts.SetProjection(projection)
	}
	cur, err := c.coll.Find(ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var docs []bson.M
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	return docs, nil
}

func (c *mongoHealthReadCollection) FindOne(ctx context.Context, filter, sort, projection any) (bson.M, error) {
	opts := options.FindOne()
	if sort != nil {
		opts.SetSort(sort)
	}
	if projection != nil {
		opts.SetProjection(projection)
	}
	var doc bson.M
	err := c.coll.FindOne(ctx, filter, opts).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return doc, nil
}

func (c *mongoHealthReadCollection) CountDocuments(ctx context.Context, filter any, limit int64) (int64, error) {
	opts := options.Count()
	if limit > 0 {
		opts.SetLimit(limit)
	}
	return c.coll.CountDocuments(ctx, filter, opts)
}

type growthMongoHealthDB struct {
	db *mongo.Database
}

func (d *growthMongoHealthDB) Collection(name string) HealthReadCollection {
	return &mongoHealthReadCollection{coll: d.db.Collection(name)}
}

// Health returns the owner read-only growth pipeline health report.
func (c *Client) Health(ctx context.Context) (GrowthHealth, error) {
	if c == nil {
		return GrowthHealth{}, newGrowthError("growth database unavailable")
	}
	db, err := growthDatabase(ctx, c.env)
	if err != nil {
		return GrowthHealth{}, err
	}
	return GrowthHealthReport(ctx, GrowthHealthOptions{
		DB:  &growthMongoHealthDB{db: db},
		Now: func() int64 { return c.growthNowMs() },
	})
}

func healthIso(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format("2006-01-02T15:04:05.000Z")
	return &s
}

func healthCountValue(v any) int64 {
	if v == nil {
		return 0
	}
	n, ok := growthSafeInteger(v)
	if !ok {
		return 0
	}
	if n <= 0 {
		return 0
	}
	if n > 9007199254740991 {
		return 9007199254740991
	}
	return n
}

func healthDateValue(v any, never time.Time) *time.Time {
	t := doc.Time(v)
	if t.IsZero() || !t.Before(never) {
		return nil
	}
	return &t
}

func healthSeconds(ms int64) int64 {
	if ms <= 0 {
		return 0
	}
	seconds := ms / 1000
	if seconds < 0 {
		return 0
	}
	return seconds
}

func healthMapValue(m bson.M, key string) any {
	if m == nil {
		return nil
	}
	return doc.Get(m, key)
}

func healthIDString(v any) string {
	switch id := v.(type) {
	case string:
		return id
	case nil:
		return ""
	default:
		return fmt.Sprint(id)
	}
}

// GrowthHealthReport mirrors growthHealth(options) from health.ts.
func GrowthHealthReport(ctx context.Context, options GrowthHealthOptions) (GrowthHealth, error) {
	if options.DB == nil {
		return GrowthHealth{}, newGrowthError("growth database unavailable")
	}
	nowFn := options.Now
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixMilli() }
	}
	at := nowFn()
	nowTime := time.UnixMilli(at).UTC()
	never := DeadAt()

	healthColl := options.DB.Collection(GrowthHealthCollection)
	commercialColl := options.DB.Collection(commercialStateCollection)
	ids := []string{
		"producer:api", "producer:bot", "producer:cron",
		"queue:runtime", "queue:product",
	}

	type queueRead struct {
		pending int64
		dead    int64
		oldest  *time.Time
	}
	queueCollections := []string{growthQueueCollections["runtime"], growthQueueCollections["product"]}
	reads := make([]queueRead, len(queueCollections))
	var docs []bson.M
	var commercialDocs []bson.M
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup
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
		return context.WithTimeout(ctx, time.Duration(healthReadTimeoutMs)*time.Millisecond)
	}
	wg.Add(2 + len(queueCollections)*3)
	go func() {
		defer wg.Done()
		opCtx, cancel := readCtx()
		defer cancel()
		got, err := healthColl.Find(opCtx,
			bson.M{"_id": bson.M{"$in": ids}},
			bson.M{"_id": 1, "queued": 1, "dropped": 1, "last_seen_at": 1, "last_event_at": 1, "accepted": 1, "deduplicated": 1, "rejected": 1, "exhausted": 1},
		)
		if err != nil {
			setErr(err)
			return
		}
		docs = got
	}()
	go func() {
		defer wg.Done()
		opCtx, cancel := readCtx()
		defer cancel()
		got, err := commercialColl.Find(opCtx,
			bson.M{"_id": bson.M{"$in": []string{"polar", "usage"}}},
			bson.M{"_id": 1, "cutoff_at": 1, "totals": 1, "failures": 1, "halted": 1, "last_scan_at": 1, "scanned_through": 1},
		)
		if err != nil {
			setErr(err)
			return
		}
		commercialDocs = got
	}()
	for i, name := range queueCollections {
		i, name := i, name
		outbox := options.DB.Collection(name)
		due := bson.M{"next_at": bson.M{"$lte": nowTime}, "expires_at": bson.M{"$gt": nowTime}}
		go func() {
			defer wg.Done()
			opCtx, cancel := readCtx()
			defer cancel()
			n, err := outbox.CountDocuments(opCtx,
				bson.M{"next_at": bson.M{"$lt": never}, "expires_at": bson.M{"$gt": nowTime}},
				HealthCountCap,
			)
			if err != nil {
				setErr(err)
				return
			}
			reads[i].pending = healthCountValue(n)
		}()
		go func() {
			defer wg.Done()
			opCtx, cancel := readCtx()
			defer cancel()
			n, err := outbox.CountDocuments(opCtx, bson.M{"next_at": never}, HealthCountCap)
			if err != nil {
				setErr(err)
				return
			}
			reads[i].dead = healthCountValue(n)
		}()
		go func() {
			defer wg.Done()
			opCtx, cancel := readCtx()
			defer cancel()
			doc, err := outbox.FindOne(opCtx, due,
				bson.D{{Key: "next_at", Value: 1}},
				bson.M{"_id": 0, "next_at": 1},
			)
			if err != nil {
				setErr(err)
				return
			}
			if doc == nil {
				return
			}
			if dueTime := healthDateValue(doc["next_at"], never); dueTime != nil {
				t := *dueTime
				reads[i].oldest = &t
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return GrowthHealth{}, firstErr
	}

	byID := map[string]bson.M{}
	for _, d := range docs {
		byID[healthIDString(d["_id"])] = d
	}
	producers := make([]GrowthHealthProducer, 0, len(growthProducers))
	for _, name := range growthProducers {
		d := byID["producer:"+name]
		lastSeen := healthDateValue(healthMapValue(d, "last_seen_at"), never)
		lastEvent := healthDateValue(healthMapValue(d, "last_event_at"), never)
		producers = append(producers, GrowthHealthProducer{
			Name:        name,
			LastSeenAt:  healthIso(lastSeen),
			LastEventAt: healthIso(lastEvent),
			Queued:      healthCountValue(healthMapValue(d, "queued")),
			Dropped:     healthCountValue(healthMapValue(d, "dropped")),
		})
	}
	queues := make([]GrowthHealthQueue, 0, len(growthQueues))
	for i, name := range growthQueues {
		d := byID["queue:"+name]
		read := reads[i]
		var oldestSeconds *int64
		if read.oldest != nil {
			s := healthSeconds(at - read.oldest.UnixMilli())
			oldestSeconds = &s
		}
		queues = append(queues, GrowthHealthQueue{
			Name:             name,
			Pending:          read.pending,
			Dead:             read.dead,
			OldestDueSeconds: oldestSeconds,
			Accepted:         healthCountValue(healthMapValue(d, "accepted")),
			Deduplicated:     healthCountValue(healthMapValue(d, "deduplicated")),
			Rejected:         healthCountValue(healthMapValue(d, "rejected")),
			Exhausted:        healthCountValue(healthMapValue(d, "exhausted")),
		})
	}
	commercialByID := map[string]bson.M{}
	for _, d := range commercialDocs {
		commercialByID[healthIDString(d["_id"])] = d
	}
	commercial := make([]GrowthHealthCommercial, 0, 2)
	for _, source := range []string{"polar", "usage"} {
		d, ok := commercialByID[source]
		if !ok {
			continue
		}
		cutoff := healthDateValue(d["cutoff_at"], never)
		if cutoff == nil {
			continue
		}
		totals := doc.Map(d, "totals")
		scan := healthDateValue(d["last_scan_at"], never)
		through := healthDateValue(d["scanned_through"], never)
		var lagSeconds *int64
		if scan != nil && through != nil {
			s := healthSeconds(at - through.UnixMilli())
			lagSeconds = &s
		}
		commercial = append(commercial, GrowthHealthCommercial{
			Source:       source,
			CutoffAt:     cutoff.UTC().Format("2006-01-02T15:04:05.000Z"),
			LastScanAt:   healthIso(scan),
			Accepted:     healthCountValue(healthMapValue(totals, "accepted")),
			Deduplicated: healthCountValue(healthMapValue(totals, "deduplicated")),
			Rejected:     healthCountValue(healthMapValue(totals, "rejected")),
			Failures:     healthCountValue(d["failures"]),
			Halted:       doc.Bool(d, "halted"),
			LagSeconds:   lagSeconds,
		})
	}

	return GrowthHealth{
		AsOf:       nowTime.Format("2006-01-02T15:04:05.000Z"),
		Producers:  producers,
		Queues:     queues,
		Commercial: commercial,
	}, nil
}
