package freereset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"dimacron/internal/billing"
)

type fakeReader func(string) any

func (f fakeReader) Get(ctx context.Context, path string, out any) error {
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > 10*time.Second {
		return errors.New("missing Polar deadline")
	}
	data, err := json.Marshal(f(path))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

var prior = Period{
	time.Date(2024, 2, 29, 10, 30, 0, 15e6, time.UTC),
	time.Date(2024, 3, 31, 10, 30, 0, 15e6, time.UTC),
}

func state(consumed, packs float64) map[string]any {
	return map[string]any{"id": "customer", "external_id": "owner", "active_subscriptions": []any{},
		"active_meters": []map[string]any{{"meter_id": billing.MeterID, "consumed_units": consumed, "credited_units": packs, "modified_at": "2024-03-31T10:31:00.002945Z"}}}
}
func row(id string, at time.Time, credits float64) event {
	return event{ID: id, CustomerID: "customer", Name: "ai_usage", Source: "user", Timestamp: at.Format(time.RFC3339Nano), Metadata: map[string]any{"credits": credits}}
}
func read(t *testing.T, s any, pages ...usagePage) (float64, error) {
	t.Helper()
	i := 0
	return ReadUsage(t.Context(), fakeReader(func(path string) any {
		if path == "/v1/customers/customer/state" {
			return s
		}
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Path != "/v1/events/" || q.Get("customer_id") != "customer" || q.Get("name") != "ai_usage" || q.Get("source") != "user" ||
			q.Get("sorting") != "-timestamp" || q.Get("limit") != "100" || q.Get("page") != fmt.Sprint(i+1) ||
			q.Get("start_timestamp") != "2024-02-29T10:30:00.014Z" || q.Get("end_timestamp") != "2024-03-31T10:31:00.003Z" || i >= len(pages) {
			t.Fatalf("unexpected page %s", path)
		}
		p := pages[i]
		i++
		return p
	}), "customer", "owner", prior, prior.End.Add(time.Hour))
}
func cursor(items []event, more bool) usagePage {
	return usagePage{items, map[string]any{"has_next_page": more}}
}
func counted(items []event, count int) usagePage {
	return usagePage{items, map[string]any{"total_count": count, "max_page": (count + 99) / 100}}
}

func TestClosedPeriodAndPackDebt(t *testing.T) {
	adj := row("adj", prior.Start, 2000)
	adj.Metadata["entry_kind"] = "adjustment"
	grant := row("grant", prior.Start, 700)
	grant.Metadata["category"] = "credit_adjustment"
	events := []event{
		row("new", prior.End, 207), row("last", prior.End.Add(-time.Millisecond), 200),
		adj, grant, row("refund", prior.Start, -25000), row("first", prior.Start, 1300), row("old", prior.Start.Add(-time.Millisecond), 8000),
	}
	for _, tc := range []struct {
		consumed, packs, want float64
		items                 []event
	}{
		{5000, 40000, 1500, events}, {1000, 40000, 793, events}, {207, 40000, 0, events},
		{40000, 40000, 0, []event{}}, {45000, 40000, 5000, []event{}}, {30000, 0, 25000, []event{}},
		{5000, 40000, 5000, []event{row("debit", prior.End, 200), row("refund", prior.End, -200), row("old", prior.Start, 5000)}},
	} {
		got, err := read(t, state(tc.consumed, tc.packs), cursor(tc.items, false))
		if err != nil || got != tc.want {
			t.Fatalf("want %v got %v %v", tc.want, got, err)
		}
	}
	old := state(45000, 40000)
	m := old["active_meters"].([]map[string]any)[0]
	m["modified_at"], m["created_at"] = nil, prior.Start.Add(-time.Hour)
	if got, err := read(t, old); err != nil || got != 5000 {
		t.Fatal(got, err)
	}
}

func TestStateValidationAndPlanGuards(t *testing.T) {
	for _, product := range []string{billing.FreeProductID, billing.PremiumProductID, billing.ProProductID} {
		s := state(10000, 0)
		s["active_subscriptions"] = []any{map[string]any{"product_id": product}}
		if got, err := read(t, s); err != nil || got != 0 {
			t.Fatal(product, got, err)
		}
	}
	for k, v := range map[string]any{"id": "foreign", "external_id": "foreign", "deleted_at": "2024-03-01", "active_meters": nil, "active_subscriptions": []any{map[string]any{}}} {
		s := state(100, 0)
		s[k] = v
		if _, err := read(t, s); err == nil {
			t.Fatal("accepted", k)
		}
	}
	for k, v := range map[string]any{"meter_id": "", "credited_units": 1.1, "consumed_units": nil, "modified_at": "bad"} {
		s := state(100, 0)
		s["active_meters"].([]map[string]any)[0][k] = v
		if _, err := read(t, s); err == nil {
			t.Fatal("accepted meter", k)
		}
	}
	s := state(100, 0)
	meters := s["active_meters"].([]map[string]any)
	s["active_meters"] = append(meters, meters[0])
	if _, err := read(t, s); err == nil {
		t.Fatal("ambiguous meter")
	}
}

func TestStrictPages(t *testing.T) {
	first := make([]event, 100)
	for i := range first {
		first[i] = row(fmt.Sprint(i), prior.Start, 1)
	}
	last := []event{row("last", prior.Start, 333)}
	s := state(8000, 40000)
	if got, err := read(t, s, counted(first, 101), counted(last, 101)); err != nil || got != 433 {
		t.Fatal(got, err)
	}
	if got, err := read(t, state(80000, 40000), counted(first, 14000)); err != nil || got != 25000 {
		t.Fatal(got, err)
	}
	for _, pages := range [][]usagePage{
		{counted(first, 200), counted(first, 200)},
		{counted(first, 101), counted(last, 102)},
		{counted(first, 101), cursor(last, false)},
		{cursor(first, true), counted(last, 101)},
		{counted(last, 2)}, {cursor(last, true)}, {cursor(nil, false)},
		{{last, map[string]any{"has_next_page": nil}}},
		{{last, map[string]any{"max_page": 2, "total_count": 1}}},
		{cursor([]event{first[0], row("later", prior.End, 2)}, false)},
	} {
		if _, err := read(t, s, pages...); err == nil {
			t.Fatalf("invalid pages %+v", pages)
		}
	}
	for _, mutate := range []func(*event){
		func(e *event) { e.CustomerID = "other" }, func(e *event) { e.Name = "wrong" }, func(e *event) { e.Source = "system" },
		func(e *event) { e.Timestamp = "bad" }, func(e *event) { e.ID = "" }, func(e *event) { e.Metadata["credits"] = "5" },
		func(e *event) { e.Metadata["entry_kind"] = nil }, func(e *event) { e.Metadata["entry_kind"] = "bad" },
	} {
		bad := row("bad", prior.Start, 1)
		mutate(&bad)
		if _, err := read(t, s, cursor([]event{bad}, false)); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestCalendarAndDecisions(t *testing.T) {
	anchor := time.Date(2023, 1, 31, 10, 30, 0, 15e6, time.UTC)
	if _, ok := ResolvePeriod(anchor, anchor.Add(-time.Millisecond)); ok {
		t.Fatal("future anchor")
	}
	p, ok := ResolvePeriod(anchor, prior.End.Add(-time.Millisecond))
	if !ok || p != prior {
		t.Fatal(p)
	}
	next, _ := ResolvePeriod(anchor, prior.End)
	if next.Start != prior.End || next.End.Day() != 30 {
		t.Fatal(next)
	}
	ordinary, _ := ResolvePeriod(anchor, prior.Start.AddDate(1, 0, 0))
	if ordinary.Start.Day() != 28 || ordinary.End.Day() != 31 {
		t.Fatal(ordinary)
	}
	if d := Decide("owner", p, nil, 5000); d.Action != Initialize || d.ExternalID != "free-credit-reset-owner-2024-02-29" {
		t.Fatal(d)
	}
	prev := &Record{PeriodStart: anchor, Status: "completed"}
	if d := Decide("owner", p, prev, 60000); d.Action != Grant || d.Credits != 25000 {
		t.Fatal(d)
	}
	if d := Decide("owner", p, prev, .9); d.Action != CompleteZero {
		t.Fatal(d)
	}
	prev.PeriodStart = p.Start
	if d := Decide("owner", p, prev, 100); d.Action != Skip {
		t.Fatal(d)
	}
	prev.Status, prev.Credits, prev.ExternalID = "pending", 4312, "old"
	if d := Decide("owner", next, prev, 100); d.Action != Grant || d.Credits != 4312 || d.ExternalID != "old" {
		t.Fatal(d)
	}
}

func TestHistoryBound(t *testing.T) {
	// All events are in the new period. Until it has crossed that boundary
	// the reader cannot prove the refill ceiling, even for an exhausted meter.
	pages := 0
	_, err := ReadUsage(t.Context(), fakeReader(func(path string) any {
		if path == "/v1/customers/customer/state" {
			return state(80000, 40000)
		}
		pages++
		if pages > 100 {
			t.Fatal("unbounded history read")
		}
		items := make([]event, 100)
		for i := range items {
			items[i] = row(fmt.Sprintf("%d-%d", pages, i), prior.End, 1)
		}
		return cursor(items, true)
	}), "customer", "owner", prior, prior.End.Add(time.Hour))
	if err == nil || pages != 100 {
		t.Fatalf("expected a deferred reset after 100 pages, got %d %v", pages, err)
	}
}
