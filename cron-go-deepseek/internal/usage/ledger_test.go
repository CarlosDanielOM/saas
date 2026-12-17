package usage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRetentionAndQueuedReceiptShape(t *testing.T) {
	if GetAiUsageRetentionDays("free") != 30 || GetAiUsageRetentionDays("premium") != 60 ||
		GetAiUsageRetentionDays("pro") != 90 || GetAiUsageRetentionDays("unknown") != 30 {
		t.Fatal("unexpected retention")
	}
	ctx := CreateAiUsageContext("tts_fish", AiUsageContextInput{
		EntryID: strPtr("entry-1"), RequestID: strPtr("request-1"), ChannelID: strPtr("channel-1"),
		Category: "tts", Operation: strPtr("synthesize"), Source: strPtr("chat-command"),
		Provider: strPtr("fish"), Quantity: floatPtr(100), Unit: strPtr("characters"),
		ResourceType: strPtr("speech"), ResourceID: strPtr("speech-1"),
	})
	when := testTime("2026-09-19T12:00:00Z")
	receipt := BuildQueuedAiUsageReceipt(BuildQueuedReceiptInput{
		ChannelID: "channel-1", CustomerID: "customer-1", OccurredAt: &when,
		Context: ctx, Credits: 150,
	})
	if receipt == nil {
		t.Fatal("nil receipt")
	}
	payload, err := marshalJSON(receipt)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(payload)
	if strings.Contains(encoded, "prompt") || strings.Contains(encoded, "message") ||
		strings.Contains(encoded, "costUsd") || strings.Contains(encoded, "actorId") {
		t.Fatalf("system receipt leaked optional fields: %s", encoded)
	}
	if !strings.Contains(encoded, `"credits":150`) || !strings.Contains(encoded, `"occurredAt":"2026-09-19T12:00:00.000Z"`) ||
		!strings.Contains(encoded, `"category":"tts"`) || !strings.Contains(encoded, `"itemized":true`) {
		t.Fatalf("unexpected queued receipt %s", encoded)
	}
	if receipt.Category != CategoryTTS || receipt.EntryKind != "usage" || receipt.AdjustmentType != nil {
		t.Fatalf("unexpected receipt fields %#v", receipt)
	}

	parsed := ParseQueuedAiUsageReceipt(`{
		"channelID":"channel","customerId":"customer","id":"grant",
		"occurredAt":"2026-09-19T12:00:00.000Z","credits":-5000,
		"entryKind":"usage","category":"credit_adjustment","operation":"grant","provider":"polar","itemized":true
	}`)
	if parsed == nil || parsed.EntryKind != "adjustment" || parsed.Credits != -5000 ||
		parsed.AdjustmentType == nil || *parsed.AdjustmentType != "other" {
		t.Fatalf("unexpected parsed adjustment %#v", parsed)
	}
	if ParseQueuedAiUsageReceipt("{") != nil || ParseQueuedAiUsageReceipt(`{"channelID":"channel"}`) != nil {
		t.Fatal("malformed payloads must be rejected")
	}
	longName := strings.Repeat("ñ😀", 80)
	parsed = ParseQueuedAiUsageReceipt(`{"channelID":"channel","customerId":"customer","id":"entry",` +
		`"occurredAt":"2026-11-13T12:00:00.000Z","credits":1,"actorId":{"$ne":1},` +
		`"actorLogin":"not a login","actorName":"` + longName + `","voice":7,"costUsd":-1}`)
	if parsed == nil || parsed.ActorID != nil || parsed.ActorLogin != nil || parsed.Voice != nil || parsed.CostUSD != nil {
		t.Fatalf("invalid extras should drop: %#v", parsed)
	}
	if parsed.ActorName == nil || utf8.RuneCountInString(*parsed.ActorName) != 64 || !utf8.ValidString(*parsed.ActorName) {
		t.Fatalf("actor name must truncate by runes: %#v", parsed.ActorName)
	}
}

func TestClassifyAdjustment(t *testing.T) {
	cases := []struct {
		input AdjustmentInput
		want  string
	}{
		{AdjustmentInput{EntryKind: "adjustment", Source: "free_credit_reset_worker"}, "monthly_reset"},
		{AdjustmentInput{EntryKind: "adjustment", Source: "admin_credit_grant"}, "manual_grant"},
		{AdjustmentInput{EntryKind: "adjustment", Operation: "refund"}, "refund"},
		{AdjustmentInput{EntryKind: "adjustment"}, "other"},
		{AdjustmentInput{EntryKind: "adjustment", AdjustmentType: "native_grant"}, "native_grant"},
	}
	for _, tc := range cases {
		got := ClassifyAdjustment(tc.input)
		if got == nil || *got != tc.want {
			t.Fatalf("classify %#v = %v want %s", tc.input, got, tc.want)
		}
	}
	if ClassifyAdjustment(AdjustmentInput{EntryKind: "usage", Operation: "refund"}) != nil {
		t.Fatal("usage must not classify as adjustment")
	}
}

func TestPersistAiUsageReceiptInsertedDuplicateAndExpired(t *testing.T) {
	now := testTime("2026-09-19T13:00:00Z")
	occurred := testTime("2026-09-19T12:00:00Z")
	ctx := CreateAiUsageContext("tts_fish", AiUsageContextInput{
		EntryID: strPtr("entry-1"), ChannelID: strPtr("channel-1"), Provider: strPtr("fish"),
		Quantity: floatPtr(100), Unit: strPtr("characters"), ResourceType: strPtr("speech"),
		Receipt: &AiUsageReceiptDetails{Actor: &AiUsageActor{ID: strPtr("42"), Login: strPtr("viewer"), Name: strPtr("Vista")}, Voice: strPtr("voz-ñ")},
	})
	receipt := BuildQueuedAiUsageReceipt(BuildQueuedReceiptInput{
		ChannelID: "channel-1", CustomerID: "customer-1", OccurredAt: &occurred, Context: ctx, Credits: 150,
	})
	if receipt == nil {
		t.Fatal("nil receipt")
	}
	dirtyCalls, upsertCalls, fillCalls, rebuildCalls := 0, 0, 0, 0
	var stored ReceiptDocument
	var rebuildFrom, rebuildTo time.Time
	store := &fakeLedgerStore{
		markDirty: func(ctx context.Context, channelID, customerID string) error {
			dirtyCalls++
			return nil
		},
		upsert: func(ctx context.Context, key ReceiptKey, doc ReceiptDocument) (bool, error) {
			upsertCalls++
			stored = doc
			return true, nil
		},
		fill: func(ctx context.Context, key ReceiptKey, doc ReceiptDocument, receiptSource *string) error {
			fillCalls++
			return nil
		},
		rebuild: func(ctx context.Context, channelID, customerID string, tier Tier, from, to, nowArg time.Time) error {
			rebuildCalls++
			rebuildFrom, rebuildTo = from, to
			return nil
		},
	}
	cache := newFakeCache()
	nowFunc := func() time.Time { return now }
	result, err := PersistAiUsageReceipt(context.Background(), store, cache, *receipt, "pro", nowFunc)
	if err != nil || result != "inserted" {
		t.Fatalf("result=%s err=%v", result, err)
	}
	if dirtyCalls != 1 || upsertCalls != 1 || fillCalls != 0 || rebuildCalls != 1 {
		t.Fatalf("calls dirty=%d upsert=%d fill=%d rebuild=%d", dirtyCalls, upsertCalls, fillCalls, rebuildCalls)
	}
	if stored.RetentionTier != TierPro || !stored.ExpiresAt.Equal(occurred.Add(90*24*time.Hour)) ||
		stored.EntryID != "entry-1" || stored.Voice == nil || *stored.Voice != "voz-ñ" ||
		stored.Quantity == nil || *stored.Quantity != 100 || stored.Credits != 150 {
		t.Fatalf("unexpected stored document %#v", stored)
	}
	if !rebuildFrom.Equal(time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)) ||
		!rebuildTo.Equal(time.Date(2026, 9, 19, 23, 59, 59, 999_000_000, time.UTC)) {
		t.Fatalf("unexpected rebuild range %v %v", rebuildFrom, rebuildTo)
	}

	store.upsert = func(ctx context.Context, key ReceiptKey, doc ReceiptDocument) (bool, error) {
		upsertCalls++
		return false, nil
	}
	var filledSource *string
	store.fill = func(ctx context.Context, key ReceiptKey, doc ReceiptDocument, receiptSource *string) error {
		fillCalls++
		filledSource = receiptSource
		return nil
	}
	withSource := *receipt
	withSource.ReceiptSource = strPtr("redemption")
	result, err = PersistAiUsageReceipt(context.Background(), store, cache, withSource, "pro", nowFunc)
	if err != nil || result != "duplicate" || fillCalls != 1 || filledSource == nil || *filledSource != "redemption" {
		t.Fatalf("duplicate result=%s err=%v fill=%d source=%v", result, err, fillCalls, filledSource)
	}

	store.upsert = func(ctx context.Context, key ReceiptKey, doc ReceiptDocument) (bool, error) {
		t.Fatal("expired receipt must not upsert")
		return true, nil
	}
	old := testTime("2026-01-01T12:00:00Z")
	expiredReceipt := *receipt
	expiredReceipt.OccurredAt = isoMillis(old)
	result, err = PersistAiUsageReceipt(context.Background(), store, cache, expiredReceipt, "free", nowFunc)
	if err != nil || result != "expired" {
		t.Fatalf("expired result=%s err=%v", result, err)
	}
}

func TestBackfillFiltersExpiredAndWritesLedgerState(t *testing.T) {
	now := testTime("2026-09-19T12:00:00Z")
	occurred := testTime("2026-09-18T12:00:00Z")
	receipt := BuildQueuedAiUsageReceipt(BuildQueuedReceiptInput{
		ChannelID: "channel-1", CustomerID: "customer-1", OccurredAt: &occurred,
		Context: CreateAiUsageContext("messages", AiUsageContextInput{EntryID: strPtr("entry-live"), Source: strPtr("ast")}),
		Credits: 12,
	})
	var writes []BackfillWrite
	var stateVersion int
	var rebuildCalled bool
	store := &fakeLedgerStore{
		bulk: func(ctx context.Context, batch []BackfillWrite) error {
			writes = append(writes, batch...)
			return nil
		},
		rebuild: func(ctx context.Context, channelID, customerID string, tier Tier, from, to, nowArg time.Time) error {
			rebuildCalled = true
			return nil
		},
		upsertState: func(ctx context.Context, channelID, customerID string, coverageStart, backfilledAt time.Time, reportVersion int) error {
			stateVersion = reportVersion
			return nil
		},
	}
	oldTransaction := AiUsageTransaction{
		ID: "old", OccurredAt: "2025-01-01T00:00:00.000Z", EntryKind: "usage", Category: CategoryTTS,
		Operation: "synthesize", Provider: "fish", Credits: 10, Itemized: true,
	}
	source := strPtr("ast")
	liveTransaction := AiUsageTransaction{
		ID: "entry-live", RequestID: strPtr("req"), OccurredAt: "2026-09-18T12:00:00.000Z",
		EntryKind: "usage", Category: CategoryAIChat, Operation: "message", Source: source,
		Provider: "openrouter", Credits: 12, Itemized: true,
	}
	rebuildStart := testTime("2026-09-01T00:00:00Z")
	coverageStart := testTime("2026-06-01T00:00:00Z")
	err := BackfillAiUsageLedger(context.Background(), store, newFakeCache(), BackfillLedgerInput{
		ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: "pro",
		CoverageStart: coverageStart, RebuildStart: &rebuildStart,
		Transactions: []AiUsageTransaction{oldTransaction, liveTransaction}, Now: &now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 || writes[0].Key.EntryID != "entry-live" || writes[0].Source == nil || *writes[0].Source != "ast" ||
		stateVersion != AIUsageReportVersion || !rebuildCalled || receipt == nil {
		t.Fatalf("unexpected backfill writes=%#v state=%d rebuild=%v", writes, stateVersion, rebuildCalled)
	}
	if writes[0].Document.ExpiresAt.Sub(occurred) != 90*24*time.Hour {
		t.Fatalf("unexpected expiry %v", writes[0].Document.ExpiresAt)
	}
}

func TestLedgerStatusHistoryAndTransactions(t *testing.T) {
	now := testTime("2026-09-19T12:00:00Z")
	state := &LedgerState{
		ChannelID: "channel-1", CustomerID: "customer-1",
		CoverageStart: testTime("2026-06-01T00:00:00Z"), BackfilledAt: now, ReportVersion: AIUsageReportVersion,
	}
	store := &fakeLedgerStore{
		findState: func(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
			return state, nil
		},
		loadTotal: func(ctx context.Context, channelID, customerID, fromDate, toDate string, nowArg time.Time) (float64, error) {
			return 900, nil
		},
		findReceipts: func(ctx context.Context, query ReceiptQuery) ([]ReceiptDocument, error) {
			if query.IncludeCostUSD {
				return []ReceiptDocument{{
					EntryID: "entry", OccurredAt: testTime("2026-09-19T10:00:00Z"), EntryKind: "adjustment",
					Category: CategoryCreditAdjustment, Operation: "grant", Source: strPtr("free_credit_reset_worker"),
					Provider: "polar", Credits: -100, Itemized: true, CostUSD: floatPtr(0.25),
				}}, nil
			}
			return []ReceiptDocument{{
				EntryID: "entry", OccurredAt: testTime("2026-09-19T10:00:00Z"), EntryKind: "adjustment",
				Category: CategoryCreditAdjustment, Operation: "grant", Source: strPtr("free_credit_reset_worker"),
				Provider: "polar", Credits: -100, Itemized: true, CostUSD: floatPtr(0.25),
			}}, nil
		},
	}
	status, err := GetAiUsageLedgerStatus(context.Background(), store, "channel-1", "customer-1", testTime("2026-09-18T00:00:00Z"))
	if err != nil || status.Status != "ready" || status.CoverageStart == nil || status.LastSyncedAt == nil {
		t.Fatalf("status=%#v err=%v", status, err)
	}
	history, err := LoadAiUsagePacingHistory(context.Background(), store, LoadPacingHistoryInput{
		ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: "pro", Now: &now,
	})
	if err != nil || history == nil || history.TotalSpentCredits != 900 || history.DayCount != 89.5 ||
		history.AverageDailyCredits != 900.0/89.5 {
		t.Fatalf("history=%#v err=%v", history, err)
	}
	transactions, err := LoadAiUsageLedgerTransactions(context.Background(), store, ReceiptQuery{
		ChannelID: "channel-1", CustomerID: "customer-1", StartTimestamp: now.Add(-24 * time.Hour),
		EndTimestampExclusive: now.Add(time.Hour), Now: now, IncludeCostUSD: true,
	})
	if err != nil || len(transactions) != 1 {
		t.Fatalf("transactions=%#v err=%v", transactions, err)
	}
	if transactions[0].AdjustmentType == nil || *transactions[0].AdjustmentType != "monthly_reset" ||
		transactions[0].CostUSD == nil || *transactions[0].CostUSD != 0.25 {
		t.Fatalf("unexpected transaction %#v", transactions[0])
	}
}

func TestCachedTransactionsHitAndBackfillEnqueue(t *testing.T) {
	now := testTime("2026-09-19T12:00:00Z")
	window, err := ResolveAiUsageWindow(ResolveWindowInput{
		From: "2026-09-18", To: "2026-09-19", TimeZone: "UTC", Now: &now,
	})
	if err != nil {
		t.Fatal(err)
	}
	findReceiptsCalls := 0
	store := &fakeLedgerStore{
		findState: func(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
			return nil, nil
		},
		findReceipts: func(ctx context.Context, query ReceiptQuery) ([]ReceiptDocument, error) {
			findReceiptsCalls++
			return nil, nil
		},
	}
	cache := newFakeCache()
	first, err := GetCachedAiUsageTransactions(context.Background(), CachedTransactionsInput{
		ChannelID: "channel-1", CustomerID: "customer-1", Window: window,
		PlanTier: TierPro, Store: store, Cache: cache,
	})
	if err != nil || first.Ledger.Status != "pending" || findReceiptsCalls != 1 {
		t.Fatalf("first=%#v err=%v calls=%d", first, err, findReceiptsCalls)
	}
	second, err := GetCachedAiUsageTransactions(context.Background(), CachedTransactionsInput{
		ChannelID: "channel-1", CustomerID: "customer-1", Window: window,
		PlanTier: TierPro, Store: store, Cache: cache,
	})
	if err != nil || second.Ledger.Status != "pending" || findReceiptsCalls != 1 {
		t.Fatalf("second=%#v err=%v calls=%d", second, err, findReceiptsCalls)
	}
}

func TestLockKeyAndErrorWrap(t *testing.T) {
	key := AiUsageLockKey("channel-1", "customer-1")
	if !strings.HasPrefix(key, "locks:ai-usage-write:") || len(key) != len("locks:ai-usage-write:")+64 {
		t.Fatalf("unexpected lock key %s", key)
	}
	runErr := errors.New("write failed")
	cache := newFakeCache()
	err := WithAiUsageLock(context.Background(), cache, "channel-1", "customer-1", func(ctx context.Context) error {
		return runErr
	})
	if !errors.Is(err, runErr) {
		t.Fatalf("run error lost: %v", err)
	}
	cache.failSetNX = true
	cache.values = map[string]string{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WithAiUsageLock(ctx, cache, "channel-1", "customer-1", func(ctx context.Context) error { return nil }); err == nil {
		t.Fatal("canceled lock acquisition must fail")
	}
}
