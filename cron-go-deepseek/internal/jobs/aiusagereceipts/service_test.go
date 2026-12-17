package aiusagereceipts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/usage"
)

type failCall struct {
	raw     string
	invalid bool
}

type fakeQueue struct {
	claims        []string
	claimErr      error
	claimFn       func(ctx context.Context, now time.Time) (string, error)
	reclaimErr    error
	reclaimFn     func(ctx context.Context) error
	completeErr   error
	failErr       error
	incrErr       error
	lockBusy      bool
	lockErr       error
	extendFalse   bool
	releaseFalse  bool
	reclaimCalls  int
	completeCalls []string
	failCalls     []failCall
	incrCalls     []string
	tryLocks      int
	releaseCalls  int
}

func (q *fakeQueue) Claim(ctx context.Context, now time.Time) (string, error) {
	if q.claimFn != nil {
		return q.claimFn(ctx, now)
	}
	if q.claimErr != nil {
		return "", q.claimErr
	}
	if len(q.claims) == 0 {
		return "", nil
	}
	raw := q.claims[0]
	q.claims = q.claims[1:]
	return raw, nil
}

func (q *fakeQueue) Complete(ctx context.Context, raw string) error {
	if q.completeErr != nil {
		return q.completeErr
	}
	q.completeCalls = append(q.completeCalls, raw)
	return nil
}

func (q *fakeQueue) Fail(ctx context.Context, raw string, invalid bool) error {
	if q.failErr != nil {
		return q.failErr
	}
	q.failCalls = append(q.failCalls, failCall{raw: raw, invalid: invalid})
	return nil
}

func (q *fakeQueue) Reclaim(ctx context.Context) error {
	q.reclaimCalls++
	if q.reclaimFn != nil {
		return q.reclaimFn(ctx)
	}
	return q.reclaimErr
}

func (q *fakeQueue) IncrGeneration(ctx context.Context, channelID string) error {
	if q.incrErr != nil {
		return q.incrErr
	}
	q.incrCalls = append(q.incrCalls, channelID)
	return nil
}

func (q *fakeQueue) TryLock(ctx context.Context, owner string, ttl time.Duration) (bool, error) {
	q.tryLocks++
	if q.lockErr != nil {
		return false, q.lockErr
	}
	return !q.lockBusy, nil
}

func (q *fakeQueue) ExtendLock(ctx context.Context, owner string, ttl time.Duration) (bool, error) {
	return !q.extendFalse, nil
}

func (q *fakeQueue) ReleaseLock(ctx context.Context, owner string) (bool, error) {
	q.releaseCalls++
	return !q.releaseFalse, nil
}

type fakeLedger struct {
	planTiers       map[string]usage.Tier
	planErr         error
	planCalls       int
	persistFn       func(ctx context.Context, receipt usage.QueuedAiUsageReceipt, tier usage.Tier, now time.Time) (string, error)
	persistResult   string
	persistErr      error
	persistReceipts []usage.QueuedAiUsageReceipt
	persistTiers    []usage.Tier
	refreshErr      error
	refreshCalls    int
	refreshFn       func(ctx context.Context, stopping func() bool, bound func(context.Context, func(context.Context) error) error) (int, error)
	monitorErr      error
	monitorCalls    int
}

func (l *fakeLedger) PlanTier(ctx context.Context, channelID string) (usage.Tier, error) {
	l.planCalls++
	if l.planErr != nil {
		return "", l.planErr
	}
	if tier, ok := l.planTiers[channelID]; ok {
		return tier, nil
	}
	return usage.TierFree, nil
}

func (l *fakeLedger) PersistReceipt(ctx context.Context, receipt usage.QueuedAiUsageReceipt, tier usage.Tier, now time.Time) (string, error) {
	if l.persistFn != nil {
		return l.persistFn(ctx, receipt, tier, now)
	}
	if l.persistErr != nil {
		return "", l.persistErr
	}
	l.persistReceipts = append(l.persistReceipts, receipt)
	l.persistTiers = append(l.persistTiers, tier)
	if l.persistResult == "" {
		return "inserted", nil
	}
	return l.persistResult, nil
}

func (l *fakeLedger) RefreshDashboards(ctx context.Context, stopping func() bool, bound func(context.Context, func(context.Context) error) error) (int, error) {
	l.refreshCalls++
	if l.refreshFn != nil {
		return l.refreshFn(ctx, stopping, bound)
	}
	if l.refreshErr != nil {
		return 0, l.refreshErr
	}
	return 0, nil
}

func (l *fakeLedger) MonitorQueues(ctx context.Context) error {
	l.monitorCalls++
	return l.monitorErr
}

type fakeLogger struct {
	infos  []string
	errors []string
	fields []map[string]any
	err    error
}

func (l *fakeLogger) Info(ctx context.Context, message string, fields map[string]any) error {
	if l.err != nil {
		return l.err
	}
	l.infos = append(l.infos, message)
	l.fields = append(l.fields, fields)
	return nil
}

func (l *fakeLogger) Error(ctx context.Context, message string, fields map[string]any) error {
	if l.err != nil {
		return l.err
	}
	l.errors = append(l.errors, message)
	l.fields = append(l.fields, fields)
	return nil
}

func testConfig(batch int) Config {
	return Config{
		Interval: time.Second, IntervalMS: 1000, BatchSize: batch,
		LockKey: "worker:ai-usage-receipts:lock", LockTTLSeconds: 300,
		LockTTL: 300 * time.Second, UnitLimit: 20 * time.Second, MaintenanceAge: 10 * time.Second,
	}
}

func rawReceipt(id, channelID string) string {
	return `{"channelID":"` + channelID + `","customerId":"customer-1","id":"` + id + `",` +
		`"occurredAt":"2026-09-19T12:00:00.000Z","credits":150,"entryKind":"usage","category":"tts",` +
		`"operation":"synthesize","provider":"fish","quantity":100,"unit":"characters","itemized":true}`
}

func TestPassProcessesBatchInvalidAndMaintenance(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	queue := &fakeQueue{claims: []string{rawReceipt("r1", "channel-1"), "{", rawReceipt("r3", "channel-1")}}
	var ledger *fakeLedger
	ledger = &fakeLedger{
		planTiers: map[string]usage.Tier{"channel-1": usage.TierPro},
		persistFn: func(ctx context.Context, receipt usage.QueuedAiUsageReceipt, tier usage.Tier, nowArg time.Time) (string, error) {
			ledger.persistReceipts = append(ledger.persistReceipts, receipt)
			ledger.persistTiers = append(ledger.persistTiers, tier)
			if receipt.ID == "r3" {
				return "duplicate", nil
			}
			return "inserted", nil
		},
	}
	logger := &fakeLogger{}
	service := NewService(queue, ledger, logger, testConfig(3), func() time.Time { return now })
	result, err := service.Pass(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Processed != 3 || result.Events != 0 || !result.Failed || result.Ready {
		t.Fatalf("unexpected result %#v", result)
	}
	if queue.reclaimCalls != 1 || len(queue.completeCalls) != 2 || len(queue.failCalls) != 1 ||
		queue.failCalls[0].raw != "{" || !queue.failCalls[0].invalid || len(queue.incrCalls) != 2 {
		t.Fatalf("queue calls reclaim=%d complete=%v fail=%#v incr=%v", queue.reclaimCalls, queue.completeCalls, queue.failCalls, queue.incrCalls)
	}
	if ledger.planCalls != 1 || len(ledger.persistTiers) != 2 || ledger.persistTiers[0] != usage.TierPro {
		t.Fatalf("planCalls=%d tiers=%v", ledger.planCalls, ledger.persistTiers)
	}
	if len(logger.infos) != 1 || logger.infos[0] != "AI usage receipt batch completed" {
		t.Fatalf("infos=%v", logger.infos)
	}
	if logger.fields[0]["processed"] != 3 || logger.fields[0]["inserted"] != 1 ||
		logger.fields[0]["duplicates"] != 1 || logger.fields[0]["invalid"] != 1 || logger.fields[0]["failed"] != 0 {
		t.Fatalf("unexpected batch fields %#v", logger.fields[0])
	}
	if ledger.refreshCalls != 1 || ledger.monitorCalls != 1 {
		t.Fatalf("maintenance refresh=%d monitor=%d", ledger.refreshCalls, ledger.monitorCalls)
	}
}

func TestFullCleanBatchReadyAndOnceLog(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	queue := &fakeQueue{claims: []string{rawReceipt("r1", "channel-1")}}
	ledger := &fakeLedger{planTiers: map[string]usage.Tier{"channel-1": usage.TierPremium}}
	logger := &fakeLogger{}
	service := NewService(queue, ledger, logger, testConfig(1), func() time.Time { return now })
	result, err := service.Pass(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 1 || result.Failed || !result.Ready || result.Processed != 1 {
		t.Fatalf("unexpected result %#v", result)
	}
	if len(ledger.persistReceipts) != 1 || ledger.persistReceipts[0].ID != "r1" {
		t.Fatalf("persisted %#v", ledger.persistReceipts)
	}
}

func TestLockBusySkipsBatchButStillMaintains(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	queue := &fakeQueue{lockBusy: true, claims: []string{rawReceipt("r1", "channel-1")}}
	ledger := &fakeLedger{}
	service := NewService(queue, ledger, &fakeLogger{}, testConfig(1), func() time.Time { return now })
	result, err := service.Pass(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 0 || result.Failed || result.Ready || result.Processed != 0 {
		t.Fatalf("unexpected result %#v", result)
	}
	if queue.tryLocks != 1 || queue.reclaimCalls != 0 || len(queue.claims) != 1 || queue.releaseCalls != 0 {
		t.Fatalf("unexpected queue state %#v", queue)
	}
	if ledger.refreshCalls != 1 || ledger.monitorCalls != 1 {
		t.Fatalf("maintenance did not run refresh=%d monitor=%d", ledger.refreshCalls, ledger.monitorCalls)
	}
}

func TestReceiptFailureRequeuesAndLogsProviderError(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	queue := &fakeQueue{claims: []string{rawReceipt("r1", "channel-1")}}
	ledger := &fakeLedger{planErr: errors.New("provider timeout")}
	logger := &fakeLogger{}
	service := NewService(queue, ledger, logger, testConfig(1), func() time.Time { return now })
	result, err := service.Pass(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 0 || !result.Failed || result.Ready {
		t.Fatalf("unexpected result %#v", result)
	}
	if len(queue.failCalls) != 1 || queue.failCalls[0].invalid || len(queue.completeCalls) != 0 || len(queue.incrCalls) != 0 {
		t.Fatalf("queue fail=%#v complete=%v incr=%v", queue.failCalls, queue.completeCalls, queue.incrCalls)
	}
	if len(logger.errors) != 1 || logger.errors[0] != "Receipt persistence failed; requeued or retained in dead letters" {
		t.Fatalf("errors=%v", logger.errors)
	}
	if logger.fields[0]["channelID"] != "channel-1" || logger.fields[0]["error"] != "provider timeout" {
		t.Fatalf("error fields %#v", logger.fields[0])
	}
	if logger.fields[0]["failed"] != nil {
		t.Fatalf("unexpected field mix %#v", logger.fields[0])
	}
}

func TestMaintenanceThrottleOnceAndError(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	ledger := &fakeLedger{}
	service := NewService(&fakeQueue{}, ledger, &fakeLogger{}, testConfig(1), func() time.Time { return now })
	if _, err := service.Pass(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Second)
	if _, err := service.Pass(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if ledger.refreshCalls != 1 {
		t.Fatalf("maintenance should throttle, calls=%d", ledger.refreshCalls)
	}
	now = now.Add(6 * time.Second)
	if _, err := service.Pass(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if ledger.refreshCalls != 2 {
		t.Fatalf("maintenance should run after 10s, calls=%d", ledger.refreshCalls)
	}
	if _, err := service.Pass(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if ledger.refreshCalls != 3 {
		t.Fatalf("once must bypass throttle, calls=%d", ledger.refreshCalls)
	}

	refreshErr := errors.New("dashboard provider error")
	failing := &fakeLedger{refreshErr: refreshErr}
	service = NewService(&fakeQueue{}, failing, &fakeLogger{}, testConfig(1), func() time.Time { return now })
	if _, err := service.Pass(context.Background(), false); !errors.Is(err, refreshErr) {
		t.Fatalf("expected maintenance error, got %v", err)
	}
	if failing.monitorCalls != 0 {
		t.Fatalf("monitor called after refresh failure")
	}
}

func TestMultibyteQueuedReceiptPersistsIntact(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	raw := `{"channelID":"channel-1","customerId":"customer-1","id":"r-ñ😀",` +
		`"occurredAt":"2026-09-19T12:00:00.000Z","credits":15,"entryKind":"usage","category":"tts",` +
		`"operation":"synthesize","provider":"fish","quantity":5,"unit":"characters",` +
		`"actorId":"42","actorLogin":"viewer","actorName":"Vista ñ😀 漢字","voice":"voz-ñ","itemized":true}`
	queue := &fakeQueue{claims: []string{raw}}
	ledger := &fakeLedger{planTiers: map[string]usage.Tier{"channel-1": usage.TierFree}}
	service := NewService(queue, ledger, &fakeLogger{}, testConfig(1), func() time.Time { return now })
	result, err := service.Pass(context.Background(), false)
	if err != nil || result.Events != 1 || result.Failed {
		t.Fatalf("result=%#v err=%v", result, err)
	}
	if len(ledger.persistReceipts) != 1 {
		t.Fatal("receipt not persisted")
	}
	receipt := ledger.persistReceipts[0]
	if receipt.ID != "r-ñ😀" || !utf8.ValidString(receipt.ID) ||
		receipt.ActorName == nil || *receipt.ActorName != "Vista ñ😀 漢字" ||
		receipt.Quantity == nil || *receipt.Quantity != 5 || receipt.Credits != 15 {
		t.Fatalf("unexpected receipt %#v", receipt)
	}
	if len(queue.completeCalls) != 1 || queue.completeCalls[0] != raw || len(queue.incrCalls) != 1 {
		t.Fatalf("unexpected queue ack %#v", queue)
	}
}

func TestPlanCacheHonorsSixtySeconds(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	queue := &fakeQueue{claims: []string{rawReceipt("r1", "channel-1")}}
	ledger := &fakeLedger{planTiers: map[string]usage.Tier{"channel-1": usage.TierPro}}
	service := NewService(queue, ledger, &fakeLogger{}, testConfig(1), func() time.Time { return now })
	if _, err := service.Pass(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	queue.claims = []string{rawReceipt("r2", "channel-1")}
	if _, err := service.Pass(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if ledger.planCalls != 1 {
		t.Fatalf("plan cache miss within 60s, calls=%d", ledger.planCalls)
	}
	now = now.Add(61 * time.Second)
	queue.claims = []string{rawReceipt("r3", "channel-1")}
	if _, err := service.Pass(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if ledger.planCalls != 2 {
		t.Fatalf("plan cache should expire after 60s, calls=%d", ledger.planCalls)
	}
}

func TestUnitTimeoutKeepsLockWithoutRelease(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	queue := &fakeQueue{reclaimFn: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	ledger := &fakeLedger{}
	cfg := testConfig(1)
	cfg.UnitLimit = 2 * time.Millisecond
	service := NewService(queue, ledger, &fakeLogger{}, cfg, func() time.Time { return now })
	_, err := service.Pass(context.Background(), false)
	var timeout *UnitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("expected unit timeout, got %v", err)
	}
	if queue.releaseCalls != 0 {
		t.Fatalf("lock must keep its TTL after timeout, release calls=%d", queue.releaseCalls)
	}
	if !strings.Contains(err.Error(), "20-second watchdog") {
		t.Fatalf("unexpected timeout message %q", err.Error())
	}
	if ledger.refreshCalls != 0 || ledger.monitorCalls != 0 {
		t.Fatal("maintenance must not run after timeout")
	}
}
