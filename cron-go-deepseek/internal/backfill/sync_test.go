package backfill

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

type rebuildCall struct {
	channelID, customerID string
	tier                  usage.Tier
	from, to, now         time.Time
}

type stateUpsert struct {
	channelID, customerID string
	coverageStart         time.Time
	backfilledAt          time.Time
	reportVersion         int
}

type fakeLedgerStore struct {
	usage.LedgerStore
	state     *usage.LedgerState
	findErr   error
	markCalls int
	markErr   error

	writes     []usage.BackfillWrite
	bulkErr    error
	rebuilds   []rebuildCall
	rebuildErr error
	upserts    []stateUpsert
	upsertErr  error
}

func (f *fakeLedgerStore) FindLedgerState(ctx context.Context, channelID, customerID string) (*usage.LedgerState, error) {
	return f.state, f.findErr
}

func (f *fakeLedgerStore) MarkDashboardsDirty(ctx context.Context, channelID, customerID string) error {
	f.markCalls++
	return f.markErr
}

func (f *fakeLedgerStore) BulkWriteBackfill(ctx context.Context, writes []usage.BackfillWrite) error {
	for _, write := range writes {
		f.writes = append(f.writes, write)
	}
	return f.bulkErr
}

func (f *fakeLedgerStore) RebuildDaily(ctx context.Context, channelID, customerID string, tier usage.Tier, from, to, now time.Time) error {
	f.rebuilds = append(f.rebuilds, rebuildCall{channelID: channelID, customerID: customerID, tier: tier, from: from, to: to, now: now})
	return f.rebuildErr
}

func (f *fakeLedgerStore) UpsertLedgerState(ctx context.Context, channelID, customerID string, coverageStart, backfilledAt time.Time, reportVersion int) error {
	f.upserts = append(f.upserts, stateUpsert{channelID: channelID, customerID: customerID, coverageStart: coverageStart, backfilledAt: backfilledAt, reportVersion: reportVersion})
	return f.upsertErr
}

type syncCache struct {
	usage.Cache
	setNXCalls []string
	incrCalls  []string
	evalCalls  []cacheEvalCall
}

func (c *syncCache) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	c.setNXCalls = append(c.setNXCalls, key)
	return true, nil
}

func (c *syncCache) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	c.evalCalls = append(c.evalCalls, cacheEvalCall{script: script, keys: append([]string(nil), keys...), args: append([]any(nil), args...)})
	return int64(1), nil
}

func (c *syncCache) Incr(ctx context.Context, key string) (int64, error) {
	c.incrCalls = append(c.incrCalls, key)
	return 1, nil
}

type fakeReads struct {
	grants     map[string]*usage.CreditGrant
	grantErr   error
	grantCalls []string
	orders     map[string]*usage.CreditOrder
	orderErr   error
	orderCalls []string
}

func (f *fakeReads) Grant(ctx context.Context, id string) (*usage.CreditGrant, error) {
	f.grantCalls = append(f.grantCalls, id)
	if f.grantErr != nil {
		return nil, f.grantErr
	}
	return f.grants[id], nil
}

func (f *fakeReads) Order(ctx context.Context, id string) (*usage.CreditOrder, error) {
	f.orderCalls = append(f.orderCalls, id)
	if f.orderErr != nil {
		return nil, f.orderErr
	}
	return f.orders[id], nil
}

var (
	_ usage.LedgerStore       = (*fakeLedgerStore)(nil)
	_ usage.Cache             = (*syncCache)(nil)
	_ usage.CreditSourceReads = (*fakeReads)(nil)
)

func eventBytes(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return encoded
}

func event(id, name, source, timestamp string, metadata map[string]any) usage.AiUsageEvent {
	return usage.AiUsageEvent{"id": id, "name": name, "source": source, "timestamp": timestamp, "metadata": metadata}
}

func floatPtr(v float64) *float64 { return &v }
func stringPtr(v string) *string  { return &v }

func TestSyncFreshStateSkipsPolarAndLedgerWrites(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	store := &fakeLedgerStore{state: &usage.LedgerState{
		CoverageStart: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC),
		BackfilledAt:  now.Add(-59 * time.Second),
		ReportVersion: usage.AIUsageReportVersion,
	}}
	cache := &syncCache{}
	job := usage.AiUsageBackfillJob{
		ID: "job-1", ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: usage.TierFree,
		CoverageStart: "2026-09-01T00:00:00.000Z", Reason: "api_request", DedupeKey: "k",
	}
	listCalls := 0
	result, err := syncWith(context.Background(), store, cache, job,
		usage.BackfillSyncOptions{OverlapDays: 2, FreshnessMS: 86_400_000}, now,
		usage.PolarUsageEventsList(func(ctx context.Context, request usage.PolarEventsListRequest) (usage.PolarEventsPage, error) {
			listCalls++
			return usage.PolarEventsPage{}, nil
		}), &fakeReads{})
	if err != nil {
		t.Fatalf("syncWith() error = %v", err)
	}
	if result.Status != "fresh" || result.ChannelID != "channel-1" ||
		result.CoverageStart != "2026-09-01T00:00:00.000Z" ||
		result.FetchedFrom != nil || result.TransactionCount != 0 {
		t.Fatalf("result = %+v", result)
	}
	if listCalls != 0 || len(store.writes) != 0 || store.markCalls != 0 ||
		len(store.upserts) != 0 || len(cache.setNXCalls) != 0 || len(cache.incrCalls) != 0 {
		t.Fatalf("fresh sync touched I/O: list=%d mark=%d writes=%d upserts=%d cache=%+v", listCalls, store.markCalls, len(store.writes), len(store.upserts), cache)
	}
}

func TestSyncFreshnessBoundaryIsStrict(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	store := &fakeLedgerStore{state: &usage.LedgerState{
		CoverageStart: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC),
		BackfilledAt:  now.Add(-60 * time.Second),
		ReportVersion: usage.AIUsageReportVersion,
	}}
	cache := &syncCache{}
	job := usage.AiUsageBackfillJob{
		ID: "job-1", ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: usage.TierFree,
		CoverageStart: "2026-09-01T00:00:00.000Z", Reason: "api_request", DedupeKey: "k",
	}
	result, err := syncWith(context.Background(), store, cache, job,
		usage.BackfillSyncOptions{OverlapDays: 2, FreshnessMS: 86_400_000}, now,
		usage.PolarUsageEventsList(func(ctx context.Context, request usage.PolarEventsListRequest) (usage.PolarEventsPage, error) {
			return usage.PolarEventsPage{Items: []usage.AiUsageEvent{}, Pagination: usage.PolarPagination{MaxPage: floatPtr(1)}}, nil
		}), &fakeReads{})
	if err != nil {
		t.Fatalf("syncWith() error = %v", err)
	}
	if result.Status != "synced" || result.FetchedFrom == nil || *result.FetchedFrom != "2026-09-17T11:59:00.000Z" {
		t.Fatalf("result = %+v, want synced at overlap start", result)
	}
	if len(store.upserts) != 1 {
		t.Fatalf("upserts = %d, want 1", len(store.upserts))
	}
}

func TestSyncProviderErrorsLeaveLedgerStatePending(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	job := usage.AiUsageBackfillJob{
		ID: "job-1", ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: usage.TierFree,
		CoverageStart: "2026-09-01T00:00:00.000Z", Reason: "api_request", DedupeKey: "k",
	}
	options := usage.BackfillSyncOptions{OverlapDays: 2, FreshnessMS: 86_400_000}

	t.Run("event listing failure", func(t *testing.T) {
		store := &fakeLedgerStore{}
		cache := &syncCache{}
		requests := make([]usage.PolarEventsListRequest, 0)
		_, err := syncWith(context.Background(), store, cache, job, options, now,
			usage.PolarUsageEventsList(func(ctx context.Context, request usage.PolarEventsListRequest) (usage.PolarEventsPage, error) {
				requests = append(requests, request)
				return usage.PolarEventsPage{}, errors.New("Polar API request failed with status 503")
			}), &fakeReads{})
		if err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("syncWith() error = %v, want provider 503", err)
		}
		if len(requests) != 1 || requests[0].Name != "ai_usage" || requests[0].Source != "user" {
			t.Fatalf("requests = %+v", requests)
		}
		if store.markCalls != 0 || len(store.writes) != 0 || len(store.rebuilds) != 0 ||
			len(store.upserts) != 0 || len(cache.setNXCalls) != 0 || len(cache.incrCalls) != 0 {
			t.Fatalf("provider failure mutated ledger: %+v cache=%+v", store, cache)
		}
	})

	t.Run("credit source failure after events", func(t *testing.T) {
		store := &fakeLedgerStore{}
		cache := &syncCache{}
		creditTS := time.Date(2026, 9, 19, 2, 0, 0, 0, time.UTC)
		benefitTS := creditTS.Add(time.Second)
		_, err := syncWith(context.Background(), store, cache, job, options, now,
			usage.PolarUsageEventsList(func(ctx context.Context, request usage.PolarEventsListRequest) (usage.PolarEventsPage, error) {
				items := []usage.AiUsageEvent{}
				switch request.Name {
				case "meter.credited":
					items = append(items, event("credit-1", "meter.credited", "system", creditTS.Format("2006-01-02T15:04:05.000Z"), map[string]any{
						"meter_id": usage.AICreditsMeterID, "units": float64(40000), "rollover": true,
					}))
				case "benefit.granted":
					items = append(items, event("benefit-1", "benefit.granted", "system", benefitTS.Format("2006-01-02T15:04:05.000Z"), map[string]any{
						"benefit_id": "benefit-1", "benefit_grant_id": "grant-1", "benefit_type": "meter_credit",
					}))
				}
				return usage.PolarEventsPage{Items: items, Pagination: usage.PolarPagination{MaxPage: floatPtr(1)}}, nil
			}), &fakeReads{grantErr: errors.New("Gift provider request failed (400)")})
		if err == nil || !strings.Contains(err.Error(), "400") {
			t.Fatalf("syncWith() error = %v, want gift provider 400", err)
		}
		if store.markCalls != 0 || len(store.writes) != 0 || len(store.rebuilds) != 0 ||
			len(store.upserts) != 0 || len(cache.incrCalls) != 0 {
			t.Fatalf("credit source failure mutated ledger: %+v cache=%+v", store, cache)
		}
	})
}

func TestSyncClampsCoverageToRetentionFloorAndFetchesBoundaryWindow(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 34, 56, 789_000_000, time.UTC)
	store := &fakeLedgerStore{}
	cache := &syncCache{}
	requests := make([]usage.PolarEventsListRequest, 0)
	job := usage.AiUsageBackfillJob{
		ID: "job-1", ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: usage.TierFree,
		CoverageStart: "2020-01-01T00:00:00.000Z", Reason: "daily_sweep", DedupeKey: "k",
	}
	result, err := syncWith(context.Background(), store, cache, job,
		usage.BackfillSyncOptions{OverlapDays: 2, FreshnessMS: 86_400_000}, now,
		usage.PolarUsageEventsList(func(ctx context.Context, request usage.PolarEventsListRequest) (usage.PolarEventsPage, error) {
			requests = append(requests, request)
			return usage.PolarEventsPage{Items: []usage.AiUsageEvent{}, Pagination: usage.PolarPagination{MaxPage: floatPtr(1)}}, nil
		}), &fakeReads{})
	if err != nil {
		t.Fatalf("syncWith() error = %v", err)
	}
	wantCoverage := "2025-12-02T12:34:56.789Z"
	if result.Status != "synced" || result.CoverageStart != wantCoverage ||
		result.FetchedFrom == nil || *result.FetchedFrom != wantCoverage {
		t.Fatalf("result = %+v, want coverage/fetch %s", result, wantCoverage)
	}
	if len(requests) != 4 {
		t.Fatalf("requests = %d, want 4 streams", len(requests))
	}
	floor := now.Add(-30 * 24 * time.Hour)
	for i, request := range requests {
		wantStart := floor
		wantEnd := now
		if request.Source == "system" {
			wantStart = floor.Add(-5 * time.Second)
			wantEnd = now.Add(5 * time.Second)
		}
		if request.CustomerID != "customer-1" || request.Page != 1 || request.Limit != 100 ||
			!request.StartTimestamp.Equal(wantStart) || !request.EndTimestamp.Equal(wantEnd) {
			t.Fatalf("request[%d] = %+v, want start=%s end=%s", i, request, wantStart, wantEnd)
		}
	}
	if len(store.upserts) != 1 {
		t.Fatalf("upserts = %+v", store.upserts)
	}
	up := store.upserts[0]
	if up.channelID != "channel-1" || up.customerID != "customer-1" ||
		!up.coverageStart.Equal(floor) || !up.backfilledAt.Equal(now) ||
		up.reportVersion != usage.AIUsageReportVersion {
		t.Fatalf("upsert = %+v", up)
	}
	if len(store.rebuilds) != 1 || !store.rebuilds[0].from.Equal(floor) || !store.rebuilds[0].to.Equal(now) ||
		store.rebuilds[0].tier != usage.TierFree {
		t.Fatalf("rebuild = %+v", store.rebuilds)
	}
}

func TestSyncUpgradeFetchesEntireEarlierCoverageAndClassifiesCredits(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	store := &fakeLedgerStore{state: &usage.LedgerState{
		CoverageStart: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC),
		BackfilledAt:  now.Add(-time.Hour),
		ReportVersion: 2,
	}}
	cache := &syncCache{}
	requests := make([]usage.PolarEventsListRequest, 0)
	creditTS := time.Date(2026, 9, 19, 2, 0, 0, 0, time.UTC)
	benefitTS := creditTS.Add(time.Second)
	packTS := time.Date(2026, 9, 18, 3, 0, 0, 0, time.UTC)
	packBenefitTS := packTS.Add(time.Second)
	subscriptionGrant := &usage.CreditGrant{
		ID: "grant-sub", CustomerID: "customer-1", BenefitID: "benefit-sub",
		SubscriptionID: stringPtr("sub-1"),
		Benefit: usage.CreditBenefit{ID: "benefit-sub", Type: "meter_credit", Properties: usage.CreditBenefitProperties{
			MeterID: stringPtr(usage.AICreditsMeterID), Units: floatPtr(1000), Rollover: boolPtr(false),
		}},
	}
	packGrant := &usage.CreditGrant{
		ID: "grant-pack", CustomerID: "customer-1", BenefitID: "benefit-pack", OrderID: stringPtr("order-pack"),
		Benefit: usage.CreditBenefit{ID: "benefit-pack", Type: "meter_credit", Properties: usage.CreditBenefitProperties{
			MeterID: stringPtr(usage.AICreditsMeterID), Units: floatPtr(40000), Rollover: boolPtr(true),
		}},
	}
	reads := &fakeReads{
		grants: map[string]*usage.CreditGrant{"grant-sub": subscriptionGrant, "grant-pack": packGrant},
		orders: map[string]*usage.CreditOrder{"order-pack": {
			ID: "order-pack", CustomerID: "customer-1", ProductID: "2f446a84-69a9-42f6-96ed-6be2b31fdf0c",
			Paid: true, TotalAmount: 500, Metadata: map[string]any{},
		}},
	}
	job := usage.AiUsageBackfillJob{
		ID: "job-1", ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: usage.TierPro,
		CoverageStart: "2026-08-01T00:00:00.000Z", Reason: "daily_sweep", DedupeKey: "k",
	}
	result, err := syncWith(context.Background(), store, cache, job,
		usage.BackfillSyncOptions{OverlapDays: 2, FreshnessMS: 86_400_000}, now,
		usage.PolarUsageEventsList(func(ctx context.Context, request usage.PolarEventsListRequest) (usage.PolarEventsPage, error) {
			requests = append(requests, request)
			items := []usage.AiUsageEvent{}
			switch request.Name {
			case "ai_usage":
				items = append(items,
					event("usage-tts", "ai_usage", "user", "2026-09-19T01:00:00.000Z", map[string]any{
						"schema_version": float64(1), "entry_id": "ledger-tts", "request_id": "req-1",
						"entry_kind": "usage", "category": "tts", "operation": "synthesize",
						"usage_source": "chat", "provider": "fish", "quantity": float64(100),
						"unit": "characters", "credits": float64(150), "resource_type": "speech",
						"resource_id": "speech-1",
					}),
					event("usage-chat", "ai_usage", "user", "2026-09-18T10:00:00.000Z", map[string]any{
						"schema_version": float64(1), "entry_id": "ledger-chat", "category": "ai_chat",
						"operation": "message", "provider": "openrouter", "credits": float64(50),
					}),
					event("usage-old", "ai_usage", "user", "2026-07-31T23:59:59.000Z", map[string]any{
						"schema_version": float64(1), "entry_id": "outside-window", "category": "tts",
						"operation": "synthesize", "provider": "fish", "credits": float64(999),
					}),
				)
			case "meter.credited":
				if request.Page == 1 {
					items = append(items, event("credit-sub", "meter.credited", "system", creditTS.Format("2006-01-02T15:04:05.000Z"), map[string]any{
						"meter_id": usage.AICreditsMeterID, "units": float64(1000), "rollover": false,
					}))
					return usage.PolarEventsPage{Items: items, Pagination: usage.PolarPagination{MaxPage: floatPtr(2)}}, nil
				}
				items = append(items, event("credit-pack", "meter.credited", "system", packTS.Format("2006-01-02T15:04:05.000Z"), map[string]any{
					"meter_id": usage.AICreditsMeterID, "units": float64(40000), "rollover": true,
				}))
			case "benefit.granted":
				items = append(items, event("benefit-pack", "benefit.granted", "system", packBenefitTS.Format("2006-01-02T15:04:05.000Z"), map[string]any{
					"benefit_id": "benefit-pack", "benefit_grant_id": "grant-pack", "benefit_type": "meter_credit",
				}))
			case "benefit.cycled":
				items = append(items, event("benefit-sub", "benefit.cycled", "system", benefitTS.Format("2006-01-02T15:04:05.000Z"), map[string]any{
					"benefit_id": "benefit-sub", "benefit_grant_id": "grant-sub", "benefit_type": "meter_credit",
				}))
			}
			return usage.PolarEventsPage{Items: items, Pagination: usage.PolarPagination{MaxPage: floatPtr(1)}}, nil
		}), reads)
	if err != nil {
		t.Fatalf("syncWith() error = %v", err)
	}
	if result.Status != "synced" || result.CoverageStart != "2026-08-01T00:00:00.000Z" ||
		result.FetchedFrom == nil || *result.FetchedFrom != "2026-08-01T00:00:00.000Z" ||
		result.TransactionCount != 4 {
		t.Fatalf("result = %+v", result)
	}
	if len(requests) != 5 {
		t.Fatalf("requests = %d, want 5 (two meter.credited pages)", len(requests))
	}
	for _, request := range requests {
		wantStart := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		if request.Source == "system" {
			wantStart = wantStart.Add(-5 * time.Second)
		}
		if !request.StartTimestamp.Equal(wantStart) || request.CustomerID != "customer-1" {
			t.Fatalf("request = %+v, want start %s", request, wantStart)
		}
	}
	if len(reads.grantCalls) != 2 || reads.grantCalls[0] != "grant-pack" || reads.grantCalls[1] != "grant-sub" {
		t.Fatalf("grant calls = %v", reads.grantCalls)
	}
	if len(reads.orderCalls) != 1 || reads.orderCalls[0] != "order-pack" {
		t.Fatalf("order calls = %v", reads.orderCalls)
	}
	if len(store.writes) != 4 {
		t.Fatalf("writes = %d, want 4", len(store.writes))
	}
	writesByID := make(map[string]usage.BackfillWrite, len(store.writes))
	for _, write := range store.writes {
		writesByID[write.Key.EntryID] = write
	}
	tts := writesByID["ledger-tts"]
	if tts.Key.ChannelID != "channel-1" || tts.Key.CustomerID != "customer-1" ||
		tts.Document.RetentionTier != usage.TierPro ||
		!tts.Document.ExpiresAt.Equal(time.Date(2026, 9, 19, 1, 0, 0, 0, time.UTC).Add(90*24*time.Hour)) ||
		tts.Document.Source == nil || *tts.Document.Source != "chat" ||
		tts.Document.AdjustmentType != nil || tts.Document.Credits != 150 ||
		tts.Document.Category != usage.CategoryTTS || tts.Document.Operation != "synthesize" ||
		tts.Document.Provider != "fish" || !tts.Document.Itemized ||
		tts.Document.ResourceType == nil || *tts.Document.ResourceType != "speech" {
		t.Fatalf("tts write = %+v", tts)
	}
	sub := writesByID["polar-credit:credit-sub"]
	if sub.Document.EntryKind != "adjustment" || sub.Document.Category != usage.CategoryCreditAdjustment ||
		sub.Document.Credits != -1000 || sub.Document.Operation != "period_credit_grant" ||
		sub.Document.AdjustmentType == nil || *sub.Document.AdjustmentType != "subscription_credits" ||
		sub.Document.Source == nil || *sub.Document.Source != "polar_meter_credit" ||
		sub.Source == nil || *sub.Source != "polar_meter_credit" ||
		!sub.Document.ExpiresAt.Equal(creditTS.Add(90*24*time.Hour)) {
		t.Fatalf("subscription credit write = %+v", sub)
	}
	pack := writesByID["polar-credit:credit-pack"]
	if pack.Document.AdjustmentType == nil || *pack.Document.AdjustmentType != "purchased_pack" ||
		pack.Document.Operation != "permanent_credit_grant" ||
		!pack.Document.ExpiresAt.Equal(packTS.Add(90*24*time.Hour)) {
		t.Fatalf("pack credit write = %+v", pack)
	}
	if _, exists := writesByID["outside-window"]; exists {
		t.Fatal("outside-window usage event should be filtered out")
	}
	if len(store.rebuilds) != 1 || !store.rebuilds[0].from.Equal(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)) ||
		store.rebuilds[0].tier != usage.TierPro || !store.rebuilds[0].to.Equal(now) {
		t.Fatalf("rebuild = %+v", store.rebuilds)
	}
	up := store.upserts[0]
	if !up.coverageStart.Equal(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)) ||
		up.reportVersion != usage.AIUsageReportVersion || !up.backfilledAt.Equal(now) {
		t.Fatalf("state upsert = %+v", up)
	}
	if len(cache.incrCalls) != 1 || cache.incrCalls[0] != "twitch:channel-1:ai:usage-receipts:generation" {
		t.Fatalf("incr calls = %v", cache.incrCalls)
	}
	if len(cache.setNXCalls) != 1 || cache.setNXCalls[0] != usage.AiUsageLockKey("channel-1", "customer-1") {
		t.Fatalf("lock calls = %v", cache.setNXCalls)
	}
}

func TestSyncHTTPProviderErrorLeavesLedgerUntouched(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	store := &fakeLedgerStore{}
	cache := &syncCache{}
	requests := make([]*http.Request, 0)
	doer := doerFunc(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req)
		return &http.Response{
			StatusCode: 502,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"detail":"upstream unavailable"}`)),
		}, nil
	})
	polar := NewPolarHistory(doer, platform.MapVars{
		"POLARSH_OAT":          "token-1",
		"POLARSH_API_BASE_URL": "http://polar.test",
	})
	job := usage.AiUsageBackfillJob{
		ID: "job-1", ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: usage.TierFree,
		CoverageStart: "2026-09-01T00:00:00.000Z", Reason: "api_request", DedupeKey: "k",
	}
	_, err := polar.Sync(context.Background(), store, cache, job,
		usage.BackfillSyncOptions{OverlapDays: 2, FreshnessMS: 86_400_000}, now)
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("Sync() error = %v, want status 502", err)
	}
	if len(requests) != 1 || requests[0].URL.Path != "/v1/events/" ||
		requests[0].URL.Query().Get("name") != "ai_usage" ||
		requests[0].URL.Query().Get("source") != "user" ||
		requests[0].Header.Get("Authorization") != "Bearer token-1" {
		t.Fatalf("requests = %+v", requests)
	}
	if store.markCalls != 0 || len(store.writes) != 0 || len(store.rebuilds) != 0 ||
		len(store.upserts) != 0 || len(cache.setNXCalls) != 0 || len(cache.incrCalls) != 0 {
		t.Fatalf("HTTP failure mutated ledger: %+v cache=%+v", store, cache)
	}
}

func TestSyncHTTPCreditSourceErrorLeavesLedgerUntouched(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	store := &fakeLedgerStore{}
	cache := &syncCache{}
	seenPaths := make([]string, 0)
	doer := doerFunc(func(req *http.Request) (*http.Response, error) {
		seenPaths = append(seenPaths, req.URL.Path)
		if req.URL.Path == "/v1/events/" {
			name := req.URL.Query().Get("name")
			items := []map[string]any{}
			if name == "meter.credited" {
				items = append(items, map[string]any{
					"id": "credit-1", "name": "meter.credited", "source": "system",
					"timestamp": "2026-09-19T02:00:00.000Z",
					"metadata": map[string]any{
						"meter_id": usage.AICreditsMeterID, "units": float64(40000), "rollover": true,
					},
				})
			}
			if name == "benefit.granted" {
				items = append(items, map[string]any{
					"id": "benefit-1", "name": "benefit.granted", "source": "system",
					"timestamp": "2026-09-19T02:00:01.000Z",
					"metadata": map[string]any{
						"benefit_id": "benefit-1", "benefit_grant_id": "grant-1", "benefit_type": "meter_credit",
					},
				})
			}
			body := eventBytes(t, map[string]any{
				"items": items, "pagination": map[string]any{"total_count": len(items), "max_page": 1},
			})
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body)))}, nil
		}
		return &http.Response{
			StatusCode: 400, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"detail":"source unavailable"}`)),
		}, nil
	})
	polar := NewPolarHistory(doer, platform.MapVars{
		"POLARSH_OAT":          "token-1",
		"POLARSH_API_BASE_URL": "http://polar.test",
	})
	job := usage.AiUsageBackfillJob{
		ID: "job-1", ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: usage.TierFree,
		CoverageStart: "2026-09-01T00:00:00.000Z", Reason: "api_request", DedupeKey: "k",
	}
	_, err := polar.Sync(context.Background(), store, cache, job,
		usage.BackfillSyncOptions{OverlapDays: 2, FreshnessMS: 86_400_000}, now)
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("Sync() error = %v, want gift provider 400", err)
	}
	if len(seenPaths) != 5 || seenPaths[len(seenPaths)-1] != "/v1/benefit-grants/" {
		t.Fatalf("seen paths = %v", seenPaths)
	}
	if store.markCalls != 0 || len(store.writes) != 0 || len(store.rebuilds) != 0 ||
		len(store.upserts) != 0 || len(cache.setNXCalls) != 0 || len(cache.incrCalls) != 0 {
		t.Fatalf("credit source HTTP failure mutated ledger: %+v cache=%+v", store, cache)
	}
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func boolPtr(v bool) *bool { return &v }
