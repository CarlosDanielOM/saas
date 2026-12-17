package growth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type growthTestHealthDB struct {
	data  map[string][]bson.M
	reads int
	mu    sync.Mutex
	fail  error
}

func (db *growthTestHealthDB) countRead() {
	db.mu.Lock()
	db.reads++
	db.mu.Unlock()
}

func (db *growthTestHealthDB) readCount() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.reads
}

func (db *growthTestHealthDB) Collection(name string) HealthReadCollection {
	return &growthTestHealthColl{db: db, name: name}
}

type growthTestHealthColl struct {
	db   *growthTestHealthDB
	name string
}

func growthTestHealthMatch(doc bson.M, filter any) bool {
	f, ok := growthTestMap(filter)
	if !ok {
		return false
	}
	for key, cond := range f {
		value, exists := doc[key]
		if opMap, ok := growthTestMap(cond); ok && growthTestOperatorMap(opMap) {
			for op, arg := range opMap {
				switch op {
				case "$in":
					matched := false
					switch list := arg.(type) {
					case []string:
						for _, item := range list {
							if growthTestEqual(value, item) {
								matched = true
							}
						}
					case []any:
						for _, item := range list {
							if growthTestEqual(value, item) {
								matched = true
							}
						}
					}
					if !matched {
						return false
					}
				case "$lt":
					if !exists {
						return false
					}
					a, _ := value.(time.Time)
					b, _ := arg.(time.Time)
					if !a.Before(b) {
						return false
					}
				case "$lte":
					if !exists {
						return false
					}
					a, _ := value.(time.Time)
					b, _ := arg.(time.Time)
					if a.After(b) {
						return false
					}
				case "$gt":
					if !exists {
						return false
					}
					a, _ := value.(time.Time)
					b, _ := arg.(time.Time)
					if !a.After(b) {
						return false
					}
				default:
					return false
				}
			}
			continue
		}
		if !exists || !growthTestEqual(value, cond) {
			return false
		}
	}
	return true
}

func growthTestHealthProject(doc bson.M, projection any) bson.M {
	p, ok := growthTestMap(projection)
	if !ok || p == nil {
		return growthTestCloneBson(doc)
	}
	out := bson.M{}
	for key, value := range p {
		if key == "_id" {
			if v, ok := value.(int); ok && v == 0 {
				continue
			}
		}
		if v, ok := value.(int); ok && v == 1 {
			if field, exists := doc[key]; exists {
				out[key] = field
			}
		}
	}
	if _, hasID := out["_id"]; !hasID {
		if id, ok := doc["_id"]; ok {
			if p["_id"] == nil {
				out["_id"] = id
			}
		}
	}
	return out
}

func growthTestCloneBson(m bson.M) bson.M {
	out := make(bson.M, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (c *growthTestHealthColl) Find(_ context.Context, filter, projection any) ([]bson.M, error) {
	c.db.countRead()
	if c.db.fail != nil {
		return nil, c.db.fail
	}
	var out []bson.M
	for _, doc := range c.db.data[c.name] {
		if growthTestHealthMatch(doc, filter) {
			out = append(out, growthTestHealthProject(doc, projection))
		}
	}
	return out, nil
}

func (c *growthTestHealthColl) FindOne(_ context.Context, filter, sortSpec, projection any) (bson.M, error) {
	c.db.countRead()
	if c.db.fail != nil {
		return nil, c.db.fail
	}
	var matched []bson.M
	for _, doc := range c.db.data[c.name] {
		if growthTestHealthMatch(doc, filter) {
			matched = append(matched, doc)
		}
	}
	if len(matched) == 0 {
		return nil, nil
	}
	if sortKeys, ok := growthTestMap(sortSpec); ok {
		if _, byNext := sortKeys["next_at"]; byNext {
			for i := 0; i < len(matched); i++ {
				for j := i + 1; j < len(matched); j++ {
					ti, _ := matched[i]["next_at"].(time.Time)
					tj, _ := matched[j]["next_at"].(time.Time)
					if tj.Before(ti) {
						matched[i], matched[j] = matched[j], matched[i]
					}
				}
			}
		}
	}
	return growthTestHealthProject(matched[0], projection), nil
}

func (c *growthTestHealthColl) CountDocuments(_ context.Context, filter any, limit int64) (int64, error) {
	c.db.countRead()
	if c.db.fail != nil {
		return 0, c.db.fail
	}
	var count int64
	for _, doc := range c.db.data[c.name] {
		if growthTestHealthMatch(doc, filter) {
			count++
		}
	}
	if limit > 0 && count > limit {
		count = limit
	}
	return count, nil
}

func TestGrowthHealthReportEmptyAndBounded(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).UnixMilli()
	db := &growthTestHealthDB{data: map[string][]bson.M{}}
	report, err := GrowthHealthReport(context.Background(), GrowthHealthOptions{DB: db, Now: func() int64 { return T0 }})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if report.AsOf != "2026-12-13T12:00:00.000Z" {
		t.Fatalf("as_of = %q", report.AsOf)
	}
	if len(report.Producers) != 3 || report.Producers[0].Name != "api" || report.Producers[1].Name != "bot" || report.Producers[2].Name != "cron" {
		t.Fatalf("producers = %+v", report.Producers)
	}
	for _, producer := range report.Producers {
		if producer.LastSeenAt != nil || producer.LastEventAt != nil || producer.Queued != 0 || producer.Dropped != 0 {
			t.Fatalf("empty producer = %+v", producer)
		}
	}
	if len(report.Queues) != 2 || report.Queues[0].Name != "runtime" || report.Queues[1].Name != "product" {
		t.Fatalf("queues = %+v", report.Queues)
	}
	for _, queue := range report.Queues {
		if queue.Pending != 0 || queue.Dead != 0 || queue.OldestDueSeconds != nil || queue.Accepted != 0 || queue.Deduplicated != 0 || queue.Rejected != 0 || queue.Exhausted != 0 {
			t.Fatalf("empty queue = %+v", queue)
		}
	}
	if len(report.Commercial) != 0 {
		t.Fatalf("commercial = %+v", report.Commercial)
	}
	if db.readCount() != 8 {
		t.Fatalf("reads = %d", db.readCount())
	}
}

func TestGrowthHealthReportMeasuredData(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).UnixMilli()
	at := func(offsetMs int64) time.Time { return time.UnixMilli(T0 + offsetMs).UTC() }
	never := DeadAt()
	row := func(nextAt, expiresAt time.Time, lease any, dead any) bson.M {
		m := bson.M{
			"_id": "row", "body": `{"creator_ref":"` + growthTestRef(1) + `"}`, "creator_ref": growthTestRef(1),
			"attempts": 1, "lease": lease, "next_at": nextAt, "expires_at": expiresAt,
		}
		if dead != nil {
			m["dead"] = dead
		}
		return m
	}
	db := &growthTestHealthDB{data: map[string][]bson.M{
		GrowthHealthCollection: {
			{"_id": "producer:api", "queued": 12, "dropped": 1, "last_seen_at": at(-30_000), "last_event_at": at(-45_000), "since": at(-1_000_000)},
			{"_id": "producer:cron", "queued": 3, "dropped": 0, "last_seen_at": at(-400_000)},
			{"_id": "queue:runtime", "accepted": 40, "deduplicated": 2, "rejected": 1, "exhausted": 0},
			{"_id": "unrelated", "queued": 999},
		},
		growthQueueCollections["runtime"]: {
			row(at(-125_500), at(86_400_000), nil, nil),
			row(at(-10_000), at(86_400_000), nil, nil),
			row(at(60_000), at(86_400_000), "x", nil),
			row(at(600_000), at(86_400_000), nil, nil),
			row(at(-999_000), at(-1), nil, nil),
			row(never, at(86_400_000), nil, "rejected"),
			row(never, at(86_400_000), nil, "attempts"),
		},
		commercialStateCollection: {
			{
				"_id": "polar", "cutoff_at": at(-86_400_000), "cursor": "aaaaaaaaaaaaaaaaaaaaaaaa",
				"trail": "aaaaaaaaaaaaaaaaaaaaaaaa", "totals": bson.M{"accepted": 5, "deduplicated": 1, "rejected": 0, "skip_unowned": 4},
				"failures": 0, "halted": false, "last_scan_at": at(-5_000), "scanned_through": at(-65_000), "last_error": "http_503",
			},
			{"_id": "usage", "cutoff_at": at(-86_400_000), "totals": bson.M{}, "failures": 3, "halted": true},
		},
	}}
	report, err := GrowthHealthReport(context.Background(), GrowthHealthOptions{DB: db, Now: func() int64 { return T0 }})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	api := report.Producers[0]
	if api.Name != "api" || api.LastSeenAt == nil || *api.LastSeenAt != "2026-12-13T11:59:30.000Z" ||
		api.LastEventAt == nil || *api.LastEventAt != "2026-12-13T11:59:15.000Z" || api.Queued != 12 || api.Dropped != 1 {
		t.Fatalf("api = %+v", api)
	}
	if report.Producers[1].LastSeenAt != nil || report.Producers[1].Queued != 0 {
		t.Fatalf("bot = %+v", report.Producers[1])
	}
	if report.Producers[2].LastSeenAt == nil || *report.Producers[2].LastSeenAt != "2026-12-13T11:53:20.000Z" {
		t.Fatalf("cron = %+v", report.Producers[2])
	}
	rt := report.Queues[0]
	if rt.Name != "runtime" || rt.Pending != 4 || rt.Dead != 2 || rt.OldestDueSeconds == nil || *rt.OldestDueSeconds != 125 ||
		rt.Accepted != 40 || rt.Deduplicated != 2 || rt.Rejected != 1 || rt.Exhausted != 0 {
		t.Fatalf("runtime queue = %+v", rt)
	}
	pr := report.Queues[1]
	if pr.Name != "product" || pr.Pending != 0 || pr.Dead != 0 || pr.OldestDueSeconds != nil {
		t.Fatalf("product queue = %+v", pr)
	}
	if len(report.Commercial) != 2 {
		t.Fatalf("commercial = %+v", report.Commercial)
	}
	polar := report.Commercial[0]
	if polar.Source != "polar" || polar.CutoffAt != "2026-12-12T12:00:00.000Z" || polar.LastScanAt == nil ||
		*polar.LastScanAt != "2026-12-13T11:59:55.000Z" || polar.Accepted != 5 || polar.Deduplicated != 1 ||
		polar.Rejected != 0 || polar.Failures != 0 || polar.Halted || polar.LagSeconds == nil || *polar.LagSeconds != 65 {
		t.Fatalf("polar = %+v", polar)
	}
	usage := report.Commercial[1]
	if usage.Source != "usage" || usage.LastScanAt != nil || usage.Accepted != 0 || usage.Failures != 3 || !usage.Halted || usage.LagSeconds != nil {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestGrowthHealthReportDatabaseFailure(t *testing.T) {
	db := &growthTestHealthDB{fail: errors.New("operation exceeded time limit")}
	if _, err := GrowthHealthReport(context.Background(), GrowthHealthOptions{DB: db, Now: func() int64 { return 0 }}); err == nil {
		t.Fatal("database error swallowed")
	}
}
