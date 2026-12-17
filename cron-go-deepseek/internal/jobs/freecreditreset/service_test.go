package freecreditreset

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
)

var serviceNow = time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC)

type fakeStore struct {
	users       []*User
	findCalls   int
	lastLimits  []int64
	findErr     error
	initCalls   []string
	claimCalls  []claimCall
	zeroCalls   []zeroCall
	existsCalls []string
	completeErr error
}

type claimCall struct {
	UserID     string
	Credits    int64
	ExternalID string
}

type zeroCall struct {
	UserID     string
	ExternalID string
}

func (f *fakeStore) find(id any) *User {
	key := userIDString(id)
	for _, user := range f.users {
		if userIDString(user.ID) == key {
			return user
		}
	}
	return nil
}

func (f *fakeStore) FindBatch(_ context.Context, lastID any, limit int64, now time.Time) ([]User, error) {
	f.findCalls++
	f.lastLimits = append(f.lastLimits, limit)
	if f.findErr != nil {
		return nil, f.findErr
	}
	var out []User
	for _, user := range f.users {
		if user.PolarCustomerID == "" || user.CreatedAt.After(now) {
			continue
		}
		if lastID != nil && userIDString(user.ID) <= userIDString(lastID) {
			continue
		}
		copy := *user
		if user.FreeCreditReset != nil {
			record := *user.FreeCreditReset
			copy.FreeCreditReset = &record
		}
		if user.Accounts != nil {
			copy.Accounts = append([]Account(nil), user.Accounts...)
		}
		out = append(out, copy)
		if int64(len(out)) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeStore) InitializeBaseline(_ context.Context, user User, period billing.FreeCreditPeriod, externalID string, now time.Time) (bool, error) {
	stored := f.find(user.ID)
	if stored == nil || stored.FreeCreditReset != nil {
		return false, nil
	}
	stored.FreeCreditReset = &billing.FreeResetRecord{
		PeriodStart: period.Start,
		PeriodEnd:   period.End,
		Status:      "initialized",
		Credits:     int64(0),
		ExternalID:  externalID,
	}
	f.initCalls = append(f.initCalls, userIDString(user.ID))
	return true, nil
}

func (f *fakeStore) ClaimReset(_ context.Context, user User, period billing.FreeCreditPeriod, credits int64, externalID string, now time.Time) (bool, error) {
	stored := f.find(user.ID)
	if stored == nil || stored.FreeCreditReset == nil || stored.PolarCustomerID != user.PolarCustomerID {
		return false, nil
	}
	rec := stored.FreeCreditReset
	if rec.Status == "pending" {
		return false, nil
	}
	periodStart, ok := rec.PeriodStart.(time.Time)
	if !ok || !periodStart.Before(period.Start) {
		return false, nil
	}
	stored.FreeCreditReset = &billing.FreeResetRecord{
		PeriodStart: period.Start,
		PeriodEnd:   period.End,
		Status:      "pending",
		Credits:     credits,
		ExternalID:  externalID,
	}
	f.claimCalls = append(f.claimCalls, claimCall{UserID: userIDString(user.ID), Credits: credits, ExternalID: externalID})
	return true, nil
}

func (f *fakeStore) CompleteZero(_ context.Context, user User, externalID string, now time.Time) error {
	if f.completeErr != nil {
		return f.completeErr
	}
	stored := f.find(user.ID)
	if stored == nil || stored.FreeCreditReset == nil ||
		stored.FreeCreditReset.ExternalID != externalID || stored.FreeCreditReset.Status != "pending" {
		return nil
	}
	stored.FreeCreditReset.Status = "completed"
	f.zeroCalls = append(f.zeroCalls, zeroCall{UserID: userIDString(user.ID), ExternalID: externalID})
	return nil
}

func (f *fakeStore) ExistsPendingGrant(_ context.Context, user User, externalID string) (bool, error) {
	stored := f.find(user.ID)
	f.existsCalls = append(f.existsCalls, userIDString(user.ID))
	if stored == nil || stored.FreeCreditReset == nil {
		return false, nil
	}
	return stored.FreeCreditReset.ExternalID == externalID && stored.FreeCreditReset.Status == "pending", nil
}

func (f *fakeStore) CompleteGrant(_ context.Context, user User, externalID string, at time.Time) (bool, error) {
	if f.completeErr != nil {
		return false, f.completeErr
	}
	stored := f.find(user.ID)
	if stored == nil || stored.FreeCreditReset == nil ||
		stored.FreeCreditReset.ExternalID != externalID || stored.FreeCreditReset.Status != "pending" {
		return false, nil
	}
	stored.FreeCreditReset.Status = "completed"
	return true, nil
}

type usageCall struct {
	CustomerID string
	UserID     string
	Start      time.Time
	End        time.Time
}

type fakeUsage struct {
	used   map[string]int64
	errs   map[string]error
	onRead func(context.Context, billing.FreeResetUsageInput) (int64, error)
	calls  []usageCall
}

func (f *fakeUsage) ReadFreeResetUsage(ctx context.Context, input billing.FreeResetUsageInput, _ time.Time) (int64, error) {
	f.calls = append(f.calls, usageCall{CustomerID: input.CustomerID, UserID: input.UserID, Start: input.Start, End: input.End})
	if f.onRead != nil {
		return f.onRead(ctx, input)
	}
	if err := f.errs[input.CustomerID]; err != nil {
		return 0, err
	}
	return f.used[input.CustomerID], nil
}

type fakeGranter struct {
	calls []GrantRequest
	fn    func(GrantRequest) GrantResult
}

func (f *fakeGranter) GrantCredits(_ context.Context, request GrantRequest) GrantResult {
	f.calls = append(f.calls, request)
	if f.fn != nil {
		return f.fn(request)
	}
	return GrantResult{}
}

type fakeCache struct {
	channels []string
	err      error
}

func (f *fakeCache) ClearCreditsCache(_ context.Context, channelID string) error {
	f.channels = append(f.channels, channelID)
	return f.err
}

type fakeLease struct {
	locked       bool
	acquireErr   error
	renewResult  *bool
	renewErr     error
	releaseErr   error
	acquireCalls int
	renewCalls   int
	releaseCalls int
	renewCalled  chan struct{}
}

func (f *fakeLease) Acquire(_ context.Context, _, _ string, _ time.Duration) (bool, error) {
	f.acquireCalls++
	if f.acquireErr != nil {
		return false, f.acquireErr
	}
	if f.locked {
		return false, nil
	}
	f.locked = true
	return true, nil
}

func (f *fakeLease) Renew(_ context.Context, _, _ string, _ time.Duration) (bool, error) {
	f.renewCalls++
	if f.renewCalled != nil {
		select {
		case <-f.renewCalled:
		default:
			close(f.renewCalled)
		}
	}
	if f.renewErr != nil {
		return false, f.renewErr
	}
	if f.renewResult != nil {
		return *f.renewResult, nil
	}
	return true, nil
}

func (f *fakeLease) Release(_ context.Context, _, _ string) error {
	f.releaseCalls++
	if f.releaseErr != nil {
		return f.releaseErr
	}
	f.locked = false
	return nil
}

type fakeClock struct {
	now         time.Time
	after       chan time.Time
	afterCalled chan struct{}
}

func (f *fakeClock) Now() time.Time { return f.now }

func (f *fakeClock) After(time.Duration) <-chan time.Time {
	if f.afterCalled != nil {
		select {
		case f.afterCalled <- struct{}{}:
		default:
		}
	}
	if f.after == nil {
		return nil
	}
	return f.after
}

type logEntry struct {
	level   string
	message string
	fields  map[string]any
}

type fakeLogger struct {
	entries []logEntry
}

func (f *fakeLogger) Log(_ context.Context, level, message string, fields map[string]any) {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	f.entries = append(f.entries, logEntry{level: level, message: message, fields: copied})
}

type harness struct {
	store  *fakeStore
	usage  *fakeUsage
	grant  *fakeGranter
	cache  *fakeCache
	lease  *fakeLease
	clock  *fakeClock
	logger *fakeLogger
	svc    *Service
}

func newHarness(users []*User, now time.Time) *harness {
	h := &harness{
		store:  &fakeStore{users: users},
		usage:  &fakeUsage{used: map[string]int64{}, errs: map[string]error{}},
		grant:  &fakeGranter{},
		cache:  &fakeCache{},
		lease:  &fakeLease{},
		clock:  &fakeClock{now: now},
		logger: &fakeLogger{},
	}
	h.svc = NewService(Dependencies{
		Users:   h.store,
		Usage:   h.usage,
		Credits: h.grant,
		Cache:   h.cache,
		Lease:   h.lease,
		Clock:   h.clock,
		Logger:  h.logger,
	}, Config{
		BatchSize: 100,
		LockKey:   defaultKey,
		LockTTL:   30 * time.Minute,
		Heartbeat: 10 * time.Minute,
	})
	return h
}

func freeUser(id, channel string, createdAt time.Time, previous *billing.FreeResetRecord) *User {
	return &User{
		ID:              id,
		PolarCustomerID: "customer-" + id,
		CreatedAt:       createdAt,
		Accounts:        []Account{{Type: "twitch", ID: channel}},
		FreeCreditReset: previous,
	}
}

func completedPrior(period billing.FreeCreditPeriod) *billing.FreeResetRecord {
	return &billing.FreeResetRecord{
		PeriodStart: period.Start.AddDate(0, -1, 0),
		PeriodEnd:   period.Start,
		Status:      "completed",
		Credits:     int64(0),
		ExternalID:  "prior",
	}
}

func TestPassInitializesBaselineAndSkipsMissingAccounts(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	baseline := freeUser("baseline", "base-channel", anchor, nil)
	noTwitch := freeUser("no-twitch", "", anchor, nil)
	future := freeUser("future", "future-channel", serviceNow.Add(time.Hour), nil)
	h := newHarness([]*User{baseline, noTwitch, future}, serviceNow)

	counters, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if counters != (Counters{Examined: 2, Initialized: 1, Skipped: 1}) {
		t.Fatalf("counters = %+v", counters)
	}
	if len(h.usage.calls) != 0 || len(h.grant.calls) != 0 || len(h.cache.channels) != 0 {
		t.Fatalf("baseline must not read Polar or grant: usage=%v grant=%v cache=%v", h.usage.calls, h.grant.calls, h.cache.channels)
	}
	record := baseline.FreeCreditReset
	if record == nil || record.Status != "initialized" || record.Credits != int64(0) {
		t.Fatalf("baseline record = %+v", record)
	}
	baselinePeriod := mustPeriodFor(t, anchor, serviceNow)
	if record.ExternalID != "free-credit-reset-baseline-"+billingFormatDay(baselinePeriod.Start) {
		t.Fatalf("baseline externalId = %q", record.ExternalID)
	}
	if len(h.store.initCalls) != 1 || h.store.initCalls[0] != "baseline" {
		t.Fatalf("init calls = %v", h.store.initCalls)
	}
	assertReleasedOnce(t, h.lease)
}

func billingFormatDay(value time.Time) string {
	return value.UTC().Format("2006-01-02")
}

func assertReleasedOnce(t *testing.T, lease *fakeLease) {
	t.Helper()
	if lease.acquireCalls != 1 || lease.releaseCalls != 1 || lease.locked {
		t.Fatalf("lease acquire=%d release=%d locked=%v", lease.acquireCalls, lease.releaseCalls, lease.locked)
	}
}

func TestPassZeroUsageCompletesWithoutGrantOrCacheClear(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	period, ok := billing.ResolveFreeCreditPeriod(anchor, serviceNow)
	if !ok {
		t.Fatal("period did not resolve")
	}
	user := freeUser("zero", "zero-channel", anchor, completedPrior(period))
	h := newHarness([]*User{user}, serviceNow)
	h.usage.used[user.PolarCustomerID] = 0

	counters, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if counters != (Counters{Examined: 1, Zero: 1}) {
		t.Fatalf("counters = %+v", counters)
	}
	if len(h.usage.calls) != 1 {
		t.Fatalf("usage calls = %v", h.usage.calls)
	}
	call := h.usage.calls[0]
	if call.CustomerID != user.PolarCustomerID || call.UserID != "zero" ||
		!call.Start.Before(call.End) || !call.End.Equal(period.Start) {
		t.Fatalf("usage call = %+v, period = %+v", call, period)
	}
	if len(h.store.claimCalls) != 1 || h.store.claimCalls[0].Credits != 0 {
		t.Fatalf("claim calls = %+v", h.store.claimCalls)
	}
	if len(h.grant.calls) != 0 || len(h.cache.channels) != 0 {
		t.Fatalf("zero period must not grant: grant=%v cache=%v", h.grant.calls, h.cache.channels)
	}
	if len(h.store.zeroCalls) != 1 || user.FreeCreditReset.Status != "completed" {
		t.Fatalf("zero calls=%v record=%+v", h.store.zeroCalls, user.FreeCreditReset)
	}
	assertReleasedOnce(t, h.lease)
}

func TestPassJustClosedPeriodWaitsForMeterSettle(t *testing.T) {
	justClosed := serviceNow.Add(-10 * time.Second)
	anchor := justClosed.AddDate(-2, 0, 0)
	period, ok := billing.ResolveFreeCreditPeriod(anchor, justClosed)
	if !ok {
		t.Fatal("period did not resolve")
	}
	user := freeUser("settling", "settling-channel", anchor, completedPrior(period))
	h := newHarness([]*User{user}, justClosed.Add(10*time.Second))

	counters, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if counters != (Counters{Examined: 1, Skipped: 1}) {
		t.Fatalf("counters = %+v", counters)
	}
	if len(h.usage.calls) != 0 || len(h.grant.calls) != 0 || len(h.store.claimCalls) != 0 {
		t.Fatalf("settling period must not read or claim: usage=%v grant=%v claim=%v", h.usage.calls, h.grant.calls, h.store.claimCalls)
	}
	assertReleasedOnce(t, h.lease)
}

func TestPassGrantsCreditsAndClearsAllForbiddenCacheKeys(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	period, _ := billing.ResolveFreeCreditPeriod(anchor, serviceNow)
	user := freeUser("due", "due-channel", anchor, completedPrior(period))
	h := newHarness([]*User{user}, serviceNow)
	h.usage.used[user.PolarCustomerID] = 5000

	counters, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if counters != (Counters{Examined: 1, Granted: 1}) {
		t.Fatalf("counters = %+v", counters)
	}
	wantRequest := GrantRequest{
		CustomerID: user.PolarCustomerID,
		ChannelID:  "due-channel",
		Credits:    5000,
		Reason:     "free_monthly_credit_reset",
		ExternalID: "free-credit-reset-due-" + billingFormatDay(period.Start),
		Source:     "free_credit_reset_worker",
		AdminLogin: "free-credit-reset-worker",
	}
	if len(h.grant.calls) != 1 || !reflect.DeepEqual(h.grant.calls[0], wantRequest) {
		t.Fatalf("grant calls = %+v, want %+v", h.grant.calls, wantRequest)
	}
	if len(h.cache.channels) != 1 || h.cache.channels[0] != "due-channel" {
		t.Fatalf("cache clear = %v", h.cache.channels)
	}
	if user.FreeCreditReset.Status != "completed" || user.FreeCreditReset.Credits != int64(5000) {
		t.Fatalf("record = %+v", user.FreeCreditReset)
	}
	if len(h.logger.entries) != 1 || h.logger.entries[0].level != "info" ||
		h.logger.entries[0].message != "Free credit reset scan completed" {
		t.Fatalf("logs = %+v", h.logger.entries)
	}
	fields := h.logger.entries[0].fields
	if fields["examined"] != 1 || fields["granted"] != 1 || fields["failed"] != 0 {
		t.Fatalf("summary fields = %+v", fields)
	}
	assertReleasedOnce(t, h.lease)
}

func TestPassPendingGrantRetriesStableIDWithoutReadingPolar(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	period, _ := billing.ResolveFreeCreditPeriod(anchor, serviceNow)
	pendingExternalID := "free-credit-reset-due-" + billingFormatDay(period.Start)
	user := freeUser("due", "due-channel", anchor, &billing.FreeResetRecord{
		PeriodStart: period.Start,
		PeriodEnd:   period.End,
		Status:      "pending",
		Credits:     int64(5000),
		ExternalID:  pendingExternalID,
	})
	h := newHarness([]*User{user}, serviceNow)
	h.grant.fn = func(request GrantRequest) GrantResult {
		if len(h.grant.calls) == 1 {
			return GrantResult{Error: true, Message: "Polar API error 503: fixture outage"}
		}
		return GrantResult{}
	}

	first, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("first Pass: %v", err)
	}
	if first != (Counters{Examined: 1, Failed: 1}) {
		t.Fatalf("first counters = %+v", first)
	}
	if len(h.usage.calls) != 0 || len(h.store.claimCalls) != 0 {
		t.Fatalf("pending retry must skip Polar read/claim: usage=%v claim=%v", h.usage.calls, h.store.claimCalls)
	}
	if len(h.grant.calls) != 1 || h.grant.calls[0].ExternalID != pendingExternalID || h.grant.calls[0].Credits != 5000 {
		t.Fatalf("grant calls = %+v", h.grant.calls)
	}
	if user.FreeCreditReset.Status != "pending" || len(h.cache.channels) != 0 {
		t.Fatalf("after failed grant record=%+v cache=%v", user.FreeCreditReset, h.cache.channels)
	}
	errorLogs := h.logger.entries[:len(h.logger.entries)-1]
	if len(errorLogs) != 1 || errorLogs[0].level != "error" ||
		errorLogs[0].message != "Polar credit reset failed; pending grant will retry" ||
		errorLogs[0].fields["error"] != "Polar API error 503: fixture outage" {
		t.Fatalf("error logs = %+v", errorLogs)
	}

	second, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("second Pass: %v", err)
	}
	if second != (Counters{Examined: 1, Granted: 1}) {
		t.Fatalf("second counters = %+v", second)
	}
	if len(h.grant.calls) != 2 || len(h.cache.channels) != 1 || user.FreeCreditReset.Status != "completed" {
		t.Fatalf("second run grant=%v cache=%v record=%+v", h.grant.calls, h.cache.channels, user.FreeCreditReset)
	}
}

func TestPassPerAccountPolarErrorContinuesAndDefers(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	firstUser := freeUser("a", "channel-a", anchor, nil)
	firstUser.FreeCreditReset = completedPrior(mustPeriodFor(t, anchor, serviceNow))
	secondUser := freeUser("b", "channel-b", anchor, nil)
	secondUser.FreeCreditReset = completedPrior(mustPeriodFor(t, anchor, serviceNow))
	h := newHarness([]*User{firstUser, secondUser}, serviceNow)
	h.usage.errs[firstUser.PolarCustomerID] = errors.New("Invalid Polar customer state for Free reset")
	h.usage.used[secondUser.PolarCustomerID] = 2000

	counters, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass must not fail on per-account errors: %v", err)
	}
	if counters != (Counters{Examined: 2, Granted: 1, Failed: 1}) {
		t.Fatalf("counters = %+v", counters)
	}
	if firstUser.FreeCreditReset.Status != "completed" || firstUser.FreeCreditReset.ExternalID != "prior" {
		t.Fatalf("failed account must stay on prior record: %+v", firstUser.FreeCreditReset)
	}
	if len(h.grant.calls) != 1 || h.grant.calls[0].CustomerID != secondUser.PolarCustomerID {
		t.Fatalf("grant calls = %+v", h.grant.calls)
	}
	var foundAccountError bool
	for _, entry := range h.logger.entries {
		if entry.level == "error" && entry.message == "Failed to process free credit reset account" {
			foundAccountError = true
			if entry.fields["userId"] != "a" || entry.fields["error"] != "Invalid Polar customer state for Free reset" {
				t.Fatalf("account error fields = %+v", entry.fields)
			}
		}
	}
	if !foundAccountError {
		t.Fatalf("logs = %+v", h.logger.entries)
	}

	// Run 2 clears the provider failure and completes the deferred account.
	delete(h.usage.errs, firstUser.PolarCustomerID)
	h.usage.used[firstUser.PolarCustomerID] = 1500
	second, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("second Pass: %v", err)
	}
	if second != (Counters{Examined: 2, Granted: 1, Skipped: 1}) {
		t.Fatalf("second counters = %+v", second)
	}
	if firstUser.FreeCreditReset.Status != "completed" || firstUser.FreeCreditReset.Credits != int64(1500) {
		t.Fatalf("deferred account record = %+v", firstUser.FreeCreditReset)
	}
}

func mustPeriodFor(t *testing.T, anchor, now time.Time) billing.FreeCreditPeriod {
	t.Helper()
	period, ok := billing.ResolveFreeCreditPeriod(anchor, now)
	if !ok {
		t.Fatal("period did not resolve")
	}
	return period
}

func TestPassLockContentionSkipsScan(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	h := newHarness([]*User{freeUser("due", "due-channel", anchor, nil)}, serviceNow)
	h.lease.locked = true

	counters, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if counters != (Counters{}) {
		t.Fatalf("counters = %+v", counters)
	}
	if h.store.findCalls != 0 || len(h.logger.entries) != 0 || h.lease.releaseCalls != 0 {
		t.Fatalf("lock contention should skip all work: find=%d logs=%v release=%d", h.store.findCalls, h.logger.entries, h.lease.releaseCalls)
	}
}

func TestPassLockLostStopsScanBetweenAccounts(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	period := mustPeriodFor(t, anchor, serviceNow)
	firstUser := freeUser("first", "channel-first", anchor, completedPrior(period))
	secondUser := freeUser("second", "channel-second", anchor, completedPrior(period))
	h := newHarness([]*User{firstUser, secondUser}, serviceNow)
	h.clock.after = make(chan time.Time, 1)
	h.clock.afterCalled = make(chan struct{}, 8)
	h.lease.renewResult = boolPtr(false)
	h.lease.renewCalled = make(chan struct{})
	h.usage.onRead = func(ctx context.Context, input billing.FreeResetUsageInput) (int64, error) {
		// Register the initial heartbeat wait, tick it, wait for the lost flag
		// to be stored (observed by the next clock.After call), then return.
		<-h.clock.afterCalled
		h.clock.after <- serviceNow
		<-h.lease.renewCalled
		<-h.clock.afterCalled
		return 9999, nil
	}

	counters, err := h.svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if counters != (Counters{Examined: 1}) {
		t.Fatalf("counters = %+v", counters)
	}
	if len(h.usage.calls) != 1 || len(h.grant.calls) != 0 || len(h.store.claimCalls) != 0 {
		t.Fatalf("lock loss must stop before claim/grant: usage=%v grant=%v claim=%v", h.usage.calls, h.grant.calls, h.store.claimCalls)
	}
	if h.lease.renewCalls != 1 || h.lease.releaseCalls != 1 {
		t.Fatalf("renew=%d release=%d", h.lease.renewCalls, h.lease.releaseCalls)
	}
}

func boolPtr(value bool) *bool { return &value }

func TestPassTopLevelStoreErrorReleasesLease(t *testing.T) {
	h := newHarness(nil, serviceNow)
	h.store.findErr = errors.New("mongo unavailable")
	_, err := h.svc.Pass(context.Background())
	if err == nil || !strings.Contains(err.Error(), "mongo unavailable") {
		t.Fatalf("pass error = %v", err)
	}
	assertReleasedOnce(t, h.lease)
}

func TestPassUtf8UserIdentityIsPreserved(t *testing.T) {
	anchor := serviceNow.AddDate(-1, 0, -5)
	period := mustPeriodFor(t, anchor, serviceNow)
	userID := "user-ñandú-😀"
	user := freeUser(userID, "channel-utf8", anchor, completedPrior(period))
	h := newHarness([]*User{user}, serviceNow)
	h.usage.used[user.PolarCustomerID] = 1250

	counters, err := h.svc.Pass(context.Background())
	if err != nil || counters != (Counters{Examined: 1, Granted: 1}) {
		t.Fatalf("Pass = %+v, %v", counters, err)
	}
	wantID := "free-credit-reset-" + userID + "-" + billingFormatDay(period.Start)
	if len(h.grant.calls) != 1 || h.grant.calls[0].ExternalID != wantID {
		t.Fatalf("grant external ID = %+v, want %q", h.grant.calls, wantID)
	}
	if h.usage.calls[0].UserID != userID {
		t.Fatalf("usage user ID = %q, want %q", h.usage.calls[0].UserID, userID)
	}
}

func TestUserFromDocAndRecordParsing(t *testing.T) {
	created := time.Date(2025, 1, 7, 10, 30, 0, 0, time.UTC)
	raw := map[string]any{
		"_id":                  "mongo-id",
		"polar_sh_customer_id": "customer",
		"created_at":           created,
		"accounts":             []any{map[string]any{"type": "kick", "id": "k"}, map[string]any{"type": "twitch", "id": "tw"}},
		"free_credit_reset": map[string]any{
			"periodStart": created,
			"periodEnd":   created.AddDate(0, 1, 0),
			"status":      "completed",
			"credits":     int64(0),
			"externalId":  "free-credit-reset-mongo-id-2025-01-07",
		},
	}
	user := userFromDoc(raw)
	if user.ID != "mongo-id" || user.PolarCustomerID != "customer" || !user.CreatedAt.Equal(created) {
		t.Fatalf("user = %+v", user)
	}
	if len(user.Accounts) != 2 || user.Accounts[1] != (Account{Type: "twitch", ID: "tw"}) {
		t.Fatalf("accounts = %+v", user.Accounts)
	}
	if user.FreeCreditReset == nil || user.FreeCreditReset.Status != "completed" ||
		user.FreeCreditReset.ExternalID != "free-credit-reset-mongo-id-2025-01-07" {
		t.Fatalf("record = %+v", user.FreeCreditReset)
	}
}
