package activity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

type fakeDashboardActivityStore struct {
	state              *DashboardProjectionState
	claimErr           error
	claimCalls         int
	pending            []string
	pendingLimit       int
	pendingCalls       int
	saveOK             bool
	savedSeq           int64
	savedIDs           []string
	saveCalls          int
	rows               []ActivityRow
	findRowsIDs        []string
	changes            []DailyChange
	bulkErr            error
	upsertQueueErr     error
	updateQueueErr     error
	upsertQueueCalls   int
	updateQueueCalls   int
	queued             []string
	marked             []string
	completeOK         bool
	completeCalls      int
	owned              bool
	ownedCalls         int
	releaseOwner       string
	releaseEpoch       time.Time
	releaseCalls       int
	snapshot           DashboardStateSnapshot
	pendingExists      bool
	pendingExistsCalls int
	summaryDue         bool
	summaryDueCalls    int
	renewCalls         int
}

func newFakeDashboardActivityStore() *fakeDashboardActivityStore {
	return &fakeDashboardActivityStore{
		state:      &DashboardProjectionState{Seq: 0},
		saveOK:     true,
		completeOK: true,
		owned:      true,
	}
}

func (f *fakeDashboardActivityStore) EnsureDashboardState(ctx context.Context) error { return nil }
func (f *fakeDashboardActivityStore) ClaimDashboardState(ctx context.Context, owner string, now, leaseUntil time.Time) (*DashboardProjectionState, error) {
	f.claimCalls++
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	return f.state, nil
}
func (f *fakeDashboardActivityStore) RenewDashboardLease(ctx context.Context, owner string, leaseUntil time.Time) (bool, error) {
	f.renewCalls++
	return true, nil
}
func (f *fakeDashboardActivityStore) DashboardStateOwned(ctx context.Context, owner string, after time.Time) (bool, error) {
	f.ownedCalls++
	return f.owned, nil
}
func (f *fakeDashboardActivityStore) FindPendingDashboardActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	f.pendingCalls++
	f.pendingLimit = limit
	return f.pending, nil
}
func (f *fakeDashboardActivityStore) SaveDashboardActive(ctx context.Context, owner string, seq int64, ids []string) (bool, error) {
	f.saveCalls++
	f.savedSeq = seq
	f.savedIDs = append([]string(nil), ids...)
	return f.saveOK, nil
}
func (f *fakeDashboardActivityStore) FindDashboardActivities(ctx context.Context, ids []string, now time.Time) ([]ActivityRow, error) {
	f.findRowsIDs = append([]string(nil), ids...)
	return f.rows, nil
}
func (f *fakeDashboardActivityStore) BulkUpsertDashboardDaily(ctx context.Context, changes []DailyChange) error {
	f.changes = append([]DailyChange(nil), changes...)
	return f.bulkErr
}
func (f *fakeDashboardActivityStore) UpsertDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error {
	f.upsertQueueCalls++
	if f.upsertQueueErr != nil {
		return f.upsertQueueErr
	}
	f.queued = append(f.queued, channelID)
	return nil
}
func (f *fakeDashboardActivityStore) UpdateDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error {
	f.updateQueueCalls++
	if f.updateQueueErr != nil {
		return f.updateQueueErr
	}
	f.queued = append(f.queued, channelID)
	return nil
}
func (f *fakeDashboardActivityStore) MarkDashboardActivitiesProcessed(ctx context.Context, ids []string) error {
	f.marked = append([]string(nil), ids...)
	return nil
}
func (f *fakeDashboardActivityStore) CompleteDashboardState(ctx context.Context, owner string, updatedAt time.Time) (bool, error) {
	f.completeCalls++
	return f.completeOK, nil
}
func (f *fakeDashboardActivityStore) ReleaseDashboardState(ctx context.Context, owner string, epoch time.Time) error {
	f.releaseCalls++
	f.releaseOwner = owner
	f.releaseEpoch = epoch
	return nil
}
func (f *fakeDashboardActivityStore) GetDashboardStateSnapshot(ctx context.Context) (DashboardStateSnapshot, error) {
	return f.snapshot, nil
}
func (f *fakeDashboardActivityStore) DashboardPendingExists(ctx context.Context, now time.Time) (bool, error) {
	f.pendingExistsCalls++
	return f.pendingExists, nil
}
func (f *fakeDashboardActivityStore) DashboardSummaryDue(ctx context.Context, now time.Time) (bool, error) {
	f.summaryDueCalls++
	return f.summaryDue, nil
}

func TestProjectDashboardActivityBatchGroupsAndFences(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	store := newFakeDashboardActivityStore()
	store.pending = []string{"a", "b", "c"}
	at1 := time.Date(2026, 10, 19, 1, 0, 0, 0, time.UTC)
	at2 := time.Date(2026, 10, 19, 2, 0, 0, 0, time.UTC)
	at3 := time.Date(2026, 10, 19, 3, 0, 0, 0, time.UTC)
	exp1 := at1.Add(24 * time.Hour)
	exp2 := at2.Add(24 * time.Hour)
	exp3 := at3.Add(24 * time.Hour)
	longLabel := strings.Repeat("ñ", 70)
	store.rows = []ActivityRow{
		{ID: "a", ChannelID: "c1", OccurredAt: at1, ExpiresAt: exp1, Kind: "command", Key: "!hello", Label: "!hello"},
		{ID: "b", ChannelID: "c1", OccurredAt: at2, ExpiresAt: exp2, Kind: "message", Emotes: []ActivityEmote{
			{Key: "twitch:25", Label: "Kappa", Count: 2},
			{Key: "bttv:untracked", Label: "Nope", Count: 99},
			{Key: "twitch:44", Label: longLabel, Count: 1},
			{Key: "twitch:33", Label: "zero", Count: 0},
		}},
		{ID: "c", ChannelID: "c1", OccurredAt: at3, ExpiresAt: exp3, Kind: "message", Emotes: []ActivityEmote{
			{Key: "twitch:25", Label: "Different", Count: 3},
		}},
	}
	owner := "owner-1"
	count, err := ProjectDashboardActivityBatch(context.Background(), store, clock, 900, func() string { return owner })
	if err != nil {
		t.Fatalf("project error: %v", err)
	}
	if count != 3 {
		t.Fatalf("count = %d, want 3", count)
	}
	if store.pendingLimit != 500 {
		t.Fatalf("pending limit = %d, want 500", store.pendingLimit)
	}
	if store.savedSeq != 1 || len(store.savedIDs) != 3 {
		t.Fatalf("saved active = %d %v", store.savedSeq, store.savedIDs)
	}
	if len(store.marked) != 3 {
		t.Fatalf("marked = %v", store.marked)
	}
	if store.releaseCalls != 1 || store.releaseOwner != owner || !store.releaseEpoch.Equal(Epoch()) {
		t.Fatalf("release = %d %q %v", store.releaseCalls, store.releaseOwner, store.releaseEpoch)
	}
	if len(store.queued) != 1 || store.queued[0] != "c1" {
		t.Fatalf("queued = %v", store.queued)
	}
	if len(store.changes) != 4 {
		t.Fatalf("changes = %+v", store.changes)
	}
	byKey := make(map[string]DailyChange)
	for _, change := range store.changes {
		byKey[change.Kind+":"+change.Key] = change
		if change.Seq != 1 || !change.Day.Equal(DashboardDayStart(at1)) {
			t.Fatalf("change fence/day = %+v", change)
		}
	}
	coverage := byKey["coverage:"]
	if coverage.Count != 3 || !coverage.FirstAt.Equal(at1) || !coverage.ExpiresAt.Equal(exp3) {
		t.Fatalf("coverage = %+v", coverage)
	}
	command := byKey["command:!hello"]
	if command.Count != 1 || command.Label != "!hello" {
		t.Fatalf("command = %+v", command)
	}
	emote := byKey["emote:twitch:25"]
	if emote.Count != 5 || emote.Label != "Kappa" || !emote.FirstAt.Equal(at2) || !emote.ExpiresAt.Equal(exp3) {
		t.Fatalf("emote = %+v", emote)
	}
	longEmote := byKey["emote:twitch:44"]
	if longEmote.Label != strings.Repeat("ñ", 64) {
		t.Fatalf("long emote label runes = %d", len([]rune(longEmote.Label)))
	}
	if _, exists := byKey["emote:twitch:33"]; exists {
		t.Fatal("zero emote count must be skipped")
	}
	wantID := HashParts("c1", "2026-10-19T00:00:00.000Z", "command", "!hello")
	if command.ID != wantID {
		t.Fatalf("daily id = %s, want %s", command.ID, wantID)
	}
}

func TestProjectDashboardActivityBatchIdleSecondPassDoesNotWrite(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	store := newFakeDashboardActivityStore()
	count, err := ProjectDashboardActivityBatch(context.Background(), store, clock, 500, func() string { return "owner-2" })
	if err != nil || count != 0 {
		t.Fatalf("idle project = %d %v", count, err)
	}
	if store.pendingCalls != 1 {
		t.Fatalf("pending calls = %d, want 1", store.pendingCalls)
	}
	if store.saveCalls != 0 || len(store.changes) != 0 || len(store.marked) != 0 || len(store.queued) != 0 || store.completeCalls != 0 {
		t.Fatalf("idle pass wrote save=%d changes=%+v marked=%v queued=%v complete=%d",
			store.saveCalls, store.changes, store.marked, store.queued, store.completeCalls)
	}
	if store.releaseCalls != 1 || store.releaseOwner != "owner-2" || !store.releaseEpoch.Equal(Epoch()) {
		t.Fatalf("release = %d %q %v", store.releaseCalls, store.releaseOwner, store.releaseEpoch)
	}
}

func TestProjectDashboardActivityBatchUsesPersistedActiveBatchAndClampsLimit(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	store := newFakeDashboardActivityStore()
	store.state = &DashboardProjectionState{Seq: 6, ActiveSeq: 7, ActiveIDs: []string{"x", "y"}}
	at := time.Date(2026, 10, 19, 1, 0, 0, 0, time.UTC)
	store.rows = []ActivityRow{{ID: "x", ChannelID: "c1", OccurredAt: at, ExpiresAt: at.Add(time.Hour), Kind: "message"}}
	count, err := ProjectDashboardActivityBatch(context.Background(), store, clock, 0, func() string { return "o" })
	if err != nil || count != 1 {
		t.Fatalf("project = %d %v", count, err)
	}
	if store.pendingCalls != 0 {
		t.Fatal("persisted active batch must not query pending rows")
	}
	if store.saveCalls != 0 || len(store.changes) != 1 || store.changes[0].Seq != 7 {
		t.Fatalf("active seq = %d save=%d changes=%+v", store.savedSeq, store.saveCalls, store.changes)
	}
	if len(store.findRowsIDs) != 2 || store.findRowsIDs[0] != "x" || store.findRowsIDs[1] != "y" {
		t.Fatalf("find ids = %v", store.findRowsIDs)
	}

	store2 := newFakeDashboardActivityStore()
	store2.pending = []string{"p"}
	if _, err := ProjectDashboardActivityBatch(context.Background(), store2, clock, 0, func() string { return "o" }); err != nil {
		t.Fatal(err)
	}
	if store2.pendingLimit != 1 {
		t.Fatalf("limit clamp low = %d", store2.pendingLimit)
	}
}

func TestProjectDashboardActivityBatchLeaseAndDuplicateErrors(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)

	store := newFakeDashboardActivityStore()
	store.saveOK = false
	store.pending = []string{"a"}
	_, err := ProjectDashboardActivityBatch(context.Background(), store, clock, 500, func() string { return "o" })
	if !errors.Is(err, ErrDashboardActivityLeaseLost) {
		t.Fatalf("save lease error = %v", err)
	}
	if store.releaseCalls != 1 {
		t.Fatal("finally must release state on lease error")
	}

	store = newFakeDashboardActivityStore()
	store.pending = []string{"a"}
	at := time.Date(2026, 10, 19, 1, 0, 0, 0, time.UTC)
	store.rows = []ActivityRow{{ID: "a", ChannelID: "c1", OccurredAt: at, ExpiresAt: at.Add(time.Hour), Kind: "command", Key: "!x"}}
	store.bulkErr = &mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Code: 11000}}}}
	if _, err := ProjectDashboardActivityBatch(context.Background(), store, clock, 500, func() string { return "o" }); err != nil {
		t.Fatalf("all duplicate write errors must be ignored: %v", err)
	}

	store = newFakeDashboardActivityStore()
	store.pending = []string{"a"}
	store.rows = []ActivityRow{{ID: "a", ChannelID: "c1", OccurredAt: at, ExpiresAt: at.Add(time.Hour), Kind: "command", Key: "!x"}}
	store.bulkErr = &mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Code: 121}}}}
	if _, err := ProjectDashboardActivityBatch(context.Background(), store, clock, 500, func() string { return "o" }); err == nil {
		t.Fatal("non-duplicate bulk error must propagate")
	}
	if store.releaseCalls != 1 {
		t.Fatal("finally must release state on bulk error")
	}
}

func TestQueueDashboardActivityRetriesDuplicateKey(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	store := newFakeDashboardActivityStore()
	store.upsertQueueErr = &mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000}}}
	if err := QueueDashboardActivity(context.Background(), store, "c1", now); err != nil {
		t.Fatalf("duplicate retry error: %v", err)
	}
	if store.upsertQueueCalls != 1 || store.updateQueueCalls != 1 || len(store.queued) != 1 {
		t.Fatalf("queue calls = %d/%d queued=%v", store.upsertQueueCalls, store.updateQueueCalls, store.queued)
	}

	store = newFakeDashboardActivityStore()
	store.upsertQueueErr = errors.New("boom")
	if err := QueueDashboardActivity(context.Background(), store, "c1", now); err == nil {
		t.Fatal("non-duplicate error must propagate")
	}
	if store.updateQueueCalls != 0 {
		t.Fatal("non-duplicate error must not retry update")
	}
}

func TestDashboardActivityReadySemantics(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	store := newFakeDashboardActivityStore()
	lease := now.Add(time.Minute)
	store.snapshot = DashboardStateSnapshot{Exists: true, LeaseUntil: &lease, ActiveIDs: []string{"a"}}
	store.summaryDue = true
	ready, err := DashboardActivityReady(context.Background(), store, now)
	if err != nil || !ready {
		t.Fatalf("active lease should defer to summary due: %v %v", ready, err)
	}
	if store.pendingExistsCalls != 0 {
		t.Fatal("active lease must not query pending rows")
	}
	if store.summaryDueCalls != 1 {
		t.Fatal("summary due must be checked")
	}

	store = newFakeDashboardActivityStore()
	expired := now
	store.snapshot = DashboardStateSnapshot{Exists: true, LeaseUntil: &expired, ActiveIDs: []string{"a"}}
	ready, err = DashboardActivityReady(context.Background(), store, now)
	if err != nil || !ready {
		t.Fatalf("expired lease with active ids = %v %v", ready, err)
	}
	if store.pendingExistsCalls != 0 || store.summaryDueCalls != 0 {
		t.Fatal("active ids must short-circuit pending and summary checks")
	}

	store = newFakeDashboardActivityStore()
	store.snapshot = DashboardStateSnapshot{Exists: false}
	store.pendingExists = true
	ready, err = DashboardActivityReady(context.Background(), store, now)
	if err != nil || !ready {
		t.Fatalf("missing state with pending = %v %v", ready, err)
	}
	if store.summaryDueCalls != 0 {
		t.Fatal("pending rows short-circuit summary")
	}

	store = newFakeDashboardActivityStore()
	store.snapshot = DashboardStateSnapshot{Exists: true, LeaseUntil: nil}
	store.summaryDue = false
	ready, err = DashboardActivityReady(context.Background(), store, now)
	if err != nil || ready {
		t.Fatalf("missing leaseUntil should skip pending and check summary: %v %v", ready, err)
	}
	if store.pendingExistsCalls != 0 || store.summaryDueCalls != 1 {
		t.Fatal("non-Date leaseUntil must not treat state as available")
	}
}

type fakeDashboardSummaryStore struct {
	claim              *SummaryClaim
	periods            []PeriodData
	periodCalls        int
	periodEmoteKeys    []string
	pendingRanges      []bool
	pendingRangeCalls  int
	publishOK          bool
	publishErr         error
	publishedPayload   map[string]any
	publishedUpdatedAt time.Time
	rescheduleErr      error
	rescheduleCalls    int
	failCalls          int
	failOwnedAfter     time.Time
	failNext           time.Time
	releaseCalls       int
}

func (f *fakeDashboardSummaryStore) ClaimDashboardSummary(ctx context.Context, owner string, now, leaseUntil time.Time) (*SummaryClaim, error) {
	return f.claim, nil
}
func (f *fakeDashboardSummaryStore) PublishDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt time.Time) (bool, error) {
	f.publishedPayload = payload
	f.publishedUpdatedAt = updatedAt
	return f.publishOK, f.publishErr
}
func (f *fakeDashboardSummaryStore) RescheduleDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, dirtyAtLTE, nextRefreshAt time.Time) error {
	f.rescheduleCalls++
	return f.rescheduleErr
}
func (f *fakeDashboardSummaryStore) FailDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error {
	f.failCalls++
	f.failOwnedAfter = ownedAfter
	f.failNext = nextRefreshAt
	return nil
}
func (f *fakeDashboardSummaryStore) ReleaseDashboardSummary(ctx context.Context, channelID, owner string, epoch time.Time) error {
	f.releaseCalls++
	return nil
}
func (f *fakeDashboardSummaryStore) DashboardDailyPeriod(ctx context.Context, channelID string, from, to, now time.Time, emoteKeys []string) (PeriodData, error) {
	idx := f.periodCalls
	f.periodCalls++
	f.periodEmoteKeys = append([]string(nil), emoteKeys...)
	if idx < len(f.periods) {
		return f.periods[idx], nil
	}
	return PeriodData{}, nil
}
func (f *fakeDashboardSummaryStore) DashboardPendingInRange(ctx context.Context, channelID string, from, to, now time.Time) (bool, error) {
	idx := f.pendingRangeCalls
	f.pendingRangeCalls++
	if idx < len(f.pendingRanges) {
		return f.pendingRanges[idx], nil
	}
	return false, nil
}

func TestRefreshDashboardActivityOnceBuildsPeriods(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	checkedAt := "2026-10-19T11:00:00.000Z"
	catalog := &fakeEmoteCatalog{value: ChannelEmoteCatalog{
		Emotes:    []ChannelEmote{{ID: "25", Name: "Kappa"}},
		Status:    "ready",
		CheckedAt: &checkedAt,
	}}
	coverageAt := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	store := &fakeDashboardSummaryStore{
		claim:         &SummaryClaim{ChannelID: "c1"},
		publishOK:     true,
		pendingRanges: []bool{true, false},
		periods: []PeriodData{
			{
				Commands:       []RankItem{{Key: "hello", Label: "!hello", Count: 1}},
				Emotes:         []RankItem{{Key: "twitch:25", Label: "Kappa", Count: 2}},
				StreamerEmotes: []RankItem{{Key: "twitch:25", Label: "Kappa", Count: 2}},
				StreamerTotal:  2,
				Totals: []KindTotal{
					{Kind: "command", Count: 1},
					{Kind: "emote", Count: 2},
					{Kind: "coverage", FirstAt: &coverageAt},
				},
			},
			{StreamerTotal: 5},
		},
	}
	ok, err := RefreshDashboardActivityOnce(context.Background(), store, catalog, clock, func() string { return "owner" })
	if err != nil || !ok {
		t.Fatalf("refresh = %v %v", ok, err)
	}
	if store.periodCalls != 2 || len(store.periodEmoteKeys) != 1 || store.periodEmoteKeys[0] != "twitch:25" {
		t.Fatalf("period calls/keys = %d %v", store.periodCalls, store.periodEmoteKeys)
	}
	if store.rescheduleCalls != 1 || store.releaseCalls != 1 || store.failCalls != 0 {
		t.Fatalf("reschedule/release/fail = %d/%d/%d", store.rescheduleCalls, store.releaseCalls, store.failCalls)
	}
	if len(store.publishedPayload) != 2 {
		t.Fatalf("payload = %+v", store.publishedPayload)
	}
	if !store.publishedUpdatedAt.Equal(now) {
		t.Fatalf("updatedAt = %v", store.publishedUpdatedAt)
	}
	p7, ok := store.publishedPayload["7"].(map[string]any)
	if !ok {
		t.Fatal("missing period 7")
	}
	if mapIntValue(p7, "commandRuns") != 1 || mapIntValue(p7, "emoteUses") != 2 || mapIntValue(p7, "days") != 7 {
		t.Fatalf("period7 totals = %+v", p7)
	}
	if !mapBoolValue(p7, "pending") {
		t.Fatal("period7 pending should be true")
	}
	if got := p7["from"].(time.Time); !got.Equal(DashboardRangeStart(7, now)) {
		t.Fatalf("from = %v", got)
	}
	if got := p7["coverageStartedAt"].(time.Time); !got.Equal(coverageAt) {
		t.Fatalf("coverageStartedAt = %v", got)
	}
	emoteCatalog := p7["emoteCatalog"].(map[string]any)
	if emoteCatalog["status"] != "ready" || emoteCatalog["checkedAt"] != checkedAt {
		t.Fatalf("emoteCatalog = %+v", emoteCatalog)
	}
	if items, ok := p7["streamerEmotes"].([]any); !ok || len(items) != 1 {
		t.Fatalf("streamerEmotes = %#v", p7["streamerEmotes"])
	}
	if mapIntValue(p7, "streamerEmoteUses") != 2 {
		t.Fatalf("streamerEmoteUses = %#v", p7["streamerEmoteUses"])
	}
	p30 := store.publishedPayload["30"].(map[string]any)
	if mapIntValue(p30, "streamerEmoteUses") != 5 {
		t.Fatalf("period30 streamerEmoteUses = %#v", p30["streamerEmoteUses"])
	}
}

func TestRefreshDashboardActivityOnceUnavailableCatalogAndFailure(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	store := &fakeDashboardSummaryStore{
		claim:     &SummaryClaim{ChannelID: "c1"},
		publishOK: true,
		periods: []PeriodData{
			{Commands: []RankItem{}, Emotes: []RankItem{}, StreamerEmotes: []RankItem{}, Totals: []KindTotal{}},
			{},
		},
	}
	catalog := &fakeEmoteCatalog{value: UnavailableEmoteCatalog()}
	ok, err := RefreshDashboardActivityOnce(context.Background(), store, catalog, clock, func() string { return "owner" })
	if err != nil || !ok {
		t.Fatalf("refresh unavailable = %v %v", ok, err)
	}
	p7 := store.publishedPayload["7"].(map[string]any)
	if p7["streamerEmotes"] != nil || p7["streamerEmoteUses"] != nil {
		t.Fatalf("unavailable streamer fields = %#v %#v", p7["streamerEmotes"], p7["streamerEmoteUses"])
	}
	emoteCatalog := p7["emoteCatalog"].(map[string]any)
	if emoteCatalog["status"] != "unavailable" || emoteCatalog["checkedAt"] != nil {
		t.Fatalf("emoteCatalog = %+v", emoteCatalog)
	}

	nonClaim := &fakeDashboardSummaryStore{}
	if ok, err := RefreshDashboardActivityOnce(context.Background(), nonClaim, catalog, clock, nil); err != nil || ok {
		t.Fatalf("no claim = %v %v", ok, err)
	}
	if nonClaim.releaseCalls != 0 {
		t.Fatal("no claim must not release")
	}

	failed := &fakeDashboardSummaryStore{claim: &SummaryClaim{ChannelID: "c1"}, publishOK: false}
	ok, err = RefreshDashboardActivityOnce(context.Background(), failed, catalog, clock, func() string { return "owner" })
	if !errors.Is(err, ErrDashboardSummaryLeaseLost) || ok {
		t.Fatalf("publish lease loss = %v %v", ok, err)
	}
	if failed.failCalls != 1 || failed.releaseCalls != 1 {
		t.Fatalf("failure accounting = fail %d release %d", failed.failCalls, failed.releaseCalls)
	}
	if !failed.failOwnedAfter.Equal(now) || !failed.failNext.Equal(now.Add(DashboardFailureDelay)) {
		t.Fatalf("failure schedule = %v %v", failed.failOwnedAfter, failed.failNext)
	}

	rescheduleErr := errors.New("reschedule")
	resched := &fakeDashboardSummaryStore{claim: &SummaryClaim{ChannelID: "c1"}, publishOK: true, rescheduleErr: rescheduleErr}
	if ok, err := RefreshDashboardActivityOnce(context.Background(), resched, catalog, clock, nil); !errors.Is(err, rescheduleErr) || ok {
		t.Fatalf("reschedule error = %v %v", ok, err)
	}
	if resched.failCalls != 1 || resched.releaseCalls != 1 {
		t.Fatal("reschedule error must record failure and release")
	}
}

func TestBoundedEmoteCatalogTimeoutUsesClock(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	release := make(chan struct{})
	defer close(release)
	catalog := &fakeEmoteCatalog{block: release}
	resultCh := make(chan ChannelEmoteCatalog, 2)
	go func() {
		resultCh <- BoundedEmoteCatalog(context.Background(), catalog, clock, "c1")
	}()
	timer := <-clock.timers
	timer <- now
	result := <-resultCh
	if result.Status != "unavailable" || len(result.Emotes) != 0 || result.CheckedAt != nil {
		t.Fatalf("timeout catalog = %+v", result)
	}
}
