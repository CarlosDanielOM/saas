package usage

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/usage/usagetest"
)

var syncNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func job(reason, tier, coverage string) BackfillJob {
	return BackfillJob{ID: "j", ChannelID: "1", CustomerID: "c", PlanTier: tier, CoverageStart: coverage, RequestedAt: ISO(syncNow), Reason: reason, DedupeKey: "d"}
}

func TestPlanBackfill(t *testing.T) {
	cfg := BackfillConfig{OverlapDays: 2, FreshnessMS: float64(dayMS)}
	// No state: fetch the whole retention-bounded coverage.
	plan, err := PlanBackfill(job(ReasonDailySweep, TierFree, "2026-01-01T00:00:00.000Z"), nil, cfg, syncNow)
	if err != nil || plan.Fresh || !plan.FetchStart.Equal(syncNow.AddDate(0, 0, -30)) || plan.Window.From != "2026-11-17" || plan.Window.To != "2026-12-17" {
		t.Fatalf("first sync = %+v %v", plan, err)
	}
	fresh := &LedgerState{CoverageStart: syncNow.AddDate(0, 0, -30), BackfilledAt: syncNow.Add(-2 * time.Hour), ReportVersion: ReportVersion}
	plan, _ = PlanBackfill(job(ReasonDailySweep, TierFree, ISO(syncNow.AddDate(0, 0, -29))), fresh, cfg, syncNow)
	if !plan.Fresh {
		t.Fatal("a sweep inside the freshness window skips")
	}
	plan, _ = PlanBackfill(job(ReasonAPIRequest, TierFree, ISO(syncNow.AddDate(0, 0, -29))), fresh, cfg, syncNow)
	if plan.Fresh || !plan.FetchStart.Equal(syncNow.Add(-2*time.Hour).AddDate(0, 0, -2)) {
		t.Fatalf("API requests use a 60 s freshness and refetch the two-day overlap: %+v", plan)
	}
	stale := &LedgerState{CoverageStart: syncNow.AddDate(0, 0, -30), BackfilledAt: syncNow.AddDate(0, 0, -5), ReportVersion: ReportVersion}
	plan, _ = PlanBackfill(job(ReasonDailySweep, TierFree, ISO(syncNow.AddDate(0, 0, -29))), stale, cfg, syncNow)
	if !plan.FetchStart.Equal(syncNow.AddDate(0, 0, -7)) {
		t.Fatalf("incremental fetch starts two days before the last sync: %v", plan.FetchStart)
	}
	old := &LedgerState{CoverageStart: syncNow.AddDate(0, 0, -10), BackfilledAt: syncNow.Add(-time.Hour), ReportVersion: 2}
	plan, _ = PlanBackfill(job(ReasonDailySweep, TierPro, ISO(syncNow.AddDate(0, 0, -89))), old, cfg, syncNow)
	if plan.Fresh || !plan.FetchStart.Equal(syncNow.AddDate(0, 0, -89)) || !plan.CoverageStart.Equal(plan.FetchStart) {
		t.Fatalf("an older report version needs the full requested coverage: %+v", plan)
	}
	if _, err := PlanBackfill(job(ReasonDailySweep, TierFree, ISO(syncNow)), stale, BackfillConfig{OverlapDays: math.NaN(), FreshnessMS: 1}, syncNow); !errors.Is(err, errInvalidTime) {
		t.Fatalf("NaN overlap is an invalid date, as in JavaScript: %v", err)
	}
}

type fakeLedger struct {
	state    *LedgerState
	stateErr error
	writes   []BackfillInput
}

func (f *fakeLedger) State(context.Context, string, string) (*LedgerState, error) {
	return f.state, f.stateErr
}
func (f *fakeLedger) Backfill(_ context.Context, in BackfillInput) error {
	f.writes = append(f.writes, in)
	return nil
}

type fakeHistory struct {
	transactions []Transaction
	err          error
	windows      []Window
}

func (f *fakeHistory) FetchTransactions(_ context.Context, _ string, w Window) ([]Transaction, error) {
	f.windows = append(f.windows, w)
	return f.transactions, f.err
}

func TestSyncBackfillJob(t *testing.T) {
	cache := usagetest.NewCache()
	ledger := &fakeLedger{}
	history := &fakeHistory{err: errors.New("Polar event list failed with HTTP 503")}
	cfg := BackfillConfig{OverlapDays: 2, FreshnessMS: float64(dayMS)}
	if _, err := SyncBackfillJob(context.Background(), job(ReasonDailySweep, TierFree, ISO(syncNow)), ledger, history, cache, cfg, syncNow); err == nil {
		t.Fatal("a provider failure fails the job")
	}
	if len(ledger.writes) != 0 || cache.KV[GenerationKey("1")] != "" {
		t.Fatal("nothing is written after a provider failure")
	}
	history.err = nil
	history.transactions = []Transaction{{ID: "a", OccurredAt: ISO(syncNow), Credits: 3}}
	result, err := SyncBackfillJob(context.Background(), job(ReasonDailySweep, "enterprise", ISO(syncNow)), ledger, history, cache, cfg, syncNow)
	if err != nil || result.Status != "synced" || result.TransactionCount != 1 || *result.FetchedFrom != ISO(syncNow) {
		t.Fatalf("sync = %+v %v", result, err)
	}
	if len(ledger.writes) != 1 || !ledger.writes[0].RebuildStart.Equal(syncNow) || cache.KV[GenerationKey("1")] != "1" {
		t.Fatalf("writes = %+v generation = %q", ledger.writes, cache.KV[GenerationKey("1")])
	}
	ledger.state = &LedgerState{CoverageStart: syncNow.AddDate(0, 0, -30), BackfilledAt: syncNow, ReportVersion: ReportVersion}
	result, _ = SyncBackfillJob(context.Background(), job(ReasonDailySweep, TierFree, ISO(syncNow)), ledger, history, cache, cfg, syncNow)
	if result.Status != "fresh" || result.FetchedFrom != nil || len(history.windows) != 2 {
		t.Fatalf("fresh = %+v", result)
	}
	ledger.stateErr = errors.New("mongo down")
	if _, err := SyncBackfillJob(context.Background(), job(ReasonDailySweep, TierFree, ISO(syncNow)), ledger, history, cache, cfg, syncNow); err == nil {
		t.Fatal("storage errors surface")
	}
}

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time                             { return c.t }
func (c fixedClock) Sleep(context.Context, time.Duration) error { return nil }
func (c fixedClock) After(time.Duration) <-chan time.Time       { return nil }

func TestEnqueueBackfillDeduplicates(t *testing.T) {
	cache := usagetest.NewCache()
	vars := core.MapVars{}
	queued, first, err := EnqueueBackfill(context.Background(), cache, vars, fixedClock{syncNow}, EnqueueInput{ChannelID: " 1 ", CustomerID: "cus", PlanTier: "pro", Reason: ReasonStartupSweep})
	if err != nil || !queued {
		t.Fatalf("enqueue = %v %v", queued, err)
	}
	if first.DedupeKey != "cron:ai-usage-backfills:dedupe:v3:1:cus" || first.CoverageStart != "2026-09-19T00:00:00.000Z" || cache.TTL[first.DedupeKey] != "172800" {
		t.Fatalf("job = %+v ttl %q", first, cache.TTL[first.DedupeKey])
	}
	raw := cache.List(BackfillQueueKey)[0]
	if !strings.HasPrefix(raw, `{"id":"`+first.ID+`","channelID":"1","customerId":"cus","planTier":"pro","coverageStart":"2026-09-19T00:00:00.000Z",`) ||
		!strings.HasSuffix(raw, `"reason":"startup_sweep","attempts":0,"dedupeKey":"cron:ai-usage-backfills:dedupe:v3:1:cus"}`) {
		t.Fatalf("queued JSON = %s", raw)
	}
	parsed, ok := ParseBackfillJob(raw)
	if !ok || parsed != first {
		t.Fatalf("parse = %+v", parsed)
	}
	queued, _, _ = EnqueueBackfill(context.Background(), cache, vars, fixedClock{syncNow}, EnqueueInput{ChannelID: "1", CustomerID: "cus"})
	if queued || len(cache.List(BackfillQueueKey)) != 1 {
		t.Fatal("a pending job deduplicates the next one")
	}
	if _, _, err := EnqueueBackfill(context.Background(), cache, vars, fixedClock{syncNow}, EnqueueInput{ChannelID: "\u3000", CustomerID: "cus"}); !errors.Is(err, ErrBackfillIDs) {
		t.Fatalf("blank channel = %v", err)
	}
	if DedupeSeconds(core.MapVars{"AI_USAGE_BACKFILL_DEDUPE_SECONDS": "5"}) != 300 {
		t.Fatal("dedupe is at least 300 s")
	}
}

func TestParseBackfillJobRejectsMalformedJobs(t *testing.T) {
	for _, raw := range []string{"", "{", "null", `{"id":"j"}`,
		`{"id":" ","channelID":"1","customerId":"c","dedupeKey":"d","coverageStart":"2026-12-01","requestedAt":"2026-12-01"}`,
		`{"id":"j","channelID":1,"customerId":"c","dedupeKey":"d","coverageStart":"2026-12-01","requestedAt":"2026-12-01"}`,
		`{"id":"j","channelID":"1","customerId":"c","dedupeKey":"d","coverageStart":"soon","requestedAt":"2026-12-01"}`,
	} {
		if _, ok := ParseBackfillJob(raw); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	j, ok := ParseBackfillJob(`{"id":" j ","channelID":"1","customerId":"c","dedupeKey":"d","coverageStart":"2026-12-01","requestedAt":"2026-12-01T00:00:00Z","reason":"other","attempts":2.5,"planTier":"gold"}`)
	if !ok || j.ID != "j" || j.Reason != ReasonAPIRequest || j.Attempts != 0 || j.PlanTier != TierFree || j.CoverageStart != "2026-12-01T00:00:00.000Z" {
		t.Fatalf("normalized job = %+v", j)
	}
}

func TestDesiredCoverageStart(t *testing.T) {
	if got := DesiredCoverageStart(TierPremium, syncNow); !got.Equal(time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("premium coverage = %v", got)
	}
}
