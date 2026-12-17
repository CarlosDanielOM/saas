package growth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type growthTestOutbox struct {
	rows map[string]map[string]any
}

func growthTestNewOutbox() *growthTestOutbox {
	return &growthTestOutbox{rows: map[string]map[string]any{}}
}

func growthTestCloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func growthTestMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case bson.M:
		return map[string]any(m), true
	case bson.D:
		out := map[string]any{}
		for _, e := range m {
			out[e.Key] = e.Value
		}
		return out, true
	default:
		return nil, false
	}
}

func growthTestTime(v any) (time.Time, bool) {
	t, ok := v.(time.Time)
	return t, ok
}

func growthTestEqual(a, b any) bool {
	if ta, ok := growthTestTime(a); ok {
		tb, okB := growthTestTime(b)
		return okB && ta.Equal(tb)
	}
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a == b
}

func growthTestMatch(doc map[string]any, filter any) bool {
	f, ok := growthTestMap(filter)
	if !ok {
		return false
	}
	for key, cond := range f {
		if key == "$or" {
			list, _ := cond.([]bson.M)
			if list == nil {
				if generic, ok := cond.([]any); ok {
					for _, item := range generic {
						if growthTestMatch(doc, item) {
							return true
						}
					}
				}
			}
			matched := false
			for _, item := range list {
				if growthTestMatch(doc, item) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
			continue
		}
		value, exists := doc[key]
		if opMap, ok := growthTestMap(cond); ok && growthTestOperatorMap(opMap) {
			for op, arg := range opMap {
				switch op {
				case "$exists":
					want, _ := arg.(bool)
					if exists != want {
						return false
					}
				case "$in":
					matched := false
					switch list := arg.(type) {
					case []string:
						for _, item := range list {
							if growthTestEqual(value, item) {
								matched = true
								break
							}
						}
					case []any:
						for _, item := range list {
							if growthTestEqual(value, item) {
								matched = true
								break
							}
						}
					}
					if !matched {
						return false
					}
				case "$lte":
					if !exists {
						return false
					}
					ta, okA := growthTestTime(value)
					tb, okB := growthTestTime(arg)
					if !okA || !okB || ta.After(tb) {
						return false
					}
				case "$lt":
					if !exists {
						return false
					}
					ta, okA := growthTestTime(value)
					tb, okB := growthTestTime(arg)
					if !okA || !okB || !ta.Before(tb) {
						return false
					}
				case "$gt":
					if !exists {
						return false
					}
					ta, okA := growthTestTime(value)
					tb, okB := growthTestTime(arg)
					if !okA || !okB || !ta.After(tb) {
						return false
					}
				default:
					panic("unsupported operator " + op)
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

func growthTestOperatorMap(m map[string]any) bool {
	for key := range m {
		if strings.HasPrefix(key, "$") {
			return true
		}
	}
	return false
}

func growthTestApply(doc map[string]any, update any) {
	u, ok := growthTestMap(update)
	if !ok {
		return
	}
	for op, raw := range u {
		fields, _ := growthTestMap(raw)
		for key, value := range fields {
			switch op {
			case "$set":
				doc[key] = value
			case "$inc":
				cur, _ := doc[key].(int64)
				inc, _ := value.(int64)
				doc[key] = cur + inc
			}
		}
	}
}

func (o *growthTestOutbox) CreateIndexes(context.Context, []mongo.IndexModel) error { return nil }

func (o *growthTestOutbox) UpdateOne(_ context.Context, filter, update any, upsert bool) (int64, error) {
	for _, doc := range o.rows {
		if growthTestMatch(doc, filter) {
			growthTestApply(doc, update)
			return 0, nil
		}
	}
	if !upsert {
		return 0, nil
	}
	f, _ := growthTestMap(filter)
	id, _ := f["_id"].(string)
	if _, exists := o.rows[id]; exists {
		return 0, ErrOutboxDuplicateKey
	}
	u, _ := growthTestMap(update)
	setOnInsert, _ := growthTestMap(u["$setOnInsert"])
	row := growthTestCloneMap(setOnInsert)
	row["_id"] = id
	o.rows[id] = row
	return 1, nil
}

func (o *growthTestOutbox) UpdateMany(_ context.Context, filter, update any) error {
	for _, doc := range o.rows {
		if growthTestMatch(doc, filter) {
			growthTestApply(doc, update)
		}
	}
	return nil
}

func (o *growthTestOutbox) DeleteMany(_ context.Context, filter any) (int64, error) {
	var deleted int64
	for id, doc := range o.rows {
		if growthTestMatch(doc, filter) {
			delete(o.rows, id)
			deleted++
		}
	}
	return deleted, nil
}

func (o *growthTestOutbox) FindOne(_ context.Context, filter, projection any) (*OutboxDoc, error) {
	for _, doc := range o.rows {
		if growthTestMatch(doc, filter) {
			out := growthTestDocToOutbox(doc)
			if proj, ok := growthTestMap(projection); ok {
				if _, wantsBody := proj["body"]; wantsBody {
					out.Body = doc["body"].(string)
				}
			}
			return &out, nil
		}
	}
	return nil, nil
}

func (o *growthTestOutbox) Find(_ context.Context, filter any, opts OutboxFindOptions) ([]OutboxDoc, error) {
	var docs []map[string]any
	for _, doc := range o.rows {
		if growthTestMatch(doc, filter) {
			docs = append(docs, doc)
		}
	}
	if opts.Sort != nil {
		if sortDoc, ok := growthTestMap(opts.Sort); ok {
			if _, ok := sortDoc["next_at"]; ok {
				sort.SliceStable(docs, func(i, j int) bool {
					ti, _ := growthTestTime(docs[i]["next_at"])
					tj, _ := growthTestTime(docs[j]["next_at"])
					return ti.Before(tj)
				})
			}
		}
	}
	if opts.Limit > 0 && int64(len(docs)) > opts.Limit {
		docs = docs[:opts.Limit]
	}
	projection, _ := growthTestMap(opts.Projection)
	out := make([]OutboxDoc, 0, len(docs))
	for _, doc := range docs {
		if projection != nil && len(projection) == 1 {
			if _, onlyID := projection["_id"]; onlyID {
				out = append(out, OutboxDoc{ID: doc["_id"].(string)})
				continue
			}
		}
		item := growthTestDocToOutbox(doc)
		if projection != nil {
			if _, wantsAnon := projection["anon_ref"]; wantsAnon {
				item = OutboxDoc{AnonRef: item.AnonRef}
			}
			if _, wantsNext := projection["next_at"]; wantsNext {
				item = OutboxDoc{NextAt: item.NextAt}
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func growthTestDocToOutbox(doc map[string]any) OutboxDoc {
	out := OutboxDoc{ID: doc["_id"].(string)}
	if body, ok := doc["body"].(string); ok {
		out.Body = body
	}
	if ref, ok := doc["creator_ref"].(string); ok {
		out.CreatorRef = ref
	}
	if ref, ok := doc["anon_ref"].(string); ok {
		out.AnonRef = ref
	}
	if attempts, ok := doc["attempts"].(int64); ok {
		out.Attempts = attempts
	}
	if next, ok := growthTestTime(doc["next_at"]); ok {
		out.NextAt = next
	}
	if expires, ok := growthTestTime(doc["expires_at"]); ok {
		out.ExpiresAt = expires
	}
	if lease, ok := doc["lease"].(string); ok {
		out.Lease = &lease
	}
	if dead, ok := doc["dead"].(string); ok {
		out.Dead = dead
	}
	return out
}

func growthTestIDs(t *testing.T) *GrowthIDs {
	t.Helper()
	ids, err := NewGrowthIDs(strings.Repeat("h", 32))
	if err != nil {
		t.Fatalf("ids: %v", err)
	}
	return ids
}

func growthTestUsedEvent(t *testing.T, ids *GrowthIDs, receipt string) Event {
	t.Helper()
	id, err := ids.EventIDStrings("module_used", receipt, "twitch", "55", "")
	if err != nil {
		t.Fatalf("event id: %v", err)
	}
	return Event{
		"type": "module_used", "event_id": id, "occurred_at": "2026-12-13T10:00:00Z",
		"platform": "twitch", "channel_ref": growthTestRef(1), "scope": "authorized", "module": "commands",
	}
}

func TestEnqueueGrowthEventSnapshotsAndIsIdempotent(t *testing.T) {
	outbox := growthTestNewOutbox()
	ids := growthTestIDs(t)
	now := int64(1_800_000_000_000)
	event := growthTestUsedEvent(t, ids, "r1")
	event["creator_ref"] = growthTestRef(9)
	event["count"] = 3
	result, err := EnqueueGrowthEvent(context.Background(), outbox, event, EnqueueOptions{Now: func() int64 { return now }})
	if err != nil || result != "queued" {
		t.Fatalf("enqueue = %q, %v", result, err)
	}
	row := outbox.rows[event["event_id"].(string)]
	if row == nil {
		t.Fatal("row missing")
	}
	body, _ := row["body"].(string)
	if !strings.Contains(body, `"count":3`) || !strings.Contains(body, `"creator_ref":"`+growthTestRef(9)) {
		t.Fatalf("body = %s", body)
	}
	if row["attempts"].(int64) != 0 || row["lease"] != nil {
		t.Fatalf("bookkeeping = %#v", row)
	}
	expires := row["expires_at"].(time.Time)
	if expires.UnixMilli() != now+7*86_400_000 {
		t.Fatalf("expires = %v", expires)
	}
	again, err := EnqueueGrowthEvent(context.Background(), outbox, event, EnqueueOptions{Now: func() int64 { return now }})
	if err != nil || again != "duplicate" {
		t.Fatalf("duplicate = %q, %v", again, err)
	}
	changed := growthTestUsedEvent(t, ids, "r1")
	changed["creator_ref"] = growthTestRef(9)
	changed["count"] = 4
	conflict, err := EnqueueGrowthEvent(context.Background(), outbox, changed, EnqueueOptions{Now: func() int64 { return now }})
	if err != nil || conflict != "conflict" {
		t.Fatalf("conflict = %q, %v", conflict, err)
	}
	if _, err := EnqueueGrowthEvent(context.Background(), outbox, Event{
		"type": "product_action", "creator_ref": growthTestRef(9), "event_id": growthTestRef(9)[:32],
		"occurred_at": "2026-12-13T10:00:00Z", "product_action": "command_saved",
	}, EnqueueOptions{}); err == nil {
		t.Fatal("product event on runtime role accepted")
	}
	if _, err := EnqueueGrowthEvent(context.Background(), outbox, Event{
		"type": "module_used", "event_id": growthTestEventID(), "occurred_at": "2026-12-13T10:00:00Z",
		"platform": "twitch", "channel_ref": growthTestRef(1), "scope": "authorized", "module": "commands", "note": "free text",
	}, EnqueueOptions{}); err == nil {
		t.Fatal("invalid event accepted")
	}
}

func TestDeliverGrowthOutboxAckRejectRetryAndHalt(t *testing.T) {
	outbox := growthTestNewOutbox()
	ids := growthTestIDs(t)
	now := int64(1_800_000_000_000)
	enqueue := func(e Event) {
		t.Helper()
		if _, err := EnqueueGrowthEvent(context.Background(), outbox, e, EnqueueOptions{Now: func() int64 { return now }}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	clock := func() int64 { return now }
	deliver := func(outcome DeliveryOutcome, check func([]string) bool) GrowthDelivery {
		return func(_ context.Context, bodies []string) (DeliveryOutcome, error) {
			if check == nil || check(bodies) {
				return outcome, nil
			}
			return DeliveryOK, nil
		}
	}
	for i := 0; i < 5; i++ {
		enqueue(growthTestUsedEvent(t, ids, "ack"+string(rune('0'+i))))
	}
	var batches [][]string
	report, err := DeliverGrowthOutbox(context.Background(), outbox, func(_ context.Context, bodies []string) (DeliveryOutcome, error) {
		batches = append(batches, append([]string(nil), bodies...))
		return DeliveryOK, nil
	}, PassOptions{BatchSize: growthInt64Ptr(2), Now: clock})
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if report.Claimed != 5 || report.Sent != 5 || report.Requests != 3 {
		t.Fatalf("report = %+v", report)
	}
	if len(batches) != 3 || len(batches[0]) != 2 || len(batches[1]) != 2 || len(batches[2]) != 1 {
		t.Fatalf("batches = %v", batches)
	}
	if len(outbox.rows) != 0 {
		t.Fatalf("rows left = %d", len(outbox.rows))
	}

	// Rejected event is parked dead without blocking siblings.
	bad := growthTestUsedEvent(t, ids, "bad")
	for _, e := range []Event{growthTestUsedEvent(t, ids, "r2"), growthTestUsedEvent(t, ids, "r3"), bad, growthTestUsedEvent(t, ids, "r4")} {
		enqueue(e)
	}
	badID := bad["event_id"].(string)
	report, err = DeliverGrowthOutbox(context.Background(), outbox, deliver(DeliveryRejected, func(bodies []string) bool {
		return strings.Contains(strings.Join(bodies, ","), `"event_id":"`+badID+`"`)
	}), PassOptions{Now: clock})
	if err != nil || report.Sent != 3 || report.Rejected != 1 {
		t.Fatalf("rejected pass: %+v %v", report, err)
	}
	if row := outbox.rows[badID]; row == nil || row["dead"] != "rejected" || row["lease"] != nil {
		t.Fatalf("dead row = %#v", row)
	}
	now += 86_400_000
	report, _ = DeliverGrowthOutbox(context.Background(), outbox, deliver(DeliveryOK, nil), PassOptions{Now: clock})
	if report.Claimed != 0 {
		t.Fatalf("dead row reclaimed: %+v", report)
	}

	// Transient failure backs off, survives restart and ends after maxAttempts.
	one := growthTestUsedEvent(t, ids, "retry")
	enqueue(one)
	report, err = DeliverGrowthOutbox(context.Background(), outbox, deliver(DeliveryRetry, nil), PassOptions{Now: clock, BackoffBaseMs: growthInt64Ptr(1_000)})
	if err != nil || report.Retried != 1 || report.Requests != 1 {
		t.Fatalf("retry pass: %+v %v", report, err)
	}
	row := outbox.rows[one["event_id"].(string)]
	if row["attempts"].(int64) != 1 || row["lease"] != nil || row["next_at"].(time.Time).UnixMilli() != now+1_000 {
		t.Fatalf("retry row = %#v", row)
	}
	report, _ = DeliverGrowthOutbox(context.Background(), outbox, deliver(DeliveryOK, nil), PassOptions{Now: clock})
	if report.Claimed != 0 {
		t.Fatalf("not due yet: %+v", report)
	}
	now += 1_000
	report, _ = DeliverGrowthOutbox(context.Background(), outbox, deliver(DeliveryOK, nil), PassOptions{Now: clock})
	if report.Sent != 1 || len(outbox.rows) != 1 || outbox.rows[badID] == nil || outbox.rows[one["event_id"].(string)] != nil {
		t.Fatalf("restart pass: %+v rows=%d", report, len(outbox.rows))
	}
	expireEvent := growthTestUsedEvent(t, ids, "expire")
	enqueue(expireEvent)
	for i := 0; i < 3; i++ {
		report, _ = DeliverGrowthOutbox(context.Background(), outbox, deliver(DeliveryRetry, nil), PassOptions{Now: clock, MaxAttempts: growthInt64Ptr(3)})
		now += 60_000
	}
	if report.Exhausted != 1 {
		t.Fatalf("exhausted report = %+v", report)
	}
	row = outbox.rows[expireEvent["event_id"].(string)]
	if row["dead"] != "attempts" || row["attempts"].(int64) != 3 || row["lease"] != nil {
		t.Fatalf("exhausted row = %#v", row)
	}
}

func TestDeliverGrowthOutboxSplitOutageHaltAndBounds(t *testing.T) {
	outbox := growthTestNewOutbox()
	ids := growthTestIDs(t)
	now := int64(1_800_000_000_000)
	clock := func() int64 { return now }
	enqueue := func(e Event) {
		t.Helper()
		if _, err := EnqueueGrowthEvent(context.Background(), outbox, e, EnqueueOptions{Now: clock}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	bad := growthTestUsedEvent(t, ids, "fail")
	for _, e := range []Event{growthTestUsedEvent(t, ids, "g1"), bad, growthTestUsedEvent(t, ids, "g2")} {
		enqueue(e)
	}
	badID := bad["event_id"].(string)
	deliver := func(_ context.Context, bodies []string) (DeliveryOutcome, error) {
		if strings.Contains(strings.Join(bodies, ","), `"event_id":"`+badID+`"`) {
			return DeliveryRetry, nil
		}
		return DeliveryOK, nil
	}
	report, err := DeliverGrowthOutbox(context.Background(), outbox, deliver, PassOptions{Now: clock, BackoffBaseMs: growthInt64Ptr(1_000)})
	if err != nil || report.Sent != 0 || report.Retried != 3 {
		t.Fatalf("first failure: %+v %v", report, err)
	}
	now += 1_000
	report, err = DeliverGrowthOutbox(context.Background(), outbox, deliver, PassOptions{Now: clock, BackoffBaseMs: growthInt64Ptr(1_000)})
	if err != nil || report.Sent != 2 || report.Retried != 1 {
		t.Fatalf("split pass: %+v %v", report, err)
	}
	if len(outbox.rows) != 1 || outbox.rows[badID] == nil {
		t.Fatalf("rows = %#v", outbox.rows)
	}

	outage := growthTestNewOutbox()
	saved := outbox
	outbox = outage
	for i := 0; i < 6; i++ {
		enqueue(growthTestUsedEvent(t, ids, "o"+string(rune('0'+i))))
	}
	report, _ = DeliverGrowthOutbox(context.Background(), outbox, func(context.Context, []string) (DeliveryOutcome, error) {
		return DeliveryRetry, nil
	}, PassOptions{Now: clock, BatchSize: growthInt64Ptr(2)})
	if report.Requests != 1 || report.Claimed != 2 || report.Retried != 2 {
		t.Fatalf("outage report = %+v", report)
	}
	attempts := []int64{}
	for _, row := range outbox.rows {
		attempts = append(attempts, row["attempts"].(int64))
		if row["lease"] != nil {
			t.Fatal("lease not released")
		}
	}
	sort.Slice(attempts, func(i, j int) bool { return attempts[i] < attempts[j] })
	if len(attempts) != 6 || attempts[0] != 0 || attempts[5] != 1 {
		t.Fatalf("attempts = %v", attempts)
	}
	outbox = saved

	halt := growthTestNewOutbox()
	outbox = halt
	for i := 0; i < 3; i++ {
		enqueue(growthTestUsedEvent(t, ids, "h"+string(rune('0'+i))))
	}
	report, _ = DeliverGrowthOutbox(context.Background(), outbox, func(context.Context, []string) (DeliveryOutcome, error) {
		return DeliveryHalt, nil
	}, PassOptions{Now: clock, HaltDelayMs: growthInt64Ptr(10_000)})
	if !report.Halted || report.Deferred != 3 {
		t.Fatalf("halt report = %+v", report)
	}
	for _, row := range outbox.rows {
		if row["attempts"].(int64) != 0 || row["lease"] != nil || row["next_at"].(time.Time).UnixMilli() != now+10_000 {
			t.Fatalf("halt row = %#v", row)
		}
	}

	bounded := growthTestNewOutbox()
	outbox = bounded
	for i := 0; i < 7; i++ {
		enqueue(growthTestUsedEvent(t, ids, "b"+string(rune('0'+i))))
	}
	report, _ = DeliverGrowthOutbox(context.Background(), outbox, func(context.Context, []string) (DeliveryOutcome, error) {
		return DeliveryOK, nil
	}, PassOptions{Now: clock, BatchSize: growthInt64Ptr(2), MaxBatches: growthInt64Ptr(2)})
	if report.Sent != 4 || len(outbox.rows) != 3 {
		t.Fatalf("bounded report = %+v rows=%d", report, len(outbox.rows))
	}
	movingNow := now
	report, _ = DeliverGrowthOutbox(context.Background(), outbox, func(context.Context, []string) (DeliveryOutcome, error) {
		movingNow += 5_000
		return DeliveryOK, nil
	}, PassOptions{Now: func() int64 { return movingNow }, BatchSize: growthInt64Ptr(1), BudgetMs: growthInt64Ptr(4_000)})
	if report.Requests != 1 || report.Sent != 1 {
		t.Fatalf("budget report = %+v", report)
	}
}

func TestScrubGrowthOutboxCreator(t *testing.T) {
	outbox := growthTestNewOutbox()
	ids := growthTestIDs(t)
	now := int64(1_800_000_000_000)
	enqueue := func(e Event) {
		t.Helper()
		if _, err := EnqueueGrowthEvent(context.Background(), outbox, e, EnqueueOptions{Now: func() int64 { return now }}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	creator, other, visitor, stranger := growthTestRef(1), growthTestRef(2), growthTestRef(3), growthTestRef(4)
	eventID := func(receipt string) string {
		id, _ := ids.EventIDStrings("visit", receipt, "", "", "")
		return id
	}
	enqueue(Event{"type": "signup", "event_id": eventID("s1"), "occurred_at": "2026-12-13T10:00:00Z", "creator_ref": creator, "anon_ref": visitor})
	for i := 0; i < 2; i++ {
		enqueue(Event{"type": "visit", "event_id": eventID("v" + string(rune('0'+i))), "occurred_at": "2026-12-13T10:00:00Z", "anon_ref": visitor, "source": "direct"})
	}
	enqueue(Event{"type": "visit", "event_id": eventID("v9"), "occurred_at": "2026-12-13T10:00:00Z", "anon_ref": stranger, "source": "direct"})
	used := growthTestUsedEvent(t, ids, "used")
	used["creator_ref"] = creator
	enqueue(used)
	otherEvent := growthTestUsedEvent(t, ids, "other")
	otherEvent["creator_ref"] = other
	enqueue(otherEvent)
	deleted, err := ScrubGrowthOutboxCreator(context.Background(), outbox, creator)
	if err != nil || deleted != 4 {
		t.Fatalf("scrub = %d, %v", deleted, err)
	}
	if len(outbox.rows) != 2 {
		t.Fatalf("remaining = %#v", outbox.rows)
	}
	if deleted, _ := ScrubGrowthOutboxCreator(context.Background(), outbox, creator); deleted != 0 {
		t.Fatalf("second scrub = %d", deleted)
	}
	if _, err := ScrubGrowthOutboxCreator(context.Background(), outbox, "ABC"); err == nil {
		t.Fatal("invalid creator ref accepted")
	}
}

type growthTestDoer struct {
	calls  []*http.Request
	body   string
	answer func(call int, req *http.Request) (*http.Response, error)
}

func (f *growthTestDoer) Do(req *http.Request) (*http.Response, error) {
	f.calls = append(f.calls, req)
	if req.Body != nil {
		data, _ := io.ReadAll(req.Body)
		f.body = string(data)
	}
	return f.answer(len(f.calls), req)
}

func growthTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestFetchDeliveryPrivateURLAndRequestShape(t *testing.T) {
	badURLs := []string{
		"http://[fc::1]", "https://growth.example.com", "http://8.8.8.8:3212",
		"http://u:p@dima-growth", "http://dima-growth/?a=1", "ftp://dima-growth", "nope",
	}
	for _, raw := range badURLs {
		if _, err := NewFetchDelivery(FetchDeliveryConfig{URL: raw, IngestKey: strings.Repeat("i", 32), Doer: &growthTestDoer{}}); err == nil {
			t.Fatalf("URL %q accepted", raw)
		}
	}
	goodURLs := []string{
		"http://[fd00::1]", "http://dima-growth:3212", "http://10.10.0.5:3212/base/",
		"http://localhost:1", "http://[::1]:1", "http://172.20.0.2", "http://growth.internal",
	}
	for _, raw := range goodURLs {
		if _, err := NewFetchDelivery(FetchDeliveryConfig{URL: raw, IngestKey: strings.Repeat("i", 32), Doer: &growthTestDoer{answer: func(int, *http.Request) (*http.Response, error) {
			return growthTestResponse(200, `{"accepted":1,"deduplicated":0}`), nil
		}}}); err != nil {
			t.Fatalf("URL %q rejected: %v", raw, err)
		}
	}
	if _, err := NewFetchDelivery(FetchDeliveryConfig{URL: "http://dima-growth", IngestKey: "short", Doer: &growthTestDoer{}}); err == nil {
		t.Fatal("short ingest key accepted")
	}
	ids := growthTestIDs(t)
	event := growthTestUsedEvent(t, ids, "fetch")
	serialized, _ := SerializeEvent(event)
	body, _ := serialized.Body()
	doer := &growthTestDoer{answer: func(int, *http.Request) (*http.Response, error) {
		return growthTestResponse(200, `{"accepted":1,"deduplicated":1}`), nil
	}}
	acked := [][2]int64{}
	deliver, err := NewFetchDelivery(FetchDeliveryConfig{
		URL: "http://10.10.0.5:3212/base/", IngestKey: strings.Repeat("i", 32), Doer: doer,
		OnAck: func(accepted, deduplicated int64) { acked = append(acked, [2]int64{accepted, deduplicated}) },
	})
	if err != nil {
		t.Fatalf("delivery: %v", err)
	}
	outcome, err := deliver(context.Background(), []string{body, body})
	if err != nil || outcome != DeliveryOK {
		t.Fatalf("outcome = %q, %v", outcome, err)
	}
	if len(doer.calls) != 1 {
		t.Fatalf("calls = %d", len(doer.calls))
	}
	req := doer.calls[0]
	if req.Method != http.MethodPost || req.URL.String() != "http://10.10.0.5:3212/base/v1/events" {
		t.Fatalf("request = %s %s", req.Method, req.URL)
	}
	if req.Header.Get("authorization") != "Bearer "+strings.Repeat("i", 32) || req.Header.Get("content-type") != "application/json" {
		t.Fatalf("headers = %#v", req.Header)
	}
	if doer.body != `{"events":[`+body+`,`+body+`]}` {
		t.Fatalf("body = %s", doer.body)
	}
	if len(acked) != 1 || acked[0] != [2]int64{1, 1} {
		t.Fatalf("acks = %v", acked)
	}
	if outcome, err := deliver(context.Background(), nil); err != nil || outcome != DeliveryOK || len(doer.calls) != 1 {
		t.Fatalf("empty batch sent: %q %v calls=%d", outcome, err, len(doer.calls))
	}
}

func TestFetchDeliveryOutcomesAndAckRules(t *testing.T) {
	key := strings.Repeat("i", 32)
	cases := []struct {
		status int
		body   string
		doErr  bool
		want   DeliveryOutcome
	}{
		{200, `{"accepted":1,"deduplicated":0}`, false, DeliveryOK},
		{200, `{"accepted":0,"deduplicated":1}`, false, DeliveryOK},
		{200, `{"accepted":0,"deduplicated":0}`, false, DeliveryRetry},
		{200, `{"status":"ok"}`, false, DeliveryRetry},
		{200, `not json`, false, DeliveryRetry},
		{400, `{"error":"bad"}`, false, DeliveryRejected},
		{409, `{}`, false, DeliveryRejected},
		{413, ``, false, DeliveryRejected},
		{401, ``, false, DeliveryHalt},
		{403, ``, false, DeliveryHalt},
		{404, ``, false, DeliveryHalt},
		{302, ``, false, DeliveryHalt},
		{408, ``, false, DeliveryRetry},
		{429, ``, false, DeliveryRetry},
		{503, ``, false, DeliveryRetry},
		{0, ``, true, DeliveryRetry},
	}
	for _, tc := range cases {
		doer := &growthTestDoer{answer: func(int, *http.Request) (*http.Response, error) {
			if tc.doErr {
				return nil, errors.New("network down")
			}
			return growthTestResponse(tc.status, tc.body), nil
		}}
		deliver, err := NewFetchDelivery(FetchDeliveryConfig{URL: "http://dima-growth:3212", IngestKey: key, Doer: doer})
		if err != nil {
			t.Fatalf("new delivery: %v", err)
		}
		got, err := deliver(context.Background(), []string{`{}`})
		if err != nil || got != tc.want {
			t.Fatalf("status %d body %q: got %q %v, want %q", tc.status, tc.body, got, err, tc.want)
		}
	}
	acked := 0
	doer := &growthTestDoer{answer: func(n int, _ *http.Request) (*http.Response, error) {
		if n == 1 {
			return growthTestResponse(200, `{"accepted":1,"deduplicated":1}`), nil
		}
		return growthTestResponse(409, `{}`), nil
	}}
	deliver, _ := NewFetchDelivery(FetchDeliveryConfig{
		URL: "http://dima-growth:3212", IngestKey: key, Doer: doer,
		OnAck: func(int64, int64) { acked++ },
	})
	if got, _ := deliver(context.Background(), []string{`{}`, `{}`}); got != DeliveryOK {
		t.Fatalf("first = %q", got)
	}
	if got, _ := deliver(context.Background(), []string{`{}`, `{}`}); got != DeliveryRejected {
		t.Fatalf("second = %q", got)
	}
	if acked != 1 {
		t.Fatalf("acks = %d", acked)
	}
	product, err := NewFetchDelivery(FetchDeliveryConfig{Role: "product", URL: "http://dima-growth:3212", IngestKey: key, Doer: &growthTestDoer{answer: func(int, *http.Request) (*http.Response, error) {
		return growthTestResponse(200, `{"accepted":1,"deduplicated":0}`), nil
	}}})
	if err != nil {
		t.Fatalf("product delivery: %v", err)
	}
	productDoer := &growthTestDoer{answer: func(int, *http.Request) (*http.Response, error) {
		return growthTestResponse(200, `{"accepted":1,"deduplicated":0}`), nil
	}}
	product, _ = NewFetchDelivery(FetchDeliveryConfig{Role: "product", URL: "http://dima-growth:3212", IngestKey: key, Doer: productDoer})
	if _, err := product(context.Background(), []string{`{}`}); err != nil {
		t.Fatalf("product call: %v", err)
	}
	if productDoer.calls[0].URL.Path != "/v1/product-events" {
		t.Fatalf("product path = %s", productDoer.calls[0].URL.Path)
	}
}
