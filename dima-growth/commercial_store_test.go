package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func commercialSnapshot(t *testing.T, s *pgStore, ctx context.Context, now time.Time) *commercialReport {
	t.Helper()
	report, err := s.commercial(ctx, 30, now)
	if err != nil {
		t.Fatal(err)
	}
	assertCommercialPrivacy(t, report)
	return report
}

func storeCommercial(t *testing.T, s *pgStore, ctx context.Context, now time.Time, events ...string) {
	t.Helper()
	if res, err := s.ingestCommercial(ctx, mustCommercial(t, now, events...)); err != nil || res.Accepted != len(events) || res.Deduplicated != 0 {
		t.Fatalf("ingest: %+v %v", res, err)
	}
}

func TestStoreCommercialEmptyAndAtomic(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	r := commercialSnapshot(t, s, ctx, testNow)
	if r.FirstEventAt != nil || r.Events != 0 || len(r.Daily) != 31 || r.Daily[0].Date != "2026-11-13" ||
		r.Daily[30].Date != "2026-12-13" || len(r.Features) != 0 || len(r.Credits.ByPlan) != 0 ||
		r.Subscriptions.MRRUSD != nil || r.Subscriptions.ChurnRate != nil || r.Subscriptions.ConversionRate != nil ||
		r.Revenue.ObservedLTVUSD != nil || r.Credits.AvgDaysBetweenPurchases != nil ||
		r.Credits.PackConversionRate != nil || r.Costs.ContributionUSD != nil || r.Costs.Margin != nil {
		t.Fatalf("empty report %+v", r)
	}
	one := b.subscription('1', 'a', "premium", "", "monthly", -time.Hour, `,"amount_cents":100`)
	two := b.commercial('2', "pack_paid", "unknown", 0, `,"amount_cents":200`)
	changed := strings.Replace(one, `"amount_cents":100`, `"amount_cents":150`, 1)
	otherOwner := b.subscription('2', 'a', "pro", "active", "monthly", 0, "")
	conflict := func(events ...string) {
		t.Helper()
		var ce *conflictError
		result, err := s.ingestCommercial(ctx, mustCommercial(t, testNow, events...))
		if !errors.As(err, &ce) || result != (ingestResult{}) {
			t.Fatalf("expected atomic conflict: %+v %v", result, err)
		}
	}
	conflict(one, two, changed)
	conflict(one, otherOwner)
	if got := commercialSnapshot(t, s, ctx, testNow); got.Events != 0 {
		t.Fatal("in-batch conflicts left rows")
	}
	if res, err := s.ingestCommercial(ctx, mustCommercial(t, testNow, one, one)); err != nil || res.Accepted != 1 || res.Deduplicated != 1 {
		t.Fatalf("duplicate inside batch %+v %v", res, err)
	}
	conflict(two, changed)
	conflict(two, otherOwner)
	if res, err := s.ingestCommercial(ctx, mustCommercial(t, testNow, two, one)); err != nil || res.Accepted != 1 || res.Deduplicated != 1 {
		t.Fatalf("rebatched retry %+v %v", res, err)
	}
	if res, err := s.ingestCommercial(ctx, mustCommercial(t, testNow, one, two)); err != nil || res.Accepted != 0 || res.Deduplicated != 2 {
		t.Fatalf("full retry %+v %v", res, err)
	}
	if err := applySchema(ctx, s.pool.Load()); err != nil {
		t.Fatal(err)
	}
	r = commercialSnapshot(t, s, ctx, testNow)
	if r.Events != 2 || r.Revenue.TotalUSD != 3 || r.Daily[30].Payments != 2 || r.Costs.ContributionUSD != nil {
		t.Fatalf("after rollback, retries and schema reapply: %+v", r)
	}
	// The database independently rejects fields on the wrong variant.
	if _, err := s.pool.Load().Exec(ctx, `UPDATE growth_commercial_events SET kind='pack' WHERE type='pack_paid'`); err == nil {
		t.Error("pack order was allowed to masquerade as a grant")
	}
}

func TestStoreCommercialLifecycleAndActivity(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const d = 24 * time.Hour
	runtime := mustParse(t, testNow,
		b.signup('1', 0, -29*d), b.signup('1', 0, -27*d),
		b.signup('2', 0, -40*d), b.signup('2', 0, -5*d), b.signup('4', 0, -10*d),
		b.module("twitch", 'a', "authorized", "tts", '1', -31*d),
		b.module("twitch", 'a', "authorized", "ai", '1', -30*d),
		strings.TrimSuffix(b.module("twitch", 'a', "authorized", "tts", '1', -5*d), "}")+`,"count":4}`,
		b.module("twitch", 'b', "authorized", "tts", '2', -60*d),
		b.module("twitch", 'c', "authorized", "overlays", '3', -62*d),
		b.module("kick", 'd', "authorized", "ai", '3', -d),
		b.module("twitch", 'e', "authorized", "tts", '4', -3*d),
		b.module("twitch", 'e', "authorized", "ai", '4', -2*d),
		b.module("twitch", 'e', "authorized", "moderation", '4', -d),
		b.module("twitch", 'f', "authorized", "overlays", '5', 0),
		b.module("kick", 'f', "ecosystem", "tts", 0, 0))
	if _, err := s.ingest(ctx, runtime); err != nil {
		t.Fatal(err)
	}
	// Latest events first. Recurring price snapshots are independent of
	// actual cash receipts. The two contracts for creator 3 have distinct
	// recurring value, yet contribute only one payer to the churn cohort.
	events := []string{
		b.subscription('1', 'a', "premium", "canceling", "monthly", -10*d, fmt.Sprintf(`,"period_end":%q`, b.at(d))),
		b.subscription('1', 'a', "premium", "active", "monthly", -15*d, `,"amount_cents":1100`),
		b.subscription('1', 'a', "pro", "", "yearly", -19*d, `,"amount_cents":12000`),
		b.subscription('1', 'a', "pro", "active", "yearly", -20*d, `,"amount_cents":12000`),
		b.subscription('1', 'a', "premium", "", "monthly", -25*d, `,"amount_cents":1000`),
		b.subscription('1', 'a', "premium", "trialing", "monthly", -27*d, ""),
		b.subscription('1', 'a', "premium", "trialing", "monthly", -28*d, ""),
		b.subscription('2', 'b', "premium", "ended", "monthly", -14*d, ""),
		b.subscription('2', 'b', "premium", "ended", "monthly", -15*d, ""),
		b.subscription('2', 'b', "premium", "canceling", "monthly", -16*d, ""),
		b.subscription('2', 'b', "premium", "canceling", "monthly", -20*d, fmt.Sprintf(`,"period_end":%q`, b.at(-15*d))),
		b.subscription('2', 'b', "premium", "", "monthly", -40*d, `,"amount_cents":800`),
		b.subscription('3', 'c', "pro", "active", "yearly", -45*d, `,"amount_cents":24000`),
		b.subscription('3', 'd', "premium", "active", "monthly", -40*d, `,"amount_cents":800`),
		b.subscription('4', 'e', "pro", "trialing", "monthly", -7*d, ""),
		b.commercial('1', "pack_paid", "premium", -4*d, `,"amount_cents":1000,"credits":50000`),
		b.commercial('1', "pack_paid", "premium", -9*d, `,"amount_cents":500`),
		b.commercial('2', "pack_paid", "free", -7*d, `,"amount_cents":200`),
		b.commercial('1', "grant", "premium", -4*d, `,"kind":"pack","credits":50000`),
		b.commercial('1', "grant", "premium", -10*d, `,"kind":"plan","credits":10000`),
		b.commercial('1', "debit", "premium", -5*d, `,"credits":125000`),
		b.commercial('1', "usage", "premium", -5*d, `,"feature":"tts","credits":125000,"cost_nanos":250000000`),
		b.commercial('4', "usage", "free", -3*d, `,"feature":"tts","credits":25000,"cost_nanos":125000000`),
		b.commercial('4', "usage", "free", -2*d, `,"feature":"ai","credits":50000,"cost_nanos":500000000`),
		b.commercial('4', "usage", "free", -d, `,"feature":"moderation","credits":0,"cost_nanos":0`),
	}
	storeCommercial(t, s, ctx, testNow, events...)
	r := commercialSnapshot(t, s, ctx, testNow)
	if r.FirstEventAt == nil || !r.FirstEventAt.Equal(testNow.Add(-45*d)) || r.Events != int64(len(events)-3) {
		t.Fatalf("window coverage: %v %v", r.FirstEventAt, r.Events)
	}
	sub := r.Subscriptions
	if sub.Payments != 2 || sub.FirstPayments != 1 || sub.Renewals != 1 || sub.Upgrades != 1 || sub.Downgrades != 1 ||
		sub.TrialStarts != 2 || sub.TrialConversions != 1 || sub.Cancellations != 2 || sub.ActivePaid != 2 ||
		sub.Premium != 1 || sub.Pro != 1 || sub.StartingPaid != 2 || sub.Churned != 1 || sub.Signups != 2 || sub.ConvertedSignups != 1 {
		t.Errorf("subscriptions: %+v", sub)
	}
	checkCommercialValue(t, "MRR", sub.MRRUSD, 39)
	checkCommercialValue(t, "churn", sub.ChurnRate, .5)
	checkCommercialValue(t, "converted signups", sub.ConversionRate, .5)
	checkCommercialValue(t, "days to pay", sub.AvgDaysToPay, 4)
	v := r.Revenue
	if v.TotalUSD != 147 || v.SubscriptionUSD != 130 || v.PackUSD != 17 || v.PayingCreators != 2 || v.LifetimePayers != 2 || v.UnknownAmounts != 0 {
		t.Errorf("revenue: %+v", v)
	}
	checkCommercialValue(t, "observed LTV", v.ObservedLTVUSD, 77.5)
	c := r.Credits
	if c.Granted != 60000 || c.Consumed != 200000 || c.Debited != 125000 || c.Purchased != 50000 ||
		c.PackOrders != 3 || c.PackBuyers != 2 || c.RepeatBuyers != 1 || c.EligibleCreators != 2 || c.ConvertedCreators != 1 ||
		len(c.ByPlan) != 2 || c.ByPlan[0] != (commercialPlan{Plan: "free", Creators: 1, Consumed: 75000, AvgCredits: 75000}) ||
		c.ByPlan[1] != (commercialPlan{Plan: "premium", Creators: 1, Consumed: 125000, AvgCredits: 125000}) {
		t.Errorf("credit economy: %+v", c)
	}
	checkCommercialValue(t, "average pack gap", c.AvgDaysBetweenPurchases, 5)
	checkCommercialValue(t, "pack conversion", c.PackConversionRate, .5)
	k := r.Costs
	if k.KnownUSD != .875 || k.Measured != 4 || k.Missing != 0 {
		t.Errorf("cost coverage: %+v", k)
	}
	checkCommercialValue(t, "cash contribution", k.ContributionUSD, 146.125)
	checkCommercialValue(t, "cash margin", k.Margin, 146.125/147)
	if r.Segments != (commercialSegments{NewExploring: 1, ActiveFree: 1, EngagedFree: 1, Paying: 2, FrequentBuyers: 1, AtRisk: 1, Returning: 1}) {
		t.Errorf("segments: %+v", r.Segments)
	}
	features := map[string]commercialFeature{}
	for _, f := range r.Features {
		features[f.Feature] = f
	}
	tts, ai, overlays := features["tts"], features["ai"], features["overlays"]
	if len(features) != 4 || tts.Creators != 2 || tts.Uses != 5 || tts.Credits != 150000 || tts.PaidCreators != 1 ||
		tts.CreditValueUSD != 1.5 || tts.PreviousCreators != 2 || tts.RetainedCreators != 1 ||
		ai.Uses != 3 || ai.Creators != 3 || ai.PaidCreators != 2 || ai.RetentionRate != nil ||
		overlays.Uses != 1 || overlays.CostUSD != nil || overlays.ContributionUSD != nil {
		t.Errorf("feature overlap: %+v", r.Features)
	}
	checkCommercialValue(t, "tts retention", tts.RetentionRate, .5)
	checkCommercialValue(t, "tts measured cost", tts.CostUSD, .375)
	checkCommercialValue(t, "tts nominal contribution", tts.ContributionUSD, 1.125)
	checkCommercialValue(t, "tts nominal margin", tts.Margin, .75)
	checkCommercialValue(t, "measured zero", features["moderation"].CostUSD, 0)
	var total commercialDay
	for _, day := range r.Daily {
		total.Payments += day.Payments
		total.SubscriptionUSD += day.SubscriptionUSD
		total.PackUSD += day.PackUSD
		total.Credits += day.Credits
		total.CostUSD += day.CostUSD
	}
	if total != (commercialDay{Payments: 5, SubscriptionUSD: 130, PackUSD: 17, Credits: 200000, CostUSD: .875}) {
		t.Errorf("daily reconciliation: %+v", total)
	}
	// Automatic expiry of the canceled-at-end subscription needs no
	// additional webhook. No more than one subscription per tier/creator.
	later := commercialSnapshot(t, s, ctx, testNow.Add(d))
	if later.Subscriptions.ActivePaid != 1 || later.Subscriptions.Pro != 1 || later.Subscriptions.Premium != 0 {
		t.Errorf("canceled at end: %+v", later.Subscriptions)
	}
	checkCommercialValue(t, "expired MRR", later.Subscriptions.MRRUSD, 28)
}

func TestStoreCommercialUnknownAndBoundaries(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const d = 24 * time.Hour
	storeCommercial(t, s, ctx, testNow,
		b.subscription('1', 'a', "premium", "active", "monthly", -40*d, fmt.Sprintf(`,"amount_cents":900,"period_end":%q`, b.at(-30*d))),
		b.subscription('2', 'b', "premium", "", "monthly", -40*d, `,"amount_cents":1000`),
		b.subscription('2', 'b', "premium", "past_due", "monthly", -30*d, ""),
		b.subscription('3', 'c', "premium", "", "monthly", -15*d, `,"amount_cents":1500`),
		b.subscription('3', 'c', "premium", "ended", "monthly", -15*d, ""),
		b.subscription('4', 'd', "pro", "active", "yearly", -4*d, ""),
		b.subscription('5', 'e', "pro", "", "monthly", -4*d, `,"amount_cents":100`),
		b.subscription('5', 'e', "pro", "trialing", "monthly", -3*d, ""),
		b.commercial('1', "pack_paid", "unknown", -30*d, ""),
		b.commercial('1', "usage", "unknown", 0, `,"feature":"other","credits":1`),
		b.commercial('1', "usage", "unknown", -d, `,"feature":"other","credits":1,"cost_nanos":1`),
		b.commercial('2', "usage", "free", 0, `,"feature":"clips","credits":0`),
		b.commercial('6', "pack_paid", "premium", time.Minute, `,"amount_cents":9999`))
	if _, err := s.ingest(ctx, mustParse(t, testNow, b.signup('3', 0, -d))); err != nil {
		t.Fatal(err)
	}
	out := commercialSnapshot(t, s, ctx, testNow)
	x := out.Subscriptions
	if x.StartingPaid != 2 || x.Churned != 2 || x.MRRUSD != nil || x.ActivePaid != 1 || x.Pro != 1 ||
		x.TrialStarts != 1 || x.TrialConversions != 0 || x.ConvertedSignups != 0 || x.AvgDaysToPay != nil {
		t.Errorf("boundary, inactive, or unpriced subscriptions: %+v", x)
	}
	checkCommercialValue(t, "zero conversions", x.ConversionRate, 0)
	if out.Revenue.TotalUSD != 16 || out.Revenue.UnknownAmounts != 1 || out.Revenue.ObservedLTVUSD != nil ||
		out.Revenue.PayingCreators != 3 || out.Daily[0].Payments != 1 || out.Daily[30].Payments != 0 ||
		out.Credits.EligibleCreators != 1 || out.Credits.ConvertedCreators != 1 || out.Credits.Purchased != 0 ||
		out.Costs.Measured != 1 || out.Costs.Missing != 2 || out.Costs.KnownUSD != 1e-9 ||
		out.Costs.ContributionUSD != nil || out.Costs.Margin != nil {
		t.Errorf("incomplete or future observations: %+v", out)
	}
	if len(out.Features) != 2 || out.Features[0].Feature != "clips" || out.Features[0].CostUSD != nil || out.Features[1].Credits != 2 {
		t.Fatalf("cost-only features: %+v", out.Features)
	}
	for _, f := range out.Features {
		if f.ContributionUSD != nil || f.Margin != nil || f.MissingCosts != 1 || f.Uses != 0 {
			t.Errorf("unknown cost treated as profit or use: %+v", f)
		}
	}
}

func TestStoreCommercialPrivacyAndRollback(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	now := time.Now().UTC().Truncate(time.Microsecond)
	b := evb{now: now}
	const h = time.Hour
	_, err := setPreferences(ctx, pool, ref('1'), preferences{Analytics: true, Wrapped: true, Same: true})
	if err != nil {
		t.Fatal(err)
	}
	paid := b.subscription('1', 'a', "pro", "", "monthly", -h, `,"amount_cents":2500`)
	pack := b.commercial('1', "pack_paid", "pro", -h, `,"amount_cents":1000`)
	survivor := b.commercial('2', "debit", "free", -h, `,"credits":9`)
	storeCommercial(t, s, ctx, now, paid, pack, survivor)
	if _, err := s.ingest(ctx, mustParse(t, now, b.signup('1', 0, -2*h), b.module("twitch", 'a', "authorized", "tts", '1', -h))); err != nil {
		t.Fatal(err)
	}
	var leaked int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM growth_signals)+(SELECT count(*) FROM growth_product_events)`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("commercial data leaked to product collection: %d %v", leaked, err)
	}
	if _, err := setPreferences(ctx, pool, ref('1'), preferences{Version: 1}); err != nil {
		t.Fatal(err)
	}
	checkHidden := func() {
		t.Helper()
		out := commercialSnapshot(t, s, ctx, now)
		if out.Events != 1 || out.Credits.Debited != 9 || out.Revenue.LifetimePayers != 0 ||
			out.Subscriptions.Signups != 0 || out.Subscriptions.ActivePaid != 0 ||
			len(out.Features) != 0 || out.Segments != (commercialSegments{}) {
			t.Fatalf("privacy exclusion incomplete: %+v", out)
		}
		pending := b.commercial('3', "grant", "free", 0, `,"kind":"other","credits":1`)
		var ce *conflictError
		if res, err := s.ingestCommercial(ctx, mustCommercial(t, now, pending, paid)); !errors.As(err, &ce) || res != (ingestResult{}) {
			t.Fatalf("expected blocked atomic batch, got %+v %v", res, err)
		}
	}
	checkHidden()
	if _, err := setPreferences(ctx, pool, ref('1'), preferences{Version: 2, Analytics: true}); err != nil {
		t.Fatal(err)
	}
	out := commercialSnapshot(t, s, ctx, now)
	if out.Events != 3 || out.Revenue.TotalUSD != 35 || out.Subscriptions.ConvertedSignups != 1 || len(out.Features) != 1 || out.Features[0].PaidCreators != 1 {
		t.Fatalf("opt back in failed: %+v", out)
	}
	if err := s.erase(ctx, ref('1')); err != nil {
		t.Fatal(err)
	}
	checkHidden()
	// Replay an erasure as the old service would. Its only knowledge of
	// commercial data is the pre-existing digest tombstone insertion.
	if _, err := pool.Exec(ctx, `INSERT INTO growth_erased(digest) VALUES (sha256(convert_to('creator:'||$1,'UTF8')))`, ref('2')); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_commercial_events`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("erasure left commercial rows: %d %v", leaked, err)
	}
	var ce *conflictError
	if _, err := s.ingestCommercial(ctx, mustCommercial(t, now, survivor)); !errors.As(err, &ce) {
		t.Fatalf("old-binary erasure did not veto retry: %v", err)
	}
}

func TestStoreCommercialRetention(t *testing.T) {
	s, ctx := testStore(t)
	const day = 24 * time.Hour
	b := evb{now: testNow.Add(-day)}
	cut := historyStart(testNow)
	storeCommercial(t, s, ctx, b.now,
		b.subscription('1', 'a', "premium", "", "monthly", cut.Sub(b.now)-time.Microsecond, `,"amount_cents":500`),
		b.commercial('2', "pack_paid", "unknown", cut.Sub(b.now), `,"amount_cents":100`))
	before := commercialSnapshot(t, s, ctx, testNow)
	if before.FirstEventAt == nil || !before.FirstEventAt.Equal(cut) || before.Revenue.LifetimePayers != 1 ||
		before.Events != 0 || before.Subscriptions.ActivePaid != 0 || before.Subscriptions.MRRUSD != nil {
		t.Fatalf("pending cleanup leaked history: %+v", before)
	}
	checkCommercialValue(t, "retained LTV", before.Revenue.ObservedLTVUSD, 1)
	if n, err := s.cleanup(ctx, testNow); err != nil || n != 1 {
		t.Fatalf("retention deleted %d: %v", n, err)
	}
	if n, err := s.cleanup(ctx, testNow); err != nil || n != 0 {
		t.Fatalf("repeat cleanup deleted %d: %v", n, err)
	}
	if n, err := s.cleanup(ctx, testNow.Add(day)); err != nil || n != 1 {
		t.Fatalf("next UTC date deleted %d: %v", n, err)
	}
	if out := commercialSnapshot(t, s, ctx, testNow.Add(day)); out.FirstEventAt != nil || out.Revenue.ObservedLTVUSD != nil {
		t.Fatal("last retained order did not expire")
	}
}

func TestStoreCommercialConcurrentRetriesAndErase(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	batch := mustCommercial(t, testNow, b.subscription('1', 'a', "premium", "", "monthly", 0, `,"amount_cents":100`))
	type receipt struct {
		res ingestResult
		err error
	}
	done := make(chan receipt, 2)
	send := func() {
		r, err := s.ingestCommercial(ctx, batch)
		done <- receipt{r, err}
	}
	go send()
	go send()
	first, second := <-done, <-done
	if first.err != nil || second.err != nil || first.res.Accepted+second.res.Accepted != 1 ||
		first.res.Deduplicated+second.res.Deduplicated != 1 {
		t.Fatalf("parallel retries: %+v %+v", first, second)
	}
	go send()
	eraseErr := s.erase(ctx, ref('1'))
	last := <-done
	var ce *conflictError
	if eraseErr != nil || (last.err != nil && !errors.As(last.err, &ce)) || commercialSnapshot(t, s, ctx, testNow).Events != 0 {
		t.Fatalf("erasure race: %+v %v", last, eraseErr)
	}
}

func TestStoreCommercialFreeModuleActivity(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	// Unknown or trial/paid plans do not default to free. No paid receipt
	// should be needed to classify a free creator with three non-credit uses.
	var batch []string
	for _, module := range []string{"commands", "timers", "overlays"} {
		batch = append(batch, strings.TrimSuffix(b.module("twitch", 'a', "authorized", module, '1', -time.Hour), "}")+`,"plan_at_use":"free"}`)
	}
	batch = append(batch, b.module("kick", 'b', "ecosystem", "timers", '2', 0))
	if _, err := s.ingest(ctx, mustParse(t, testNow, batch...)); err != nil {
		t.Fatal(err)
	}
	report := commercialSnapshot(t, s, ctx, testNow)
	if report.Segments.ActiveFree != 1 || report.Segments.EngagedFree != 1 || report.Events != 0 {
		t.Fatal("free activity requires a confirmed plan, not a financial event")
	}
	changed := strings.Replace(batch[0], `"free"`, `"pro"`, 1)
	if _, err := s.ingest(ctx, mustParse(t, testNow, changed)); err == nil {
		t.Fatal("reused ID with different plan")
	}
}

func TestStoreCommercialScale(t *testing.T) {
	s, ctx := testStore(t)
	now := time.Now().UTC()
	at := now.Add(-time.Hour).Format(time.RFC3339)
	for i := 0; i < 100; i++ {
		items := make([]string, 100)
		for j := range items {
			n := i*100 + j + 1
			creator := n%1000 + 1
			fields := `"type":"usage","credits":15,"feature":"tts","cost_nanos":120000`
			if i < 10 {
				fields = fmt.Sprintf(`"type":"subscription_paid","subscription_ref":"%064x","amount_cents":12000,"cadence":"yearly"`, creator)
			}
			items[j] = fmt.Sprintf(`{"event_id":"%032x","creator_ref":"%064x","occurred_at":"%s","plan":"pro",%s}`, n, creator, at, fields)
		}
		storeCommercial(t, s, ctx, now, items...)
	}
	if _, err := s.pool.Load().Exec(ctx, "ANALYZE growth_commercial_events"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	report := commercialSnapshot(t, s, ctx, now)
	t.Logf("1000 simulated subscribers, 9000 measured uses: commercial report %v", time.Since(start))
	if report.Subscriptions.ActivePaid != 1000 || report.Credits.Consumed != 135000 || report.Revenue.TotalUSD != 120000 || report.Costs.Measured != 9000 {
		t.Fatal("incorrect scale totals")
	}
	checkCommercialValue(t, "MRR", report.Subscriptions.MRRUSD, 10000)
}
