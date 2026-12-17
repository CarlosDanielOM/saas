package usage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func testTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func TestResolveAiUsageWindowLocalDatesAndValidation(t *testing.T) {
	now := testTime("2026-03-10T12:00:00Z")
	window, err := ResolveAiUsageWindow(ResolveWindowInput{
		From: "2026-03-07", To: "2026-03-09", TimeZone: "America/New_York", Now: &now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(window.Days) != 3 || window.Days[0] != "2026-03-07" || window.Days[2] != "2026-03-09" {
		t.Fatalf("unexpected days %#v", window.Days)
	}
	if got := isoMillis(window.StartTimestamp); got != "2026-03-07T05:00:00.000Z" {
		t.Fatalf("start = %s", got)
	}
	if got := isoMillis(window.EndTimestampExclusive); got != "2026-03-10T04:00:00.000Z" {
		t.Fatalf("end = %s", got)
	}

	_, err = ResolveAiUsageWindow(ResolveWindowInput{TimeZone: "Mars/Olympus", Now: &now})
	var validation *AiUsageReceiptValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation error, got %v", err)
	}
	_, err = ResolveAiUsageWindow(ResolveWindowInput{
		From: "2026-01-01", To: "2026-02-01", TimeZone: "UTC", Now: &now,
	})
	var limit *AiUsageReceiptLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("expected limit error, got %v", err)
	}
	premiumNow := testTime("2026-09-19T20:00:00Z")
	premium, err := ResolveAiUsageWindow(ResolveWindowInput{
		From: "2026-07-22", To: "2026-09-19", TimeZone: "UTC", Now: &premiumNow, MaxDays: 60,
	})
	if err != nil || len(premium.Days) != 60 {
		t.Fatalf("premium window: len=%d err=%v", len(premium.Days), err)
	}
	pro, err := ResolveAiUsageWindow(ResolveWindowInput{
		From: "2026-06-22", To: "2026-09-19", TimeZone: "UTC", Now: &premiumNow, MaxDays: 90,
	})
	if err != nil || len(pro.Days) != 90 {
		t.Fatalf("pro window: len=%d err=%v", len(pro.Days), err)
	}
}

func TestResolveAiUsagePeriodSubscriptionAndFreeAnniversary(t *testing.T) {
	now := testTime("2026-09-15T12:00:00Z")
	period, err := ResolveAiUsagePeriod(context.Background(), ResolvePeriodInput{
		CustomerID: "customer-1", TimeZone: "UTC", Now: &now,
		GetCustomerState: func(ctx context.Context, customerID string) (PolarCustomerState, error) {
			status := "active"
			return PolarCustomerState{ActiveSubscriptions: []PolarSubscriptionPeriod{{
				Status:             &status,
				CurrentPeriodStart: "2026-09-07T10:00:00Z",
				CurrentPeriodEnd:   "2026-10-07T10:00:00Z",
			}}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if period.BillingPeriod.Source != PeriodSubscription || period.BillingPeriod.TotalDayCount != 31 ||
		period.BillingPeriod.ElapsedDayCount != 9 || period.Window.To != "2026-09-15" {
		t.Fatalf("unexpected period %#v", period)
	}

	anchor := testTime("2026-09-07T00:00:00Z")
	freeNow := testTime("2026-09-14T00:00:00Z")
	freePeriod, err := ResolveAiUsagePeriod(context.Background(), ResolvePeriodInput{
		FreePeriodAnchor: &anchor, TimeZone: "UTC", Now: &freeNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if freePeriod.BillingPeriod.Source != PeriodFreeMonthly ||
		freePeriod.BillingPeriod.StartsAt != "2026-09-07T00:00:00.000Z" ||
		freePeriod.BillingPeriod.EndsAt != "2026-10-07T00:00:00.000Z" {
		t.Fatalf("unexpected free period %#v", freePeriod.BillingPeriod)
	}
}

func TestBuildAiUsagePacingMatchesBaselineForecasts(t *testing.T) {
	now := testTime("2026-09-14T00:00:00Z")
	period := AiUsageBillingPeriod{
		Source: PeriodSubscription, StartsAt: "2026-09-07T00:00:00.000Z", EndsAt: "2026-10-07T00:00:00.000Z",
		EndExclusive: true, From: "2026-09-07", To: "2026-10-06", TotalDayCount: 30, ElapsedDayCount: 7,
	}
	pacing := BuildAiUsagePacing(BuildPacingInput{
		Credits:       AiCreditsSnapshot{Used: 250_000, Limit: 500_000, Balance: 250_000, Available: true, Status: "available"},
		BillingPeriod: period, Now: &now,
	})
	if pacing == nil {
		t.Fatal("nil pacing")
	}
	if pacing.Status != "over_pace" || pacing.Confidence != "low" ||
		len(pacing.ConfidenceReasons) != 1 || pacing.ConfidenceReasons[0] != "limited_activity" ||
		pacing.QuotaUsedPercent != 50 || pacing.AverageDailyCredits != 35_714.29 ||
		pacing.ProjectedPeriodCredits != 1_071_429 || pacing.ProjectedOverageCredits != 571_429 ||
		pacing.EstimatedDaysUntilExhaustion == nil || *pacing.EstimatedDaysUntilExhaustion != 7 ||
		pacing.EstimatedExhaustionAt == nil || *pacing.EstimatedExhaustionAt != "2026-09-21T00:00:00.000Z" {
		t.Fatalf("unexpected pacing %#v", pacing)
	}
	history := &AiUsagePacingHistory{
		AverageDailyCredits: 5_000, TotalSpentCredits: 450_000, DayCount: 90,
		From: "2026-06-17", To: "2026-09-14",
	}
	smoothed := BuildAiUsagePacing(BuildPacingInput{
		Credits:       AiCreditsSnapshot{Used: 250_000, Limit: 500_000, Balance: 250_000, Available: true, Status: "available"},
		BillingPeriod: period, History: history, Now: &now,
	})
	if smoothed.ForecastRateBasis != "retention_history" || smoothed.AverageDailyCredits != 5_000 ||
		smoothed.ProjectedPeriodCredits != 365_000 || smoothed.ExpectedToExhaustWithinPeriod {
		t.Fatalf("unexpected smoothed pacing %#v", smoothed)
	}
	shortHistory := &AiUsagePacingHistory{AverageDailyCredits: 1, TotalSpentCredits: 3, DayCount: 3, From: "2026-09-11", To: "2026-09-14"}
	waited := BuildAiUsagePacing(BuildPacingInput{
		Credits:       AiCreditsSnapshot{Used: 70, Limit: 300, Balance: 230, Available: true, Status: "available"},
		BillingPeriod: period, History: shortHistory, Now: &now,
	})
	if waited.ForecastRateBasis != "current_cycle" || waited.AverageDailyCredits != 10 ||
		waited.HistoricalAverageDailyCredits != nil {
		t.Fatalf("unexpected short-history pacing %#v", waited)
	}
	active := 25.0
	cv := 0.2
	recent := 120.0
	recentDays := 7.0
	confidenceNow := testTime("2026-09-15T00:00:00Z")
	steady := BuildAiUsagePacing(BuildPacingInput{
		Credits:       AiCreditsSnapshot{Used: 1_000, Limit: 10_000, Balance: 9_000, Available: true, Status: "available"},
		BillingPeriod: period,
		History: &AiUsagePacingHistory{
			AverageDailyCredits: 100, TotalSpentCredits: 3_000, DayCount: 30, From: "2026-08-15", To: "2026-09-13",
			ActiveDayCount: &active, CoefficientOfVariation: &cv,
			RecentAverageDailyCredits: &recent, RecentDayCount: &recentDays,
		},
		Now: &confidenceNow,
	})
	if steady.Confidence != "high" || steady.RecentAverageDailyCredits == nil || *steady.RecentAverageDailyCredits != 120 {
		t.Fatalf("unexpected confidence %#v", steady)
	}
	falseValue := false
	incomplete := BuildAiUsagePacing(BuildPacingInput{
		Credits:       AiCreditsSnapshot{Used: 1_000, Limit: 10_000, Balance: 9_000, Available: true, Status: "available"},
		BillingPeriod: period,
		History: &AiUsagePacingHistory{
			AverageDailyCredits: 100, TotalSpentCredits: 3_000, DayCount: 30, From: "2026-08-15", To: "2026-09-13",
			ActiveDayCount: &active, CoefficientOfVariation: &cv,
		},
		HistoryComplete: &falseValue, Now: &confidenceNow,
	})
	if incomplete.Confidence != "low" {
		t.Fatalf("expected low confidence, got %s", incomplete.Confidence)
	}
}

func TestNormalizationRejectsPrivateFieldsAndInvalidCredits(t *testing.T) {
	normalized := NormalizePolarUsageEvent(AiUsageEvent{
		"id": "polar-event-1", "name": "ai_usage", "source": "user",
		"timestamp": "2026-09-19T12:00:00Z",
		"metadata": map[string]any{
			"schema_version": 1.0, "entry_id": "entry-1", "request_id": "request-1",
			"entry_kind": "usage", "category": "tts", "operation": "synthesize",
			"provider": "fish", "model": "fish-v1", "quantity": 100.0,
			"unit": "characters", "resource_type": "speech", "resource_id": "speech-1",
			"credits": 150.0, "text": "private speech", "prompt": "private prompt",
		},
	})
	if normalized == nil {
		t.Fatal("expected normalized event")
	}
	payload, err := marshalJSON(normalized)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(payload)
	if strings.Contains(encoded, "private") || !strings.Contains(encoded, `"unit":"characters"`) {
		t.Fatalf("unsafe normalization payload %s", encoded)
	}
	if normalized.Quantity == nil || *normalized.Quantity != 100 || normalized.Credits != 150 ||
		normalized.EntryKind != "usage" || normalized.Itemized != true {
		t.Fatalf("unexpected transaction %#v", normalized)
	}
	if normalized.Unit == nil || *normalized.Unit != "characters" ||
		normalized.ResourceType == nil || *normalized.ResourceType != "speech" ||
		normalized.Category != CategoryTTS {
		t.Fatalf("exact metadata unit/resource_type/category must be kept: %#v", normalized)
	}
	for _, invalidUnit := range []any{" characters", "characters ", "Characters", "characters\n", "", 7} {
		got := NormalizePolarUsageEvent(AiUsageEvent{
			"id": "polar-event", "name": "ai_usage", "source": "user",
			"timestamp": "2026-09-19T12:00:00Z",
			"metadata": map[string]any{
				"schema_version": 1.0, "entry_id": "entry", "credits": 1.0,
				"unit": invalidUnit, "resource_type": "speech",
			},
		})
		if got == nil || got.Unit != nil ||
			got.ResourceType == nil || *got.ResourceType != "speech" {
			t.Fatalf("metadata unit must match exactly without trimming: %#v -> %#v", invalidUnit, got)
		}
	}
	for _, invalidType := range []any{" speech", "speech ", "Speech", "speech\t", "", 7} {
		got := NormalizePolarUsageEvent(AiUsageEvent{
			"id": "polar-event", "name": "ai_usage", "source": "user",
			"timestamp": "2026-09-19T12:00:00Z",
			"metadata": map[string]any{
				"schema_version": 1.0, "entry_id": "entry", "credits": 1.0,
				"unit": "characters", "resource_type": invalidType,
			},
		})
		if got == nil || got.ResourceType != nil ||
			got.Unit == nil || *got.Unit != "characters" {
			t.Fatalf("metadata resource_type must match exactly without trimming: %#v -> %#v", invalidType, got)
		}
	}

	credit := NormalizePolarCreditEvent(AiUsageEvent{
		"id": "6ea2", "name": "meter.credited", "source": "system",
		"timestamp": "2026-10-06T21:48:10.251928Z",
		"metadata": map[string]any{
			"meter_id": AICreditsMeterID, "units": 40_000, "rollover": true,
		},
	})
	if credit == nil || credit.ID != "polar-credit:6ea2" || credit.Credits != -40_000 ||
		credit.Operation != "permanent_credit_grant" || credit.Source == nil || *credit.Source != "polar_meter_credit" ||
		credit.OccurredAt != "2026-10-06T21:48:10.251Z" {
		t.Fatalf("unexpected credit receipt %#v", credit)
	}
	for _, badUnits := range []any{0.0, -1.0, "40000", true, nil} {
		if got := NormalizePolarCreditEvent(AiUsageEvent{
			"id": "x", "name": "meter.credited", "source": "system",
			"timestamp": "2026-10-06T21:48:10Z",
			"metadata":  map[string]any{"meter_id": AICreditsMeterID, "units": badUnits, "rollover": false},
		}); got != nil {
			t.Fatalf("units %#v should be rejected", badUnits)
		}
	}
	if NormalizePolarCreditEvent(AiUsageEvent{
		"id": "x", "name": "meter.credited", "source": "system", "timestamp": "invalid",
		"metadata": map[string]any{"meter_id": AICreditsMeterID, "units": 1.0, "rollover": false},
	}) != nil {
		t.Fatal("invalid timestamp must be rejected")
	}
}

func TestFetchPaginationDedupAndProviderErrors(t *testing.T) {
	now := testTime("2026-09-19T20:00:00Z")
	window, err := ResolveAiUsageWindow(ResolveWindowInput{
		From: "2026-09-18", To: "2026-09-19", TimeZone: "UTC", Now: &now,
	})
	if err != nil {
		t.Fatal(err)
	}
	usageEvent := func(id string, credits float64) AiUsageEvent {
		return AiUsageEvent{
			"id": "polar-" + id, "name": "ai_usage", "source": "user", "timestamp": "2026-09-19T12:00:00Z",
			"metadata": map[string]any{
				"schema_version": 1.0, "entry_id": id, "credits": credits,
				"category": "tts", "operation": "synthesize", "provider": "fish",
			},
		}
	}
	pages := []int{}
	transactions, err := FetchAiUsageTransactions(context.Background(), "customer-1", window,
		func(ctx context.Context, request PolarEventsListRequest) (PolarEventsPage, error) {
			if request.Source == "system" {
				return PolarEventsPage{Items: []AiUsageEvent{}}, nil
			}
			pages = append(pages, request.Page)
			maxPage := 2.0
			return PolarEventsPage{Items: []AiUsageEvent{usageEvent("one", 10)}, Pagination: PolarPagination{MaxPage: &maxPage}}, nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || pages[0] != 1 || pages[1] != 2 || len(transactions) != 1 || transactions[0].ID != "one" {
		t.Fatalf("pages=%v transactions=%#v", pages, transactions)
	}

	providerErr := errors.New("polar 503 unavailable")
	_, err = FetchAiUsageTransactions(context.Background(), "customer-1", window,
		func(ctx context.Context, request PolarEventsListRequest) (PolarEventsPage, error) {
			return PolarEventsPage{}, providerErr
		}, nil)
	if !errors.Is(err, providerErr) {
		t.Fatalf("provider error not preserved: %v", err)
	}
	tooLarge := 101.0
	_, err = FetchAiUsageTransactions(context.Background(), "customer-1", window,
		func(ctx context.Context, request PolarEventsListRequest) (PolarEventsPage, error) {
			if request.Source == "system" {
				return PolarEventsPage{Items: []AiUsageEvent{}}, nil
			}
			return PolarEventsPage{Items: []AiUsageEvent{usageEvent("one", 10)}, Pagination: PolarPagination{MaxPage: &tooLarge}}, nil
		}, nil)
	var limit *AiUsageReceiptLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("expected page limit error, got %v", err)
	}
}

type fakeCreditReads struct {
	grants map[string]*CreditGrant
	orders map[string]*CreditOrder
	err    error
}

func (f *fakeCreditReads) Grant(ctx context.Context, id string) (*CreditGrant, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.grants[id], nil
}

func (f *fakeCreditReads) Order(ctx context.Context, id string) (*CreditOrder, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.orders[id], nil
}

func TestClassifyPolarCreditSources(t *testing.T) {
	meter := AICreditsMeterID
	units := 1000.0
	rollover := true
	grant := &CreditGrant{
		ID: "grant-1", CustomerID: "customer-1", BenefitID: "benefit-1", SubscriptionID: strPtr("sub-1"),
		Benefit: CreditBenefit{ID: "benefit-1", Type: "meter_credit", Properties: CreditBenefitProperties{
			MeterID: &meter, Units: &units, Rollover: &rollover,
		}},
	}
	creditEvent := func() AiUsageEvent {
		return AiUsageEvent{
			"id": "credit-1", "name": "meter.credited", "source": "system", "timestamp": "2026-10-06T21:48:10Z",
			"metadata": map[string]any{"meter_id": meter, "units": units, "rollover": true},
		}
	}
	benefitEvent := AiUsageEvent{
		"id": "benefit-event-1", "name": "benefit.granted", "source": "system", "timestamp": "2026-10-06T21:48:11Z",
		"metadata": map[string]any{
			"benefit_type": "meter_credit", "benefit_grant_id": "grant-1", "benefit_id": "benefit-1",
		},
	}
	sources, err := ClassifyPolarCreditSources(context.Background(), "customer-1",
		[]AiUsageEvent{creditEvent(), benefitEvent},
		&fakeCreditReads{grants: map[string]*CreditGrant{"grant-1": grant}})
	if err != nil {
		t.Fatal(err)
	}
	if sources["credit-1"] != "subscription_credits" {
		t.Fatalf("unexpected classification %#v", sources)
	}

	purchaseGrant := *grant
	purchaseGrant.SubscriptionID = nil
	purchaseGrant.OrderID = strPtr("order-1")
	orderProduct := CreditPackDefinitions[0].ID
	order := &CreditOrder{
		ID: "order-1", CustomerID: "customer-1", ProductID: orderProduct, Paid: true, TotalAmount: 500,
		Metadata: map[string]any{"source": "dimabot_credit_store"},
	}
	sources, err = ClassifyPolarCreditSources(context.Background(), "customer-1",
		[]AiUsageEvent{creditEvent(), benefitEvent},
		&fakeCreditReads{grants: map[string]*CreditGrant{"grant-1": &purchaseGrant}, orders: map[string]*CreditOrder{"order-1": order}})
	if err != nil {
		t.Fatal(err)
	}
	if sources["credit-1"] != "purchased_pack" {
		t.Fatalf("expected purchased_pack, got %#v", sources)
	}

	readErr := errors.New("grant provider failed")
	_, err = ClassifyPolarCreditSources(context.Background(), "customer-1",
		[]AiUsageEvent{creditEvent(), benefitEvent}, &fakeCreditReads{err: readErr})
	if !errors.Is(err, readErr) {
		t.Fatalf("provider error not preserved: %v", err)
	}
}

func TestSummaryAndPaginationPreserveMultibyteData(t *testing.T) {
	now := testTime("2026-09-19T20:00:00Z")
	window, err := ResolveAiUsageWindow(ResolveWindowInput{
		From: "2026-09-17", To: "2026-09-19", TimeZone: "UTC", Now: &now,
	})
	if err != nil {
		t.Fatal(err)
	}
	transactions := []AiUsageTransaction{
		{ID: "tts-ñ😀", OccurredAt: "2026-09-19T12:00:00.000Z", EntryKind: "usage", Category: CategoryTTS, Credits: 150},
		{ID: "chat-é", OccurredAt: "2026-09-19T10:00:00.000Z", EntryKind: "usage", Category: CategoryAIChat, Credits: 50},
		{ID: "grant-ü", OccurredAt: "2026-09-18T10:00:00.000Z", EntryKind: "adjustment", Category: CategoryCreditAdjustment, Credits: -1000},
		{ID: "legacy-😀", OccurredAt: "2026-09-17T10:00:00.000Z", EntryKind: "usage", Category: CategoryUncategorized, Credits: 25},
	}
	summary := BuildAiUsageSummary(transactions, window)
	if summary.TotalSpentCredits != 225 || summary.AverageDailySpentCredits != 75 ||
		summary.GrantedCredits != 1000 || summary.NetConsumedCredits != -775 ||
		summary.TransactionCount != 3 || len(summary.Categories) != 3 ||
		summary.Categories[0].Category != CategoryTTS || summary.Categories[0].Percentage != 66.67 {
		t.Fatalf("unexpected summary %#v", summary)
	}
	paginationTx := append([]AiUsageTransaction{}, transactions...)
	paginationTx = append(paginationTx, AiUsageTransaction{
		ID: "tts-old-😀", OccurredAt: "2026-09-18T12:00:00.000Z", EntryKind: "usage", Category: CategoryTTS, Credits: 40,
	})
	limit := 1
	first, err := PaginateAiUsageTransactions(PaginateInput{Transactions: paginationTx, Category: "tts", Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.Items[0].ID != "tts-ñ😀" || first.NextCursor == nil {
		t.Fatalf("unexpected first page %#v", first)
	}
	second, err := PaginateAiUsageTransactions(PaginateInput{Transactions: paginationTx, Category: "tts", Limit: &limit, Cursor: *first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 || second.Items[0].ID != "tts-old-😀" || second.NextCursor != nil {
		t.Fatalf("unexpected second page %#v", second)
	}
	if _, err := PaginateAiUsageTransactions(PaginateInput{Transactions: transactions, Cursor: "broken"}); err == nil {
		t.Fatal("broken cursor must fail")
	}
	if _, err := PaginateAiUsageTransactions(PaginateInput{Transactions: transactions, Category: "bad"}); err == nil {
		t.Fatal("bad category must fail")
	}
}

func TestMultibyteReceiptFieldsAndCharacterCounts(t *testing.T) {
	name := strings.Repeat("😀", 70) + "ñ"
	voice := "fish-voz-ñ😀"
	cost := 0.0001234
	quantity := 5.0
	occurred := testTime("2026-11-13T12:00:00Z")
	ctx := CreateAiUsageContext("tts_fish", AiUsageContextInput{
		EntryID: strPtr("entry-2"), RequestID: strPtr("request-2"), ChannelID: strPtr("channel-1"),
		Source: strPtr("ast"), Provider: strPtr("fish"), Quantity: &quantity,
		Unit: strPtr("characters"), ResourceType: strPtr("speech"), ResourceID: strPtr("speech-2"),
		Receipt: &AiUsageReceiptDetails{
			Actor:  &AiUsageActor{ID: strPtr("123456"), Login: strPtr("Viewer_One"), Name: &name},
			Voice:  &voice,
			Model:  strPtr("s2.1-pro"),
			Source: strPtr("redemption"),
		},
	})
	receipt := BuildQueuedAiUsageReceipt(BuildQueuedReceiptInput{
		ChannelID: "channel-1", CustomerID: "customer-1", OccurredAt: &occurred,
		Context: ctx, Credits: 8, CostUSD: &cost,
	})
	if receipt == nil {
		t.Fatal("expected receipt")
	}
	if receipt.ActorID == nil || *receipt.ActorID != "123456" ||
		receipt.ActorLogin == nil || *receipt.ActorLogin != "viewer_one" ||
		receipt.ActorName == nil || utf8.RuneCountInString(*receipt.ActorName) != 64 || !utf8.ValidString(*receipt.ActorName) ||
		receipt.Voice == nil || *receipt.Voice != voice ||
		receipt.Quantity == nil || *receipt.Quantity != 5 ||
		receipt.Credits != 8 || receipt.Source == nil || *receipt.Source != "redemption" ||
		receipt.ReceiptSource == nil || *receipt.ReceiptSource != "redemption" ||
		receipt.CostUSD == nil || *receipt.CostUSD != 0.0001234 {
		t.Fatalf("unexpected multibyte receipt %#v", receipt)
	}
	payload, err := marshalJSON(receipt)
	if err != nil {
		t.Fatal(err)
	}
	parsed := ParseQueuedAiUsageReceipt(string(payload))
	if parsed == nil {
		t.Fatal("parsed receipt nil")
	}
	if parsed.ActorName == nil || *parsed.ActorName != *receipt.ActorName ||
		parsed.Voice == nil || *parsed.Voice != voice || parsed.Quantity == nil || *parsed.Quantity != 5 ||
		parsed.Credits != 8 || parsed.Source == nil || *parsed.Source != "redemption" {
		t.Fatalf("round trip lost multibyte fields %#v", parsed)
	}
	if !utf8.ValidString(string(payload)) {
		t.Fatal("payload is not valid UTF-8")
	}
}
