package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func (b *evb) commercial(creator byte, typ, plan string, d time.Duration, extra string) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"creator_ref":%q,"type":%q,"plan":%q%s}`,
		b.id(), b.at(d), ref(creator), typ, plan, extra)
}

func (b *evb) subscription(creator, sub byte, plan, status, cadence string, d time.Duration, extra string) string {
	typ := "subscription_paid"
	if status != "" {
		typ = "subscription_state"
		extra += fmt.Sprintf(`,"status":%q`, status)
	}
	return b.commercial(creator, typ, plan, d, fmt.Sprintf(`,"subscription_ref":%q,"cadence":%q%s`, ref(sub), cadence, extra))
}

func mustCommercial(t *testing.T, now time.Time, events ...string) []commercialEvent {
	t.Helper()
	ev, err := parseCommercialEvents(body(events...), now)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestCommercialValidation(t *testing.T) {
	b := evb{now: testNow}
	order := b.subscription('1', 'a', "pro", "", "yearly", 0, `,"amount_cents":1000000000,"period_end":"2027-12-13T12:00:00Z"`)
	usage := b.commercial('1', "usage", "unknown", 0, `,"feature":"tts","credits":0,"cost_nanos":0`)
	events := mustCommercial(t, testNow, order, usage,
		b.commercial('2', "usage", "free", 0, `,"feature":"moderation","credits":1000000000000,"cost_nanos":100000000000000`),
		b.commercial('2', "usage", "premium", 0, `,"feature":"other","credits":1`),
		b.commercial('3', "grant", "free", 0, `,"kind":"plan","credits":1`),
		b.commercial('4', "debit", "free", 0, `,"credits":1`),
		b.commercial('5', "pack_paid", "unknown", 0, ""),
		b.commercial('5', "pack_paid", "pro", 0, `,"amount_cents":1,"credits":1`),
		b.subscription('5', 'b', "premium", "trialing", "monthly", 0, ""))
	if len(events) != 9 || *events[0].AmountCents != 1e9 || !events[0].PeriodEnd.Equal(testNow.AddDate(1, 0, 0)) ||
		*events[1].Credits != 0 || *events[1].CostNanos != 0 || *events[2].CostNanos != 1e14 ||
		events[3].CostNanos != nil || events[6].AmountCents != nil || events[6].Credits != nil {
		t.Fatal("commercial quantity or timestamp lost")
	}
	equivalent := strings.ReplaceAll(order, "12:00:00Z", "06:00:00.000000999-06:00")
	unknown := strings.Replace(usage, `,"cost_nanos":0`, "", 1)
	normalized := mustCommercial(t, testNow, equivalent, unknown)
	if normalized[0].fingerprint != events[0].fingerprint || normalized[1].fingerprint == events[1].fingerprint {
		t.Fatal("time normalization or absent vs measured-zero fingerprint")
	}

	invalidEvents := []string{
		visitJSON(7, ""), strings.Replace(order, eid(1), strings.Repeat("A", 32), 1),
		strings.Replace(order, ref('1'), "alice", 1), strings.Replace(order, ref('a'), "bad", 1),
		strings.Replace(order, `"pro"`, `"free"`, 1), strings.Replace(order, `"yearly"`, `"weekly"`, 1),
		strings.Replace(order, "2027-12-13", "2027-02-29", 1), strings.Replace(order, "2027-12-13T12:00:00Z", "2027-12-13T12:00:00+00:60", 1),
		strings.Replace(order, "2026-12-13T12:00:00Z", "2026-12-12T12:00:00-24:00", 1),
		strings.Replace(order, `"subscription_paid"`, `"subscription_state"`, 1),
		strings.Replace(order, `"amount_cents":1000000000`, `"status":"ended"`, 1),
		b.subscription('1', 'a', "premium", "canceled", "monthly", 0, ""),
		b.commercial('1', "subscription_paid", "pro", 0, ""),
		b.commercial('1', "usage", "free", 0, `,"credits":1`),
		b.commercial('1', "usage", "free", 0, `,"feature":"ai"`),
		b.commercial('1', "usage", "free", 0, `,"feature":"commands","credits":1`),
		b.commercial('1', "usage", "free", 0, `,"feature":"clips","credits":1,"cost_nanos":100000000000001`),
		b.commercial('1', "usage", "free", 0, `,"feature":"ai","credits":0,"cost_nanos":null`),
		b.commercial('1', "usage", "free", 0, `,"feature":"ai","credits":1,"amount_cents":1`),
		b.commercial('1', "grant", "free", 0, `,"credits":1`),
		b.commercial('1', "grant", "free", 0, `,"credits":1,"kind":"fake"`),
		b.commercial('1', "grant", "free", 0, `,"credits":0,"kind":"pack"`),
		b.commercial('1', "debit", "free", 0, `,"kind":"plan","credits":2`),
		b.commercial('1', "debit", "free", 0, `,"credits":1,"credits":2`),
		b.commercial('1', "debit", "free", 0, `,"Credits":2`),
		b.commercial('1', "debit", "free", 0, ""),
		b.commercial('1', "pack_paid", "pro", 0, `,"credits":0`),
		b.commercial('1', "pack_paid", "pro", 0, `,"amount_cents":1000000001`),
		b.commercial('1', "pack_paid", "unknown", 0, `,"amount_cents":0`),
		b.commercial('1', "pack_paid", "unknown", 0, `,"amount_cents":"1"`),
		b.commercial('1', "pack_paid", "unknown", 0, `,"status":"active"`),
		b.commercial('1', "pack_paid", "unknown", 0, `,"email":"sensitive"`),
		b.commercial('1', "other", "pro", 0, ""), b.commercial('1', "pack_paid", "Free", 0, ""),
		b.commercial('1', "pack_paid", "free", maxFutureSkew+time.Microsecond, ""),
		b.commercial('1', "pack_paid", "free", historyStart(testNow).Sub(testNow)-time.Second, ""),
		strings.Replace(usage, `"tts"`, `"\udbdd"`, 1),
	}
	for _, value := range []string{"-1", "-0", "0", "0.1", "1.0", "1e2", "true", "null", "[]", "{}", `"1"`, "1000000000001", "18446744073709551616"} {
		invalidEvents = append(invalidEvents, b.commercial('1', "debit", "free", 0, `,"credits":`+value))
	}
	for i, raw := range invalidEvents {
		events, err := parseCommercialEvents(body(order, raw), testNow)
		if err == nil || events != nil || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), ref('1')) {
			t.Errorf("invalid event %d accepted or disclosed: %v", i, err)
		}
	}
	many := make([]string, maxEvents+1)
	for i := range many {
		many[i] = usage
	}
	if len(mustCommercial(t, testNow, many[:maxEvents]...)) != maxEvents {
		t.Error("full batch rejected")
	}
	for _, raw := range [][]byte{body(), body(many...), append(body(usage), 'x'), []byte(`{"events":[],"events":[]}`),
		[]byte(strings.Replace(string(body(usage)), "tts", "\xff", 1))} {
		if _, err := parseCommercialEvents(raw, testNow); err == nil {
			t.Error("malformed batch accepted")
		}
	}
}

func (f *fakeStore) ingestCommercial(_ context.Context, events []commercialEvent) (ingestResult, error) {
	return ingestResult{Accepted: len(events)}, f.ingestErr
}

func (f *fakeStore) commercial(_ context.Context, days int, _ time.Time) (*commercialReport, error) {
	f.days = days
	return &commercialReport{Window: commercialWindow{Days: days}}, f.readyErr
}

func TestCommercialEndpoints(t *testing.T) {
	store := &fakeStore{}
	cfg := config{ReadKey: testReadKey, IngestKey: testIngestKey, ProductKey: ref('a'), BusinessKey: ref('b'), SignalsKey: ref('c')}
	s := newServer(cfg, store)
	s.now = func() time.Time { return testNow }
	h := s.routes()
	const post = "/v1/commercial/events"
	const get = "/v1/commercial"
	const jsonType = "application/json"
	read, write := "Bearer "+testReadKey, "Bearer "+cfg.BusinessKey
	b := evb{now: testNow}
	data := body(b.commercial('1', "debit", "free", 0, `,"credits":1`))
	for _, key := range []string{"", read, "Bearer " + testIngestKey, "Bearer " + cfg.ProductKey, "Bearer " + cfg.SignalsKey} {
		if w := do(h, "POST", post, key, jsonType, data); w.Code != 401 {
			t.Errorf("bad write credentials got %d", w.Code)
		}
	}
	for _, key := range []string{"", write, "Bearer " + testIngestKey, "Bearer " + cfg.ProductKey, "Bearer " + cfg.SignalsKey} {
		if w := do(h, "GET", get, key, "", nil); w.Code != 401 {
			t.Errorf("bad read credentials got %d", w.Code)
		}
	}
	_, disabled := newTestServer(store)
	if w := do(disabled, "POST", post, write, jsonType, data); w.Code != 503 {
		t.Errorf("disabled business route got %d", w.Code)
	}
	for _, tc := range []struct {
		path, key, content string
		data               []byte
		want               int
	}{
		{post, write, jsonType, data, 200}, {post, write, "text/plain", data, 415},
		{post, write, jsonType + "; charset=latin1", data, 415},
		{post, write, jsonType, make([]byte, maxBodyBytes+1), 413},
		{post, write, jsonType, body(visitJSON(1, "")), 400},
		{post + "?days=30", write, jsonType, data, 400},
		{"/v1/business-events", write, jsonType, data, 400},
		{"/v1/events", "Bearer " + testIngestKey, jsonType, data, 400},
	} {
		w := do(h, "POST", tc.path, tc.key, tc.content, tc.data)
		if w.Code != tc.want || (tc.want == 200 && strings.TrimSpace(w.Body.String()) != `{"accepted":1,"deduplicated":0}`) {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body)
		}
	}
	store.ingestErr = &conflictError{Index: -1, Reason: "identity unavailable"}
	if w := do(h, "POST", post, write, jsonType, data); w.Code != 409 {
		t.Errorf("conflict got %d", w.Code)
	}
	for query, want := range map[string]int{"": 30, "?days=7": 7, "?days=30": 30, "?days=90": 90, "?days=365": 365} {
		w := do(h, "GET", get+query, read, "", nil)
		if w.Code != 200 || store.days != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("days %q: %d %s", query, w.Code, w.Body)
		}
	}
	for _, q := range []string{"days=8", "days=030", "days=30&days=30", "days=30&x=1", "days=30&%", "creator_ref=bad", "days="} {
		if w := do(h, "GET", get+"?"+q, read, "", nil); w.Code != 400 {
			t.Errorf("query %q got %d", q, w.Code)
		}
	}
	if w := do(h, "GET", get, read, jsonType, data); w.Code != 400 {
		t.Errorf("unexpected body got %d", w.Code)
	}
	for _, header := range []string{"X-Creator-Ref", "X-Event-ID"} {
		r := httptest.NewRequest("GET", get, nil)
		r.Header.Set("Authorization", read)
		r.Header.Set(header, ref('a'))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Errorf("header %s got %d", header, w.Code)
		}
	}
	store.readyErr = errors.New("private sql error")
	if w := do(h, "GET", get, read, "", nil); w.Code != 503 || strings.Contains(w.Body.String(), "private sql") {
		t.Errorf("query failure %d %s", w.Code, w.Body)
	}
}

func checkCommercialValue(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s is null, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-10 {
		t.Errorf("%s = %v, want %v", name, *got, want)
	}
}

func TestCommercialContribution(t *testing.T) {
	cost := .000000001
	r := commercialReport{
		Revenue: commercialRevenue{TotalUSD: 1},
		Costs:   commercialCosts{KnownUSD: 1.5, Measured: 1},
		Features: []commercialFeature{
			{CostUSD: &cost},
			{CostUSD: &cost, MissingCosts: 1, CreditValueUSD: 1},
			{CreditValueUSD: 2},
		},
	}
	r.finish()
	checkCommercialValue(t, "loss", r.Costs.ContributionUSD, -.5)
	checkCommercialValue(t, "negative margin", r.Costs.Margin, -.5)
	checkCommercialValue(t, "zero nominal credit value", r.Features[0].ContributionUSD, -cost)
	if r.Features[0].Margin != nil || r.Features[1].ContributionUSD != nil || r.Features[1].Margin != nil ||
		r.Features[2].ContributionUSD != nil || r.Subscriptions.ConversionRate != nil {
		t.Fatal("unknown cost or missing denominator interpreted as a known margin")
	}
	for _, out := range []commercialReport{
		{Revenue: commercialRevenue{UnknownAmounts: 1}, Costs: commercialCosts{Measured: 1}},
		{Revenue: commercialRevenue{TotalUSD: 12}, Costs: commercialCosts{Measured: 1, Missing: 1}},
		{Revenue: commercialRevenue{TotalUSD: 12}},
	} {
		out.finish()
		if out.Costs.ContributionUSD != nil || out.Costs.Margin != nil {
			t.Fatal("partial cash contribution reported")
		}
	}
}

func assertCommercialPrivacy(t *testing.T, out *commercialReport) {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"creator_ref", "event_id", "subscription_ref", "fingerprint", ref('1'), ref('a'), eid(1),
		`"features":null`, `"daily":null`, `"by_plan":null`} {
		if strings.Contains(string(raw), needle) {
			t.Errorf("unexpected JSON token %s", needle)
		}
	}
}
