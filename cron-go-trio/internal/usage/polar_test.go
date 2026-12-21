package usage

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/billing"
)

func usageEvent(id, at string, metadata map[string]any) any {
	return map[string]any{"id": id, "name": "ai_usage", "source": "user", "timestamp": at, "metadata": metadata}
}

func TestNormalizeUsageEventRejectsMalformedEvents(t *testing.T) {
	bad := []map[string]any{
		{"name": "ai_usage", "source": "system", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"credits": 1.0}},
		{"name": "other", "source": "user", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"credits": 1.0}},
		{"name": "ai_usage", "source": "user", "timestamp": "nope", "metadata": map[string]any{"credits": 1.0}},
		{"name": "ai_usage", "source": "user", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"credits": ""}},
		{"name": "ai_usage", "source": "user", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"credits": true}},
		{"name": "ai_usage", "source": "user", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"credits": nil}},
		{"name": "ai_usage", "source": "user", "timestamp": "2026-12-01T00:00:00Z", "metadata": "credits"},
	}
	for _, event := range bad {
		if _, ok := NormalizeUsageEvent(event); ok {
			t.Errorf("accepted %v", event)
		}
	}
}

func TestNormalizeUsageEventSanitizesText(t *testing.T) {
	event := map[string]any{"id": "evt ñ", "name": "ai_usage", "source": "user", "timestamp": "2026-12-01T00:00:00.123456Z",
		"metadata": map[string]any{"credits": "15", "schema_version": "1", "entry_id": "señal", "operation": "voz✓",
			"provider": " openrouter ", "category": "uncategorized", "usage_source": "chat", "quantity": false, "unit": "tokens"}}
	tx, ok := NormalizeUsageEvent(event)
	if !ok {
		t.Fatal("event rejected")
	}
	if tx.ID != "usage-1796083200123" {
		t.Fatalf("multibyte IDs are unsafe and fall back to the timestamp, got %q", tx.ID)
	}
	if tx.Credits != 15 || !tx.Itemized || tx.Operation != "usage" || tx.Provider != "openrouter" || tx.Quantity != nil || *tx.Unit != "tokens" {
		t.Fatalf("normalized = %+v", tx)
	}
	if tx.Category != "uncategorized" || tx.EntryKind != "usage" || tx.AdjustmentType != nil {
		t.Fatalf("classification = %+v", tx)
	}
}

func creditEvent(id, at string, units float64, rollover bool) map[string]any {
	return map[string]any{"id": id, "name": "meter.credited", "source": "system", "timestamp": at,
		"metadata": map[string]any{"meter_id": billing.MeterID, "units": units, "rollover": rollover}}
}

func TestNormalizeCreditEvent(t *testing.T) {
	tx, ok := NormalizeCreditEvent(creditEvent("c1", "2026-12-01T00:00:00Z", 25000, false))
	if !ok || tx.ID != "polar-credit:c1" || tx.Credits != -25000 || tx.Operation != "period_credit_grant" || *tx.AdjustmentType != "native_grant" {
		t.Fatalf("credit = %+v %v", tx, ok)
	}
	for _, event := range []map[string]any{
		creditEvent("c1", "2026-12-01T00:00:00Z", 0, true),
		{"id": "c1", "name": "meter.credited", "source": "system", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"meter_id": "other", "units": 5.0, "rollover": true}},
		{"id": "c1", "name": "meter.credited", "source": "system", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"meterId": billing.MeterID, "units": "5", "rollover": true}},
		{"id": "c1", "name": "meter.credited", "source": "system", "timestamp": "2026-12-01T00:00:00Z", "metadata": map[string]any{"meterId": billing.MeterID, "units": 5.0, "rollover": "true"}},
	} {
		if _, ok := NormalizeCreditEvent(event); ok {
			t.Errorf("accepted %v", event)
		}
	}
}

type fakeReads struct {
	grants   map[string]any
	orders   map[string]any
	grantErr error
	calls    int
}

func (f *fakeReads) Grant(_ context.Context, id string) (any, bool, error) {
	f.calls++
	if f.grantErr != nil {
		return nil, false, f.grantErr
	}
	g, ok := f.grants[id]
	return g, ok, nil
}

func (f *fakeReads) Order(_ context.Context, id string) (any, error) {
	o, ok := f.orders[id]
	if !ok {
		return nil, &billing.HTTPError{Status: 404}
	}
	return o, nil
}

func benefitEvent(id, at, grantID string) map[string]any {
	return map[string]any{"id": id, "name": "benefit.granted", "source": "system", "timestamp": at,
		"metadata": map[string]any{"benefit_type": "meter_credit", "benefit_grant_id": grantID, "benefit_id": "b1"}}
}

func grant(id, order, subscription any, units float64, rollover bool) map[string]any {
	return map[string]any{"id": id, "customer_id": "cus", "benefit_id": "b1", "order_id": order, "subscription_id": subscription,
		"benefit": map[string]any{"id": "b1", "type": "meter_credit", "properties": map[string]any{"meter_id": billing.MeterID, "units": units, "rollover": rollover}}}
}

func TestClassifyCreditSources(t *testing.T) {
	events := []map[string]any{
		creditEvent("sub", "2026-12-01T00:00:00Z", 200000, false), benefitEvent("e1", "2026-12-01T00:00:02Z", "g-sub"),
		creditEvent("pack", "2026-12-02T00:00:00Z", 50000, true), benefitEvent("e2", "2026-12-02T00:00:01Z", "g-pack"),
		creditEvent("gift", "2026-12-03T00:00:00Z", 40000, true), benefitEvent("e3", "2026-12-03T00:00:05Z", "g-gift"),
		creditEvent("late", "2026-12-04T00:00:00Z", 10, true), benefitEvent("e4", "2026-12-04T00:00:06Z", "g-late"),
	}
	reads := &fakeReads{grants: map[string]any{
		"g-sub":  grant("g-sub", nil, "s1", 1, false),
		"g-pack": grant("g-pack", "o-pack", nil, 50000, true),
		"g-gift": grant("g-gift", "o-gift", nil, 40000, true),
		"g-late": grant("g-late", nil, "s1", 10, true),
	}, orders: map[string]any{
		"o-pack": map[string]any{"id": "o-pack", "customer_id": "cus", "product_id": CreditPackProductIDs[1], "subscription_id": nil, "paid": true, "total_amount": 500.0},
		"o-gift": map[string]any{"id": "o-gift", "customer_id": "cus", "product_id": GiftFulfillmentProductIDs[0], "subscription_id": nil, "paid": true, "total_amount": 0.0,
			"metadata": map[string]any{"source": "dimabot_gift_fulfillment", "gift_id": "gift_1"}},
	}}
	got, err := ClassifyCreditSources(context.Background(), "cus", events, reads)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"sub": "subscription_credits", "pack": "purchased_pack", "gift": "gifted_credits"}
	if len(got) != len(want) {
		t.Fatalf("sources = %+v", got)
	}
	for _, s := range got {
		if want[s.EventID] != s.Type {
			t.Errorf("%s = %s, want %s", s.EventID, s.Type, want[s.EventID])
		}
	}
}

func TestClassifyCreditSourcesSkipsAmbiguousAndUnverifiedPairs(t *testing.T) {
	events := []map[string]any{
		creditEvent("a", "2026-12-01T00:00:00Z", 50000, true), creditEvent("b", "2026-12-01T00:00:01Z", 50000, true),
		benefitEvent("e1", "2026-12-01T00:00:02Z", "g"),
		creditEvent("c", "2026-12-02T00:00:00Z", 99, true), benefitEvent("e2", "2026-12-02T00:00:01Z", "g"),
	}
	other := grant("g", "o", nil, 50000, true)
	other["customer_id"] = "someone-else"
	// Two credits match one benefit: neither is classified, so the (missing)
	// order is never read.
	got, err := ClassifyCreditSources(context.Background(), "cus", events, &fakeReads{grants: map[string]any{"g": grant("g", "o", nil, 50000, true)}, orders: map[string]any{}})
	if err != nil || len(got) != 0 {
		t.Fatalf("ambiguous pairs must be skipped: %+v %v", got, err)
	}
	got, err = ClassifyCreditSources(context.Background(), "cus", events, &fakeReads{grants: map[string]any{"g": other}})
	if err != nil || len(got) != 0 {
		t.Fatalf("another customer's grant must be ignored: %+v %v", got, err)
	}
	broken := grant("g", nil, "s", 1, true)
	delete(broken, "benefit")
	if _, err := ClassifyCreditSources(context.Background(), "cus", events, &fakeReads{grants: map[string]any{"g": broken}}); !errors.Is(err, errTypeError) {
		t.Fatalf("a grant without its benefit is malformed, got %v", err)
	}
	failing := &fakeReads{grantErr: &billing.HTTPError{Status: 503}}
	if _, err := ClassifyCreditSources(context.Background(), "cus", events, failing); err == nil {
		t.Fatal("grant lookup failures fail the sync")
	}
}

func listerFrom(pages map[string][]EventsPage, fail map[string]error, seen *[]EventsRequest) EventLister {
	return func(_ context.Context, r EventsRequest) (EventsPage, error) {
		*seen = append(*seen, r)
		if err := fail[r.Name]; err != nil {
			return EventsPage{}, err
		}
		list := pages[r.Name]
		if r.Page > len(list) {
			return EventsPage{}, nil
		}
		return list[r.Page-1], nil
	}
}

func historyWith(lister EventLister, reads CreditSourceReads) *History {
	return &History{List: lister, Sources: func(string) CreditSourceReads { return reads }}
}

func testWindow() Window {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	return Window{From: "2026-12-01", To: "2026-12-03", TimeZone: "UTC", Start: start, End: start.Add(72 * time.Hour)}
}

func TestFetchTransactionsPagesFiltersAndSorts(t *testing.T) {
	two := 2.0
	var seen []EventsRequest
	pages := map[string][]EventsPage{
		"ai_usage": {
			{Items: []any{usageEvent("u1", "2026-12-01T10:00:00Z", map[string]any{"credits": 5.0, "entry_id": "a"}), 7.0}, MaxPage: &two},
			{Items: []any{
				usageEvent("u2", "2026-12-02T10:00:00Z", map[string]any{"credits": 6.0, "entry_id": "b"}),
				usageEvent("u3", "2026-11-30T23:59:59Z", map[string]any{"credits": 6.0, "entry_id": "outside"}),
				usageEvent("u4", "2026-12-02T10:00:00Z", map[string]any{"credits": 1.0, "entry_id": "a"}),
			}, MaxPage: &two},
		},
		"meter.credited":  {{Items: []any{creditEvent("c1", "2026-12-03T00:00:00Z", 100, true)}, HasNextPage: false}},
		"benefit.granted": {{Items: []any{benefitEvent("e1", "2026-12-03T00:00:01Z", "g")}}},
	}
	reads := &fakeReads{grants: map[string]any{"g": grant("g", nil, "s", 100, true)}}
	got, err := historyWith(listerFrom(pages, nil, &seen), reads).FetchTransactions(context.Background(), "cus", testWindow())
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, tx := range got {
		ids = append(ids, tx.ID)
	}
	if len(ids) != 3 || ids[0] != "polar-credit:c1" || ids[1] != "b" || ids[2] != "a" {
		t.Fatalf("ids = %v", ids)
	}
	if got[1].Credits != 6 || got[2].Credits != 1 || *got[0].AdjustmentType != "subscription_credits" {
		t.Fatalf("a later page replaces the same entry, and credit purpose is applied: %+v", got)
	}
	var system *EventsRequest
	for i := range seen {
		if seen[i].Name == "meter.credited" {
			system = &seen[i]
		}
	}
	if system == nil || !system.Start.Equal(testWindow().Start.Add(-5*time.Second)) || system.Limit != 100 {
		t.Fatalf("system streams widen the window by 5 s: %+v", system)
	}
}

func TestFetchTransactionsFailsOnProviderErrorsAndLimits(t *testing.T) {
	var seen []EventsRequest
	providerDown := errors.New("Polar event list failed with HTTP 502")
	_, err := historyWith(listerFrom(nil, map[string]error{"benefit.cycled": providerDown}, &seen), &fakeReads{}).FetchTransactions(context.Background(), "cus", testWindow())
	if !errors.Is(err, providerDown) {
		t.Fatalf("provider failure = %v", err)
	}
	full := make([]any, 100)
	for i := range full {
		full[i] = 1.0
	}
	endless := func(_ context.Context, r EventsRequest) (EventsPage, error) { return EventsPage{Items: full}, nil }
	if _, err := historyWith(endless, &fakeReads{}).FetchTransactions(context.Background(), "cus", testWindow()); !errors.Is(err, ErrHistoryTooLarge) {
		t.Fatalf("100 full pages = %v", err)
	}
	nullItem := func(_ context.Context, r EventsRequest) (EventsPage, error) {
		return EventsPage{Items: []any{nil}}, nil
	}
	if _, err := historyWith(nullItem, &fakeReads{}).FetchTransactions(context.Background(), "cus", testWindow()); !errors.Is(err, errTypeError) {
		t.Fatalf("a null event is malformed, got %v", err)
	}
}

func TestDecodeEventsPageReadsRawAndSDKPagination(t *testing.T) {
	page := decodeEventsPage(map[string]any{"items": []any{1.0}, "pagination": map[string]any{"total_count": 1.0, "max_page": 3.0}})
	if page.MaxPage == nil || *page.MaxPage != 3 || len(page.Items) != 1 {
		t.Fatalf("page = %+v", page)
	}
	if page := decodeEventsPage("garbage"); page.Items != nil || page.MaxPage != nil {
		t.Fatal("a malformed body reads as an empty last page")
	}
}

func TestPolarErrorHidesProviderDetails(t *testing.T) {
	err := polarError(context.Background(), "Polar order lookup", &billing.HTTPError{Status: 500, Body: "secret body"})
	if err.Error() != "Polar order lookup failed with HTTP 500" {
		t.Fatalf("error = %q", err)
	}
	if polarError(context.Background(), "x", errors.New("dial https://api.polar.sh/v1/orders/o?token")).Error() != "x failed" {
		t.Fatal("transport errors must not carry URLs")
	}
}

func TestNormalizeUsageEventBrandBannerDiscount(t *testing.T) {
	tx, ok := NormalizeUsageEvent(map[string]any{"id": "e", "name": "ai_usage", "source": "user", "timestamp": "2026-12-01T00:00:00Z",
		"metadata": map[string]any{"credits": 27.0, "discount": "brand_banner", "discount_bps": 1000.0, "credits_list": 30.0}})
	if !ok || tx.Discount == nil || *tx.Discount != "brand_banner" || *tx.ListCredits != 30 || tx.Credits != 27 {
		t.Fatalf("discounted %+v", tx)
	}
	for _, metadata := range []map[string]any{
		{"credits": 30.0},
		{"credits": 27.0, "discount": "brand_banner"},
		{"credits": 27.0, "discount": "brand_banner", "credits_list": 27.0},
		{"credits": 27.0, "discount": "brand_banner", "credits_list": "30"},
		{"credits": 27.0, "discount": "promo", "credits_list": 30.0},
	} {
		tx, ok = NormalizeUsageEvent(usageEvent("e", "2026-12-01T00:00:00Z", metadata).(map[string]any))
		if !ok || tx.Discount != nil || tx.ListCredits != nil {
			t.Fatalf("%v => %+v", metadata, tx)
		}
	}
}
