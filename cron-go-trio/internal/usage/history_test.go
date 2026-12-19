package usage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

type storedEvent struct {
	at   time.Time
	body map[string]any
}

// polarEventStore simulates Polar's /v1/events/ endpoint sequentially with
// configurable inclusivity, max_page presence, and optional concurrency check.
type polarEventStore struct {
	t            *testing.T
	streams      map[string][]storedEvent
	inclusiveEnd bool
	omitMaxPage  bool
	onRequest    func(r EventsRequest) error
	seen         []EventsRequest
	inFlight     atomic.Int32
}

func (s *polarEventStore) add(stream string, at time.Time, body map[string]any) {
	if s.streams == nil {
		s.streams = map[string][]storedEvent{}
	}
	s.streams[stream] = append(s.streams[stream], storedEvent{at: at.UTC(), body: body})
}

func (s *polarEventStore) list(_ context.Context, r EventsRequest) (EventsPage, error) {
	if s.inFlight.Add(1) != 1 {
		s.inFlight.Add(-1)
		s.t.Errorf("concurrent List call detected for stream %s", r.Name)
		return EventsPage{}, errors.New("concurrent call")
	}
	defer s.inFlight.Add(-1)

	s.seen = append(s.seen, r)
	if s.onRequest != nil {
		if err := s.onRequest(r); err != nil {
			return EventsPage{}, err
		}
	}

	var matched []storedEvent
	for _, ev := range s.streams[r.Name] {
		if ev.at.Before(r.Start) {
			continue
		}
		if s.inclusiveEnd {
			if ev.at.After(r.End) {
				continue
			}
		} else if !ev.at.Before(r.End) {
			continue
		}
		matched = append(matched, ev)
	}
	slices.SortStableFunc(matched, func(a, b storedEvent) int {
		if a.at.After(b.at) {
			return -1
		}
		if a.at.Before(b.at) {
			return 1
		}
		aid, _ := a.body["id"].(string)
		bid, _ := b.body["id"].(string)
		return strings.Compare(bid, aid)
	})

	limit := r.Limit
	if limit <= 0 {
		limit = polarPageSize
	}
	totalPages := 0
	if len(matched) > 0 {
		totalPages = (len(matched) + limit - 1) / limit
	}
	startIdx := (r.Page - 1) * limit
	var items []any
	if startIdx < len(matched) {
		endIdx := min(len(matched), startIdx+limit)
		items = make([]any, 0, endIdx-startIdx)
		for _, ev := range matched[startIdx:endIdx] {
			items = append(items, ev.body)
		}
	}
	page := EventsPage{Items: items}
	if s.omitMaxPage {
		page.HasNextPage = r.Page < totalPages
	} else {
		mp := float64(totalPages)
		page.MaxPage = &mp
	}
	return page, nil
}

type recordingClock struct {
	now          time.Time
	sleeps       []time.Duration
	cancelOnCall int // if > 0, return context.Canceled on this 1-based Sleep call
	cancelFunc   context.CancelFunc
}

func (c *recordingClock) Now() time.Time { return c.now }

func (c *recordingClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	if c.cancelOnCall > 0 && len(c.sleeps) == c.cancelOnCall {
		if c.cancelFunc != nil {
			c.cancelFunc()
		}
		return context.Canceled
	}
	c.now = c.now.Add(d)
	return nil
}

func (c *recordingClock) After(time.Duration) <-chan time.Time { return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func httpJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestFetchTransactionsAdaptiveRecoveryOver100PagesWithMaxPage(t *testing.T) {
	// Models the live Oct 30 -> Dec 19 customer recovery (~50 days, >100 pages)
	// using default production limits (polarMaxPages = 100).
	start := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	win := Window{From: "2026-10-30", To: "2026-12-19", TimeZone: "UTC", Start: start, End: end}

	const totalUsage = 12_500 // 125 pages > 100
	store := &polarEventStore{t: t, inclusiveEnd: true}
	step := end.Sub(start) / time.Duration(totalUsage+1)
	for i := 0; i < totalUsage; i++ {
		at := start.Add(step * time.Duration(i+1)).Truncate(time.Millisecond)
		id := fmt.Sprintf("u-%05d", i)
		store.add("ai_usage", at, map[string]any{
			"id": id, "name": "ai_usage", "source": "user", "timestamp": ISO(at),
			"metadata": map[string]any{"entry_id": id, "credits": 2.0, "schema_version": 1.0},
		})
	}
	creditAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	store.add("meter.credited", creditAt, creditEvent("c-oct", ISO(creditAt), 50_000, true))
	store.add("benefit.granted", creditAt.Add(2*time.Second), benefitEvent("b-oct", ISO(creditAt.Add(2*time.Second)), "g-pack"))

	reads := &fakeReads{
		grants: map[string]any{"g-pack": grant("g-pack", "o-pack", nil, 50_000, true)},
		orders: map[string]any{"o-pack": map[string]any{
			"id": "o-pack", "customer_id": "cus", "product_id": CreditPackProductIDs[0],
			"subscription_id": nil, "paid": true, "total_amount": 500.0,
		}},
	}
	got, err := historyWith(store.list, reads).FetchTransactions(context.Background(), "cus", win)
	if err != nil {
		t.Fatalf("FetchTransactions failed: %v", err)
	}
	if len(got) != totalUsage+1 {
		t.Fatalf("got %d transactions, want %d", len(got), totalUsage+1)
	}

	// Verify the full range stopped after page 1 (never wasted pages 2..100).
	fullRangePages := 0
	usageReqs := 0
	for _, r := range store.seen {
		if !r.Start.Equal(doc.JSTime(r.Start)) || !r.End.Equal(doc.JSTime(r.End)) {
			t.Fatalf("non-millisecond request boundary: %+v", r)
		}
		if r.Name == "ai_usage" {
			usageReqs++
			if r.Start.Equal(start) && r.End.Equal(end) {
				fullRangePages++
			}
		}
	}
	if fullRangePages != 1 {
		t.Fatalf("full range fetched %d pages, want 1 (immediate split on maxPage > 100)", fullRangePages)
	}
	if usageReqs > 140 {
		t.Fatalf("too many ai_usage requests for 125 pages: got %d", usageReqs)
	}

	// Verify sort order and credit classification.
	for i := 1; i < len(got); i++ {
		if TransactionOrder(got[i-1], got[i]) > 0 {
			t.Fatalf("out of order at %d: %+v before %+v", i, got[i-1], got[i])
		}
	}
	foundCredit := false
	for _, tx := range got {
		if tx.ID == "polar-credit:c-oct" {
			foundCredit = true
			if tx.AdjustmentType == nil || *tx.AdjustmentType != "purchased_pack" {
				t.Fatalf("credit adjustmentType = %v, want purchased_pack", tx.AdjustmentType)
			}
		}
	}
	if !foundCredit {
		t.Fatal("missing classified credit transaction")
	}
}

func TestFetchTransactionsMaxPageExactBoundaryDoesNotSplit(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	win := Window{From: "2026-12-01", To: "2026-12-02", TimeZone: "UTC", Start: start, End: end}

	const totalUsage = 10_000 // exactly 100 pages == polarMaxPages
	store := &polarEventStore{t: t, inclusiveEnd: true}
	for i := 0; i < totalUsage; i++ {
		at := start.Add(time.Duration(i) * time.Second)
		id := fmt.Sprintf("e-%05d", i)
		store.add("ai_usage", at, map[string]any{
			"id": id, "name": "ai_usage", "source": "user", "timestamp": ISO(at),
			"metadata": map[string]any{"entry_id": id, "credits": 1.0},
		})
	}
	got, err := historyWith(store.list, &fakeReads{}).FetchTransactions(context.Background(), "cus", win)
	if err != nil {
		t.Fatalf("exact 100-page boundary failed: %v", err)
	}
	if len(got) != totalUsage {
		t.Fatalf("got %d transactions, want %d", len(got), totalUsage)
	}
	usageReqs := 0
	for _, r := range store.seen {
		if r.Name == "ai_usage" {
			usageReqs++
			if !r.Start.Equal(start) || !r.End.Equal(end) {
				t.Fatalf("exact 100-page range must not split, got subrange %+v", r)
			}
		}
	}
	if usageReqs != polarMaxPages {
		t.Fatalf("usage requests = %d, want %d", usageReqs, polarMaxPages)
	}
}

func TestFetchTransactionsAdaptiveFallbackWithoutMaxPage(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(10 * 24 * time.Hour)
	win := Window{From: "2026-12-01", To: "2026-12-11", TimeZone: "UTC", Start: start, End: end}

	const totalUsage = 10_500 // 105 pages > 100, without max_page hint
	store := &polarEventStore{t: t, inclusiveEnd: true, omitMaxPage: true}
	step := end.Sub(start) / time.Duration(totalUsage+1)
	for i := 0; i < totalUsage; i++ {
		at := start.Add(step * time.Duration(i+1)).Truncate(time.Millisecond)
		id := fmt.Sprintf("np-%05d", i)
		store.add("ai_usage", at, map[string]any{
			"id": id, "name": "ai_usage", "source": "user", "timestamp": ISO(at),
			"metadata": map[string]any{"entry_id": id, "credits": 1.0},
		})
	}
	got, err := historyWith(store.list, &fakeReads{}).FetchTransactions(context.Background(), "cus", win)
	if err != nil {
		t.Fatalf("fallback without maxPage failed: %v", err)
	}
	if len(got) != totalUsage {
		t.Fatalf("got %d transactions, want %d", len(got), totalUsage)
	}
}

func TestFetchTransactionsMaxPageGrowingMidPaginationAbortsAndSplits(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour)
	mid := start.Add(2 * time.Hour)
	win := Window{From: "2026-12-01", To: "2026-12-01", TimeZone: "UTC", Start: start, End: end}

	var seen []EventsRequest
	two, three, one := 2.0, 3.0, 1.0
	lister := func(_ context.Context, r EventsRequest) (EventsPage, error) {
		seen = append(seen, r)
		if r.Name != "ai_usage" {
			return EventsPage{MaxPage: &one}, nil
		}
		if r.Start.Equal(start) && r.End.Equal(end) {
			if r.Page == 1 {
				// Return a stale item that must be discarded once page 2 overflows.
				return EventsPage{
					Items:   []any{usageEvent("ghost", ISO(start.Add(time.Minute)), map[string]any{"entry_id": "ghost", "credits": 99.0})},
					MaxPage: &two,
				}, nil
			}
			// Page 2 discovers maxPage grew to 3 (> MaxPagesPerSubrange=2).
			return EventsPage{MaxPage: &three}, nil
		}
		if r.Start.Equal(mid) {
			return EventsPage{
				Items:   []any{usageEvent("right", ISO(mid.Add(time.Minute)), map[string]any{"entry_id": "right", "credits": 5.0})},
				MaxPage: &one,
			}, nil
		}
		return EventsPage{
			Items:   []any{usageEvent("left", ISO(start.Add(time.Minute)), map[string]any{"entry_id": "left", "credits": 4.0})},
			MaxPage: &one,
		}, nil
	}

	h := &History{
		List:    lister,
		Sources: func(string) CreditSourceReads { return &fakeReads{} },
		Limits:  HistoryLimits{MaxPagesPerSubrange: 2, TargetPagesPerSubrange: 2},
	}
	got, err := h.FetchTransactions(context.Background(), "cus", win)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || got[0].ID != "right" || got[1].ID != "left" {
		t.Fatalf("got %+v, want [right left] with ghost discarded", got)
	}
	for _, r := range seen {
		if r.Name == "ai_usage" && r.Start.Equal(start) && r.End.Equal(end) && r.Page > 2 {
			t.Fatalf("unexpected page %d on full range after overflow", r.Page)
		}
	}
}

func TestFetchTransactionsBoundaryDedupeSubMillisecondAndOrder(t *testing.T) {
	for _, inclusiveEnd := range []bool{true, false} {
		name := "half_open"
		if inclusiveEnd {
			name = "inclusive_end"
		}
		t.Run(name, func(t *testing.T) {
			start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			end := start.Add(4 * time.Hour)
			mid := start.Add(2 * time.Hour)
			win := Window{From: "2026-12-01", To: "2026-12-01", TimeZone: "UTC", Start: start, End: end}

			store := &polarEventStore{t: t, inclusiveEnd: inclusiveEnd}
			// Fill enough events (>200) to force a binary split at mid when MaxPagesPerSubrange=2.
			for i := 0; i < 110; i++ {
				at := start.Add(time.Duration(i+1) * time.Minute)
				id := fmt.Sprintf("l-%03d", i)
				store.add("ai_usage", at, map[string]any{
					"id": id, "name": "ai_usage", "source": "user", "timestamp": ISO(at),
					"metadata": map[string]any{"entry_id": id, "credits": 1.0},
				})
			}
			for i := 0; i < 110; i++ {
				at := mid.Add(time.Duration(i+1) * time.Minute)
				id := fmt.Sprintf("r-%03d", i)
				store.add("ai_usage", at, map[string]any{
					"id": id, "name": "ai_usage", "source": "user", "timestamp": ISO(at),
					"metadata": map[string]any{"entry_id": id, "credits": 1.0},
				})
			}
			// Boundary and sub-millisecond events around mid, start, and end.
			subBeforeMid := mid.Add(-500 * time.Microsecond)
			subAfterMid := mid.Add(500 * time.Microsecond)
			endSubBefore := end.Add(-500 * time.Microsecond)
			store.add("ai_usage", subBeforeMid, map[string]any{
				"id": "sub-before-mid", "name": "ai_usage", "source": "user", "timestamp": subBeforeMid.Format(time.RFC3339Nano),
				"metadata": map[string]any{"entry_id": "sub-before-mid", "credits": 1.0},
			})
			store.add("ai_usage", mid, map[string]any{
				"id": "exact-mid", "name": "ai_usage", "source": "user", "timestamp": ISO(mid),
				"metadata": map[string]any{"entry_id": "exact-mid", "credits": 7.0},
			})
			store.add("ai_usage", subAfterMid, map[string]any{
				"id": "sub-after-mid", "name": "ai_usage", "source": "user", "timestamp": subAfterMid.Format(time.RFC3339Nano),
				"metadata": map[string]any{"entry_id": "sub-after-mid", "credits": 1.0},
			})
			store.add("ai_usage", start, map[string]any{
				"id": "exact-start", "name": "ai_usage", "source": "user", "timestamp": ISO(start),
				"metadata": map[string]any{"entry_id": "exact-start", "credits": 1.0},
			})
			store.add("ai_usage", start.Add(-time.Millisecond), map[string]any{
				"id": "before-start", "name": "ai_usage", "source": "user", "timestamp": ISO(start.Add(-time.Millisecond)),
				"metadata": map[string]any{"entry_id": "before-start", "credits": 1.0},
			})
			store.add("ai_usage", endSubBefore, map[string]any{
				"id": "before-end-subms", "name": "ai_usage", "source": "user", "timestamp": endSubBefore.Format(time.RFC3339Nano),
				"metadata": map[string]any{"entry_id": "before-end-subms", "credits": 1.0},
			})
			store.add("ai_usage", end, map[string]any{
				"id": "exact-end-excluded", "name": "ai_usage", "source": "user", "timestamp": ISO(end),
				"metadata": map[string]any{"entry_id": "exact-end-excluded", "credits": 1.0},
			})
			// Same logical entry_id in both halves: newest-first traversal visits
			// right first and left second, so older left replaces right (matching -timestamp).
			store.add("ai_usage", mid.Add(30*time.Minute), map[string]any{
				"id": "dup-new", "name": "ai_usage", "source": "user", "timestamp": ISO(mid.Add(30 * time.Minute)),
				"metadata": map[string]any{"entry_id": "shared-entry", "credits": 10.0},
			})
			store.add("ai_usage", start.Add(30*time.Minute), map[string]any{
				"id": "dup-old", "name": "ai_usage", "source": "user", "timestamp": ISO(start.Add(30 * time.Minute)),
				"metadata": map[string]any{"entry_id": "shared-entry", "credits": 20.0},
			})

			h := &History{
				List:    store.list,
				Sources: func(string) CreditSourceReads { return &fakeReads{} },
				Limits:  HistoryLimits{MaxPagesPerSubrange: 2, TargetPagesPerSubrange: 2, MaxSplitFanout: 2},
			}
			got, err := h.FetchTransactions(context.Background(), "cus", win)
			if err != nil {
				t.Fatalf("FetchTransactions failed: %v", err)
			}
			// 220 bulk + 5 boundary/sub-ms included + 1 shared-entry = 226
			if len(got) != 226 {
				t.Fatalf("got %d transactions, want 226", len(got))
			}
			byID := map[string]Transaction{}
			for i, tx := range got {
				if _, dup := byID[tx.ID]; dup {
					t.Fatalf("duplicate transaction ID %q", tx.ID)
				}
				byID[tx.ID] = tx
				if i > 0 && TransactionOrder(got[i-1], tx) > 0 {
					t.Fatalf("sort violation at %d: %+v before %+v", i, got[i-1], tx)
				}
			}
			for _, mustHave := range []string{"sub-before-mid", "exact-mid", "sub-after-mid", "exact-start", "before-end-subms", "shared-entry"} {
				if _, ok := byID[mustHave]; !ok {
					t.Errorf("missing expected transaction %q", mustHave)
				}
			}
			for _, mustDrop := range []string{"before-start", "exact-end-excluded"} {
				if _, ok := byID[mustDrop]; ok {
					t.Errorf("unexpected out-of-window transaction %q", mustDrop)
				}
			}
			if byID["shared-entry"].Credits != 20.0 {
				t.Fatalf("shared-entry credits = %v, want 20 (newest-first traversal matches -timestamp)", byID["shared-entry"].Credits)
			}
		})
	}
}

func TestFetchTransactionsSystemStreamSplitPreservesCreditOverlapAndClassification(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour)
	mid := start.Add(2 * time.Hour)
	win := Window{From: "2026-12-01", To: "2026-12-01", TimeZone: "UTC", Start: start, End: end}

	// Inclusive end forces boundary events to appear in both halves so we also
	// verify deduplication does not cause false ambiguity in ClassifyCreditSources.
	store := &polarEventStore{t: t, inclusiveEnd: true}

	// Populate >200 filler credits and >200 filler benefits so BOTH system streams split.
	for i := 0; i < 210; i++ {
		at := start.Add(time.Duration(i+1) * time.Minute)
		store.add("meter.credited", at, creditEvent(fmt.Sprintf("fill-c-%03d", i), ISO(at), 10, true))
		store.add("benefit.granted", at.Add(10*time.Second), benefitEvent(fmt.Sprintf("fill-b-%03d", i), ISO(at.Add(10*time.Second)), "g-other"))
	}

	// 1. Cross-boundary pair: credit at mid-2s (left half), benefit at mid+1s (right half).
	store.add("meter.credited", mid.Add(-2*time.Second), creditEvent("cross-split", ISO(mid.Add(-2*time.Second)), 50_000, true))
	store.add("benefit.granted", mid.Add(time.Second), benefitEvent("b-cross", ISO(mid.Add(time.Second)), "g-pack"))

	// 2. Exact boundary credit (duplicated across inclusive halves) + benefit 1s later.
	store.add("meter.credited", mid, creditEvent("exact-mid-c", ISO(mid), 200_000, false))
	store.add("benefit.granted", mid.Add(time.Second), benefitEvent("b-mid", ISO(mid.Add(time.Second)), "g-sub"))

	// 3. End-of-window overlap pair: credit at end-1s, benefit at end+3s (inside +5s overlap).
	store.add("meter.credited", end.Add(-time.Second), creditEvent("end-overlap", ISO(end.Add(-time.Second)), 40_000, true))
	store.add("benefit.granted", end.Add(3*time.Second), benefitEvent("b-end", ISO(end.Add(3*time.Second)), "g-gift"))

	// 4. Start-of-window overlap ambiguity: credit at start-1s (outside window,
	// inside -5s overlap) + credit at start+1s sharing one benefit at start+2s.
	store.add("meter.credited", start.Add(-time.Second), creditEvent("pre-start-ambig", ISO(start.Add(-time.Second)), 30_000, true))
	store.add("meter.credited", start.Add(time.Second), creditEvent("in-start-ambig", ISO(start.Add(time.Second)), 30_000, true))
	store.add("benefit.granted", start.Add(2*time.Second), benefitEvent("b-ambig", ISO(start.Add(2*time.Second)), "g-ambig"))

	reads := &fakeReads{
		grants: map[string]any{
			"g-pack":  grant("g-pack", "o-pack", nil, 50_000, true),
			"g-sub":   grant("g-sub", nil, "s1", 200_000, false),
			"g-gift":  grant("g-gift", "o-gift", nil, 40_000, true),
			"g-ambig": grant("g-ambig", "o-pack", nil, 30_000, true),
			"g-other": grant("g-other", nil, "s1", 999, false),
		},
		orders: map[string]any{
			"o-pack": map[string]any{"id": "o-pack", "customer_id": "cus", "product_id": CreditPackProductIDs[0], "subscription_id": nil, "paid": true, "total_amount": 500.0},
			"o-gift": map[string]any{"id": "o-gift", "customer_id": "cus", "product_id": GiftFulfillmentProductIDs[0], "subscription_id": nil, "paid": true, "total_amount": 0.0,
				"metadata": map[string]any{"source": "dimabot_gift_fulfillment", "gift_id": "gift-1"}},
		},
	}

	h := &History{
		List:    store.list,
		Sources: func(string) CreditSourceReads { return reads },
		Limits:  HistoryLimits{MaxPagesPerSubrange: 2, TargetPagesPerSubrange: 2, MaxSplitFanout: 2},
	}
	got, err := h.FetchTransactions(context.Background(), "cus", win)
	if err != nil {
		t.Fatalf("FetchTransactions failed: %v", err)
	}

	// Verify initial system stream requests preserved the ±5s overlap.
	for _, streamName := range []string{"meter.credited", "benefit.granted", "benefit.cycled"} {
		found := false
		for _, r := range store.seen {
			if r.Name == streamName && r.Start.Equal(start.Add(-5*time.Second)) && r.End.Equal(end.Add(5*time.Second)) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("stream %s did not start with ±5s overlap window", streamName)
		}
	}

	byID := map[string]Transaction{}
	for _, tx := range got {
		byID[tx.ID] = tx
	}
	if _, ok := byID["polar-credit:pre-start-ambig"]; ok {
		t.Fatal("pre-start overlap event must not be included in returned transactions")
	}
	checks := map[string]string{
		"polar-credit:cross-split":    "purchased_pack",
		"polar-credit:exact-mid-c":    "subscription_credits",
		"polar-credit:end-overlap":    "gifted_credits",
		"polar-credit:in-start-ambig": "native_grant", // ambiguous with pre-start-ambig
	}
	for id, wantType := range checks {
		tx, ok := byID[id]
		if !ok {
			t.Fatalf("missing transaction %s", id)
		}
		if tx.AdjustmentType == nil || *tx.AdjustmentType != wantType {
			t.Errorf("%s adjustmentType = %v, want %s", id, tx.AdjustmentType, wantType)
		}
	}
}

func TestFetchTransactionsPathologicalDenseSpikeAndBounds(t *testing.T) {
	start := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC) // 60 days
	win := Window{From: "2026-10-20", To: "2026-12-19", TimeZone: "UTC", Start: start, End: end}

	t.Run("dense_spike_with_max_page", func(t *testing.T) {
		spikeAt := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
		calls := 0
		dense, empty := 150.0, 0.0
		lister := func(_ context.Context, r EventsRequest) (EventsPage, error) {
			calls++
			if r.Name == "ai_usage" && !spikeAt.Before(r.Start) && !spikeAt.After(r.End) {
				return EventsPage{MaxPage: &dense}, nil
			}
			return EventsPage{MaxPage: &empty}, nil
		}
		_, err := historyWith(lister, &fakeReads{}).FetchTransactions(context.Background(), "cus", win)
		if !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("dense 1ms spike error = %v, want ErrHistoryTooLarge", err)
		}
		if calls > 100 {
			t.Fatalf("dense 1ms spike took %d requests, expected bounded binary narrowing <= 100", calls)
		}
	})

	t.Run("infinite_max_page", func(t *testing.T) {
		inf := math.Inf(1)
		calls := 0
		lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{MaxPage: &inf}, nil
		}
		_, err := historyWith(lister, &fakeReads{}).FetchTransactions(context.Background(), "cus", win)
		if !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("infinite maxPage error = %v, want ErrHistoryTooLarge", err)
		}
		if calls > 100 {
			t.Fatalf("infinite maxPage took %d requests, expected <= 100", calls)
		}
	})

	t.Run("subrange_cap", func(t *testing.T) {
		over := 150.0
		calls := 0
		lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{MaxPage: &over}, nil
		}
		h := &History{
			List:    lister,
			Sources: func(string) CreditSourceReads { return &fakeReads{} },
			Limits:  HistoryLimits{MaxSubrangesPerStream: 3},
		}
		if _, err := h.FetchTransactions(context.Background(), "cus", win); !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("subrange cap error = %v, want ErrHistoryTooLarge", err)
		}
		if calls != 2 {
			t.Fatalf("calls = %d, want 2 (root splits into 2 children; first child hits subrange cap)", calls)
		}
	})

	t.Run("request_cap", func(t *testing.T) {
		over := 150.0
		calls := 0
		lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{MaxPage: &over}, nil
		}
		h := &History{
			List:    lister,
			Sources: func(string) CreditSourceReads { return &fakeReads{} },
			Limits:  HistoryLimits{MaxRequestsPerStream: 5},
		}
		if _, err := h.FetchTransactions(context.Background(), "cus", win); !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("request cap error = %v, want ErrHistoryTooLarge", err)
		}
		if calls != 5 {
			t.Fatalf("calls = %d, want 5", calls)
		}
	})

	t.Run("total_request_cap", func(t *testing.T) {
		two := 2.0
		calls := 0
		lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{MaxPage: &two}, nil
		}
		h := &History{
			List:    lister,
			Sources: func(string) CreditSourceReads { return &fakeReads{} },
			Limits:  HistoryLimits{MaxTotalRequests: 5},
		}
		if _, err := h.FetchTransactions(context.Background(), "cus", win); !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("total request cap error = %v, want ErrHistoryTooLarge", err)
		}
		if calls != 5 {
			t.Fatalf("calls = %d, want 5", calls)
		}
	})

	t.Run("depth_cap", func(t *testing.T) {
		over := 150.0
		calls := 0
		lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{MaxPage: &over}, nil
		}
		h := &History{
			List:    lister,
			Sources: func(string) CreditSourceReads { return &fakeReads{} },
			Limits:  HistoryLimits{MaxSplitDepth: 2},
		}
		if _, err := h.FetchTransactions(context.Background(), "cus", win); !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("depth cap error = %v, want ErrHistoryTooLarge", err)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3 (depths 0, 1, 2)", calls)
		}
	})

	t.Run("oversized_request_cap_without_max_page", func(t *testing.T) {
		calls := 0
		lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{HasNextPage: true}, nil
		}
		h := &History{
			List:    lister,
			Sources: func(string) CreditSourceReads { return &fakeReads{} },
			Limits:  HistoryLimits{MaxPagesPerSubrange: 2, MaxOversizedReqsPerStream: 4},
		}
		if _, err := h.FetchTransactions(context.Background(), "cus", win); !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("oversized cap error = %v, want ErrHistoryTooLarge", err)
		}
		if calls != 4 {
			t.Fatalf("calls = %d, want 4", calls)
		}
	})

	t.Run("zero_width_window_oversized", func(t *testing.T) {
		over := 101.0
		calls := 0
		lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{MaxPage: &over}, nil
		}
		zeroWin := Window{From: "2026-12-01", To: "2026-12-01", TimeZone: "UTC", Start: end, End: end}
		if _, err := historyWith(lister, &fakeReads{}).FetchTransactions(context.Background(), "cus", zeroWin); !errors.Is(err, ErrHistoryTooLarge) {
			t.Fatalf("zero-width window error = %v, want ErrHistoryTooLarge", err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})
}

func TestFetchTransactionsPacingAndContextCancellation(t *testing.T) {
	clock := &recordingClock{now: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)}
	one := 1.0
	callIdx := 0
	lister := func(_ context.Context, _ EventsRequest) (EventsPage, error) {
		callIdx++
		switch callIdx {
		case 1:
			// Simulate 100 ms RTT: next request should sleep 150 ms.
			clock.now = clock.now.Add(100 * time.Millisecond)
		case 2:
			// Simulate 300 ms RTT (>= 250 ms pacing): next request should sleep 0.
			clock.now = clock.now.Add(300 * time.Millisecond)
		case 3:
			// Instant response: next request should sleep full 250 ms.
		}
		return EventsPage{MaxPage: &one}, nil
	}
	h := &History{
		List:    lister,
		Sources: func(string) CreditSourceReads { return &fakeReads{} },
		Clock:   clock,
		Pacing:  250 * time.Millisecond,
	}
	if _, err := h.FetchTransactions(context.Background(), "cus", testWindow()); err != nil {
		t.Fatalf("FetchTransactions failed: %v", err)
	}
	wantSleeps := []time.Duration{150 * time.Millisecond, 250 * time.Millisecond}
	if !slices.Equal(clock.sleeps, wantSleeps) {
		t.Fatalf("sleeps = %v, want %v", clock.sleeps, wantSleeps)
	}

	// Context canceled during pacing stops immediately before the next List call.
	ctx, cancel := context.WithCancel(context.Background())
	cancelClock := &recordingClock{now: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC), cancelOnCall: 1, cancelFunc: cancel}
	calls := 0
	hCancel := &History{
		List: func(_ context.Context, _ EventsRequest) (EventsPage, error) {
			calls++
			return EventsPage{MaxPage: &one}, nil
		},
		Sources: func(string) CreditSourceReads { return &fakeReads{} },
		Clock:   cancelClock,
		Pacing:  250 * time.Millisecond,
	}
	if _, err := hCancel.FetchTransactions(ctx, "cus", testWindow()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled pacing error = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (must stop when pacing sleep cancels)", calls)
	}
}

func TestPolarEventListerRateLimitBackoff(t *testing.T) {
	req := EventsRequest{
		CustomerID: "cus", Name: "ai_usage", Source: "user",
		Start: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Page:  1, Limit: 100,
	}

	t.Run("retries_429_then_succeeds", func(t *testing.T) {
		clock := &recordingClock{now: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)}
		attempts := 0
		env := &core.Env{
			Vars:  core.MapVars{"POLARSH_OAT": "tok"},
			Clock: clock,
			HTTP: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				attempts++
				if attempts <= 2 {
					return httpJSONResponse(http.StatusTooManyRequests, `{"detail":"rate limited"}`), nil
				}
				return httpJSONResponse(http.StatusOK, `{"items":[],"pagination":{"max_page":1}}`), nil
			}),
		}
		h := NewHistory(env)
		page, err := h.List(context.Background(), req)
		if err != nil {
			t.Fatalf("List failed after 429 retries: %v", err)
		}
		if attempts != 3 || page.MaxPage == nil || *page.MaxPage != 1 {
			t.Fatalf("attempts = %d page = %+v", attempts, page)
		}
		want := []time.Duration{2 * time.Second, 4 * time.Second}
		if !slices.Equal(clock.sleeps, want) {
			t.Fatalf("backoffs = %v, want %v", clock.sleeps, want)
		}
	})

	t.Run("exhausts_429_retries_with_safe_error", func(t *testing.T) {
		clock := &recordingClock{now: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)}
		attempts := 0
		env := &core.Env{
			Vars:  core.MapVars{"POLARSH_OAT": "tok"},
			Clock: clock,
			HTTP: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				attempts++
				return httpJSONResponse(http.StatusTooManyRequests, `{"secret":"do-not-leak"}`), nil
			}),
		}
		h := NewHistory(env)
		_, err := h.List(context.Background(), req)
		if err == nil || err.Error() != "Polar event list failed with HTTP 429" {
			t.Fatalf("error = %v, want HTTP 429 safe error", err)
		}
		if attempts != 4 || !slices.Equal(clock.sleeps, polarRateLimitBackoffs) {
			t.Fatalf("attempts = %d sleeps = %v", attempts, clock.sleeps)
		}
	})

	t.Run("does_not_retry_non_429", func(t *testing.T) {
		clock := &recordingClock{now: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)}
		attempts := 0
		env := &core.Env{
			Vars:  core.MapVars{"POLARSH_OAT": "tok"},
			Clock: clock,
			HTTP: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				attempts++
				return httpJSONResponse(http.StatusBadGateway, `{"error":"upstream"}`), nil
			}),
		}
		h := NewHistory(env)
		_, err := h.List(context.Background(), req)
		if err == nil || err.Error() != "Polar event list failed with HTTP 502" {
			t.Fatalf("error = %v, want HTTP 502", err)
		}
		if attempts != 1 || len(clock.sleeps) != 0 {
			t.Fatalf("non-429 must not retry: attempts=%d sleeps=%v", attempts, clock.sleeps)
		}
	})

	t.Run("cancel_during_429_sleep", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		clock := &recordingClock{now: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC), cancelOnCall: 1, cancelFunc: cancel}
		attempts := 0
		env := &core.Env{
			Vars:  core.MapVars{"POLARSH_OAT": "tok"},
			Clock: clock,
			HTTP: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				attempts++
				return httpJSONResponse(http.StatusTooManyRequests, `{}`), nil
			}),
		}
		h := NewHistory(env)
		_, err := h.List(ctx, req)
		if err == nil || err.Error() != "Polar event list timed out" {
			t.Fatalf("error = %v, want timed out", err)
		}
		if attempts != 1 {
			t.Fatalf("attempts = %d, want 1", attempts)
		}
	})
}

func TestSplitTimeRange(t *testing.T) {
	limits := (HistoryLimits{}).resolve()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// Unsplittable 1 ms and 0 ms spans.
	if _, ok := splitTimeRange(timeRange{start: base, end: base.Add(time.Millisecond)}, 150, limits, 8); ok {
		t.Fatal("1 ms span must not split")
	}
	if _, ok := splitTimeRange(timeRange{start: base, end: base}, 150, limits, 8); ok {
		t.Fatal("0 ms span must not split")
	}

	// Minimum splittable 2 ms span splits cleanly into two 1 ms halves.
	twoMS, ok := splitTimeRange(timeRange{start: base, end: base.Add(2 * time.Millisecond)}, 350, limits, 8)
	if !ok || len(twoMS) != 2 || !twoMS[0].start.Equal(base) || !twoMS[0].end.Equal(base.Add(time.Millisecond)) || !twoMS[1].start.Equal(twoMS[0].end) || !twoMS[1].end.Equal(base.Add(2*time.Millisecond)) {
		t.Fatalf("2 ms split = %+v %v", twoMS, ok)
	}

	// Adaptive fan-out for maxPage=350 -> 7 contiguous millisecond-aligned parts.
	parts, ok := splitTimeRange(timeRange{start: base, end: base.Add(50 * 24 * time.Hour)}, 350, limits, 256)
	if !ok || len(parts) != 7 {
		t.Fatalf("adaptive 350-page split = %d parts, want 7", len(parts))
	}
	if !parts[0].start.Equal(base) || !parts[len(parts)-1].end.Equal(base.Add(50*24*time.Hour)) {
		t.Fatalf("split endpoints mismatch: %+v .. %+v", parts[0], parts[len(parts)-1])
	}
	for i := 1; i < len(parts); i++ {
		if !parts[i].start.Equal(parts[i-1].end) || !parts[i].start.Before(parts[i].end) {
			t.Fatalf("non-contiguous or empty part at %d: %+v", i, parts[i])
		}
	}

	// Spike detection: when maxPage does not shrink by >=25% vs parent, fall back to binary split.
	spike, ok := splitTimeRange(timeRange{start: base, end: base.Add(24 * time.Hour), depth: 1, parentMaxPage: 150}, 150, limits, 256)
	if !ok || len(spike) != 2 || spike[0].depth != 2 {
		t.Fatalf("spike split = %+v %v, want 2 parts at depth 2", spike, ok)
	}

	// Huge finite maxPage caps at MaxSplitFanout without int overflow.
	huge, ok := splitTimeRange(timeRange{start: base, end: base.Add(24 * time.Hour)}, math.MaxFloat64, limits, 256)
	if !ok || len(huge) != limits.MaxSplitFanout {
		t.Fatalf("MaxFloat64 split = %d parts, want %d", len(huge), limits.MaxSplitFanout)
	}

	// Remaining subrange budget clamps fan-out.
	clamped, ok := splitTimeRange(timeRange{start: base, end: base.Add(24 * time.Hour)}, 500, limits, 3)
	if !ok || len(clamped) != 3 {
		t.Fatalf("clamped split = %d parts, want 3", len(clamped))
	}
}
