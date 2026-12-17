package timers

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func floatPtr(value float64) *float64 {
	return &value
}

type fakeAvailabilityAdapter struct {
	mu           sync.Mutex
	name         string
	enabledField string
	docs         map[string]*AvailabilityDocument

	resolveFn func(ctx context.Context, channelID, name string) (*AvailabilityDocument, error)
	syncFn    func(ctx context.Context, document *AvailabilityDocument) error
	acquireFn func(ctx context.Context, id, channelID, owner string, until, now time.Time) (bool, error)
	renewFn   func(ctx context.Context, id, channelID, owner string, until time.Time) (bool, error)
	loadFn    func(ctx context.Context, id, channelID string) (*AvailabilityDocument, error)
	findDueFn func(ctx context.Context, now time.Time, limit int64) ([]AvailabilityDue, error)

	setStateResults []bool
	setStateErr     error
	acquireResult   bool
	acquireErr      error
	renewResult     bool
	renewErr        error
	loadErr         error
	restoreErr      error
	restoreNoop     bool
	updateNextErr   error
	markSyncedErr   error
	releaseErr      error
	findDueErr      error
	due             []AvailabilityDue

	calls        []string
	syncCalls    []*AvailabilityDocument
	setStates    []AvailabilityState
	setEnabled   []bool
	acquireArgs  []string
	renewArgs    []string
	restoreArgs  []string
	nextAtArgs   []time.Time
	markSyncedAt []*time.Time
	releaseArgs  []string
	resolveCalls int
}

func newFakeAvailabilityAdapter(name, enabledField string) *fakeAvailabilityAdapter {
	return &fakeAvailabilityAdapter{
		name:          name,
		enabledField:  enabledField,
		docs:          map[string]*AvailabilityDocument{},
		acquireResult: true,
		renewResult:   true,
	}
}

func cloneAvailabilityState(state *AvailabilityState) *AvailabilityState {
	if state == nil {
		return nil
	}
	copyState := *state
	if state.RestoreAt != nil {
		restore := *state.RestoreAt
		copyState.RestoreAt = &restore
	}
	return &copyState
}

func cloneAvailabilityDocument(document *AvailabilityDocument) *AvailabilityDocument {
	if document == nil {
		return nil
	}
	copyDocument := *document
	copyDocument.Availability = cloneAvailabilityState(document.Availability)
	return &copyDocument
}

func (a *fakeAvailabilityAdapter) Name() string         { return a.name }
func (a *fakeAvailabilityAdapter) EnabledField() string { return a.enabledField }

func (a *fakeAvailabilityAdapter) Resolve(ctx context.Context, channelID, name string) (*AvailabilityDocument, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "resolve")
	a.resolveCalls++
	if a.resolveFn != nil {
		return a.resolveFn(ctx, channelID, name)
	}
	return nil, errors.New("resolve not configured")
}

func (a *fakeAvailabilityAdapter) Sync(ctx context.Context, document *AvailabilityDocument) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "sync")
	a.syncCalls = append(a.syncCalls, cloneAvailabilityDocument(document))
	if a.syncFn != nil {
		return a.syncFn(ctx, document)
	}
	return nil
}

func (a *fakeAvailabilityAdapter) SetState(ctx context.Context, document *AvailabilityDocument, channelID string, enabled bool, state AvailabilityState) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "setState")
	a.setStates = append(a.setStates, *cloneAvailabilityState(&state))
	a.setEnabled = append(a.setEnabled, enabled)
	if a.setStateErr != nil {
		return false, a.setStateErr
	}
	matched := true
	if len(a.setStateResults) > 0 {
		matched = a.setStateResults[0]
		a.setStateResults = a.setStateResults[1:]
	}
	if matched {
		stored := cloneAvailabilityDocument(document)
		stored.ChannelID = channelID
		stored.Enabled = enabled
		stored.EnabledRaw = enabled
		stored.Availability = cloneAvailabilityState(&state)
		a.docs[document.IDString] = stored
	}
	return matched, nil
}

func (a *fakeAvailabilityAdapter) AcquireLease(ctx context.Context, id, channelID, owner string, until, now time.Time) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "acquire")
	a.acquireArgs = append(a.acquireArgs, id+"|"+channelID+"|"+owner)
	if a.acquireFn != nil {
		return a.acquireFn(ctx, id, channelID, owner, until, now)
	}
	if a.acquireErr != nil {
		return false, a.acquireErr
	}
	return a.acquireResult, nil
}

func (a *fakeAvailabilityAdapter) RenewLease(ctx context.Context, id, channelID, owner string, until time.Time) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "renew")
	a.renewArgs = append(a.renewArgs, id+"|"+channelID+"|"+owner)
	if a.renewFn != nil {
		return a.renewFn(ctx, id, channelID, owner, until)
	}
	if a.renewErr != nil {
		return false, a.renewErr
	}
	return a.renewResult, nil
}

func (a *fakeAvailabilityAdapter) Load(ctx context.Context, id, channelID string) (*AvailabilityDocument, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "load")
	if a.loadFn != nil {
		return a.loadFn(ctx, id, channelID)
	}
	if a.loadErr != nil {
		return nil, a.loadErr
	}
	return cloneAvailabilityDocument(a.docs[id]), nil
}

func (a *fakeAvailabilityAdapter) Restore(ctx context.Context, id, channelID, token string, previousEnabled bool, state AvailabilityState) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "restore")
	a.restoreArgs = append(a.restoreArgs, id+"|"+channelID+"|"+token)
	if a.restoreErr != nil {
		return false, a.restoreErr
	}
	if !a.restoreNoop {
		if document := a.docs[id]; document != nil {
			document.Enabled = previousEnabled
			document.EnabledRaw = previousEnabled
			document.Availability = cloneAvailabilityState(&state)
		}
	}
	return true, nil
}

func (a *fakeAvailabilityAdapter) UpdateNextAt(ctx context.Context, id, channelID, token string, nextAt time.Time) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "updateNextAt")
	a.nextAtArgs = append(a.nextAtArgs, nextAt)
	if a.updateNextErr != nil {
		return false, a.updateNextErr
	}
	if document := a.docs[id]; document != nil && document.Availability != nil {
		document.Availability.NextAt = nextAt
	}
	return true, nil
}

func (a *fakeAvailabilityAdapter) MarkSynced(ctx context.Context, id, channelID, token string, restoreAt *time.Time) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "markSynced")
	a.markSyncedAt = append(a.markSyncedAt, cloneTimePointer(restoreAt))
	if a.markSyncedErr != nil {
		return false, a.markSyncedErr
	}
	if document := a.docs[id]; document != nil {
		if restoreAt != nil {
			if document.Availability != nil {
				document.Availability.Pending = false
				document.Availability.NextAt = *restoreAt
			}
		} else {
			document.Availability = nil
		}
	}
	return true, nil
}

func cloneTimePointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copyValue := *value
	return &copyValue
}

func (a *fakeAvailabilityAdapter) ReleaseLease(ctx context.Context, id, channelID, owner string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "release")
	a.releaseArgs = append(a.releaseArgs, id+"|"+channelID+"|"+owner)
	return a.releaseErr
}

func (a *fakeAvailabilityAdapter) FindDue(ctx context.Context, now time.Time, limit int64) ([]AvailabilityDue, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "findDue")
	if a.findDueFn != nil {
		return a.findDueFn(ctx, now, limit)
	}
	if a.findDueErr != nil {
		return nil, a.findDueErr
	}
	return append([]AvailabilityDue(nil), a.due...), nil
}

type availabilityLogCall struct {
	message string
	fields  map[string]any
}

func newAvailabilityTestService(adapters ...AvailabilityAdapter) (*AvailabilityService, *[]availabilityLogCall) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	tokenIndex := 0
	var tokenMu sync.Mutex
	logs := &[]availabilityLogCall{}
	service := newAvailabilityService(nil, adapters)
	service.now = func() time.Time { return now }
	service.newToken = func() string {
		tokenMu.Lock()
		defer tokenMu.Unlock()
		tokenIndex++
		return "token-" + strconv.Itoa(tokenIndex)
	}
	service.log = func(_ context.Context, message string, fields map[string]any) {
		copied := make(map[string]any, len(fields))
		for key, value := range fields {
			copied[key] = value
		}
		*logs = append(*logs, availabilityLogCall{message: message, fields: copied})
	}
	return service, logs
}

func TestAvailabilitySetValidation(t *testing.T) {
	adapter := newFakeAvailabilityAdapter("command", "enabled")
	service, _ := newAvailabilityTestService(adapter)
	if _, err := service.Set(context.Background(), "command", "", "discord", false, nil); err == nil || err.Error() != "A channel and target name are required" {
		t.Fatalf("empty channel error = %v", err)
	}
	if _, err := service.Set(context.Background(), "command", "chan", "\uFEFF  ", false, nil); err == nil || err.Error() != "A channel and target name are required" {
		t.Fatalf("blank name error = %v", err)
	}
	for _, seconds := range []float64{0, -1, 1.5, math.NaN(), math.Inf(1), 604801} {
		_, err := service.Set(context.Background(), "command", "chan", "discord", false, floatPtr(seconds))
		if err == nil || err.Error() != "Duration must be a whole number of seconds from 1 to 604800" {
			t.Fatalf("seconds %v error = %v", seconds, err)
		}
	}
	if _, err := service.Set(context.Background(), "command", "chan", "discord", false, floatPtr(604800)); err == nil || !strings.Contains(err.Error(), "resolve not configured") {
		t.Fatalf("604800 error = %v", err)
	}
	if _, err := service.Set(context.Background(), "unknown", "chan", "x", false, nil); err == nil || err.Error() != "Unsupported availability target: unknown" {
		t.Fatalf("unsupported target error = %v", err)
	}
}

func TestAvailabilitySetExtendsRestoresAndCancels(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	adapter := newFakeAvailabilityAdapter("command", "enabled")
	document := &AvailabilityDocument{
		ID: "cmd1", IDString: "cmd1", ChannelID: "canal-ñ😀", Cmd: "discord",
		Enabled: true, EnabledRaw: true,
	}
	adapter.docs["cmd1"] = document
	adapter.resolveFn = func(context.Context, string, string) (*AvailabilityDocument, error) {
		return cloneAvailabilityDocument(adapter.docs["cmd1"]), nil
	}
	service, _ := newAvailabilityTestService(adapter)

	result, err := service.Set(context.Background(), "command", "canal-ñ😀", "!discord", false, floatPtr(60))
	if err != nil {
		t.Fatalf("Set timed error = %v", err)
	}
	if result != (AvailabilityResult{ID: "cmd1", Changed: true}) {
		t.Fatalf("result = %+v", result)
	}
	stored := adapter.docs["cmd1"]
	if stored.Enabled || stored.EnabledRaw != false {
		t.Fatalf("stored enabled = %+v", stored)
	}
	if stored.Availability == nil {
		t.Fatal("timed availability missing")
	}
	firstToken := stored.Availability.Token
	if stored.Availability.PreviousEnabled != true || stored.Availability.Pending || stored.Availability.RestoreAt == nil {
		t.Fatalf("timed state = %+v", stored.Availability)
	}
	if !stored.Availability.RestoreAt.Equal(now.Add(60*time.Second)) || !stored.Availability.NextAt.Equal(now.Add(60*time.Second)) {
		t.Fatalf("timed deadlines = %+v", stored.Availability)
	}
	if len(adapter.syncCalls) != 1 || adapter.syncCalls[0].Enabled != false || adapter.syncCalls[0].ChannelID != "canal-ñ😀" {
		t.Fatalf("sync calls = %+v", adapter.syncCalls)
	}

	_, err = service.Set(context.Background(), "command", "canal-ñ😀", "!discord", false, floatPtr(60))
	if err != nil {
		t.Fatalf("extend error = %v", err)
	}
	stored = adapter.docs["cmd1"]
	if stored.Availability.PreviousEnabled != true {
		t.Fatalf("extend lost previousEnabled: %+v", stored.Availability)
	}
	if stored.Availability.Token == firstToken {
		t.Fatal("extend reused token")
	}

	result, err = service.Set(context.Background(), "command", "canal-ñ😀", "!discord", false, nil)
	if err != nil {
		t.Fatalf("cancel error = %v", err)
	}
	if result.Changed {
		t.Fatalf("same-value permanent set reported changed: %+v", result)
	}
	if adapter.docs["cmd1"].Availability != nil {
		t.Fatalf("permanent set left availability: %+v", adapter.docs["cmd1"].Availability)
	}

	result, err = service.Set(context.Background(), "command", "canal-ñ😀", "!discord", true, nil)
	if err != nil {
		t.Fatalf("enable error = %v", err)
	}
	if !result.Changed || !adapter.docs["cmd1"].Enabled {
		t.Fatalf("enable result = %+v doc=%+v", result, adapter.docs["cmd1"])
	}
}

func TestAvailabilitySetRetriesConcurrentChangesAndRejectsNonTwitch(t *testing.T) {
	adapter := newFakeAvailabilityAdapter("command", "enabled")
	document := &AvailabilityDocument{ID: "id1", IDString: "id1", ChannelID: "chan", Enabled: true, EnabledRaw: true}
	adapter.docs["id1"] = document
	adapter.resolveFn = func(context.Context, string, string) (*AvailabilityDocument, error) {
		return cloneAvailabilityDocument(adapter.docs["id1"]), nil
	}
	adapter.setStateResults = []bool{false, true}
	service, _ := newAvailabilityTestService(adapter)
	if _, err := service.Set(context.Background(), "command", "chan", "name", false, nil); err != nil {
		t.Fatalf("retry Set error = %v", err)
	}
	if adapter.resolveCalls != 2 {
		t.Fatalf("resolve calls = %d, want 2", adapter.resolveCalls)
	}
	adapter2 := newFakeAvailabilityAdapter("command", "enabled")
	adapter2.resolveFn = adapter.resolveFn
	adapter2.setStateResults = []bool{false, false, false, false, false}
	service2, _ := newAvailabilityTestService(adapter2)
	if _, err := service2.Set(context.Background(), "command", "chan", "name", false, nil); err == nil || err.Error() != "Target changed concurrently; please try again" {
		t.Fatalf("exhausted error = %v", err)
	}

	redemption := newFakeAvailabilityAdapter("redemption", "isEnabled")
	redemption.resolveFn = func(context.Context, string, string) (*AvailabilityDocument, error) {
		return &AvailabilityDocument{ID: "r1", IDString: "r1", ChannelID: "chan", CreatedFor: "kick", Enabled: true, EnabledRaw: true}, nil
	}
	service3, _ := newAvailabilityTestService(redemption)
	if _, err := service3.Set(context.Background(), "redemption", "chan", "Reward", false, nil); err == nil || err.Error() != "Only Twitch redemptions are supported" {
		t.Fatalf("non-twitch error = %v", err)
	}
	if len(redemption.setStates) != 0 {
		t.Fatalf("non-twitch redemption was written: %d", len(redemption.setStates))
	}
}

func TestAvailabilitySetPersistsSyncFailureAndRetryDeadline(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	adapter := newFakeAvailabilityAdapter("redemption", "isEnabled")
	document := &AvailabilityDocument{ID: "r1", IDString: "r1", ChannelID: "chan", RewardID: "r1", CreatedFor: "twitch", Enabled: true, EnabledRaw: true}
	adapter.docs["r1"] = document
	adapter.resolveFn = func(context.Context, string, string) (*AvailabilityDocument, error) {
		return cloneAvailabilityDocument(adapter.docs["r1"]), nil
	}
	adapter.syncFn = func(context.Context, *AvailabilityDocument) error {
		return errors.New("Fixture Twitch failure ñ😀")
	}
	service, _ := newAvailabilityTestService(adapter)
	_, err := service.Set(context.Background(), "redemption", "chan", "Reward", false, floatPtr(60))
	if err == nil || err.Error() != "State saved; synchronization will retry automatically: Fixture Twitch failure ñ😀" {
		t.Fatalf("sync failure error = %v", err)
	}
	stored := adapter.docs["r1"]
	if stored.Availability == nil || !stored.Availability.Pending {
		t.Fatalf("sync failure state = %+v", stored.Availability)
	}
	if !stored.Availability.NextAt.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("retry deadline = %v, want +30s", stored.Availability.NextAt)
	}
	if stored.Enabled || stored.EnabledRaw != false {
		t.Fatalf("desired state not persisted: %+v", stored)
	}

	adapter2 := newFakeAvailabilityAdapter("redemption", "isEnabled")
	document2 := &AvailabilityDocument{ID: "r2", IDString: "r2", ChannelID: "chan", RewardID: "r2", CreatedFor: "twitch", Enabled: true, EnabledRaw: true}
	adapter2.docs["r2"] = document2
	adapter2.resolveFn = func(context.Context, string, string) (*AvailabilityDocument, error) {
		return cloneAvailabilityDocument(adapter2.docs["r2"]), nil
	}
	adapter2.syncFn = func(context.Context, *AvailabilityDocument) error { return errors.New("falla") }
	service2, _ := newAvailabilityTestService(adapter2)
	_, _ = service2.Set(context.Background(), "redemption", "chan", "Reward", false, floatPtr(10))
	if !adapter2.docs["r2"].Availability.NextAt.Equal(now.Add(10 * time.Second)) {
		t.Fatalf("retry deadline must clamp to restoreAt: %v", adapter2.docs["r2"].Availability.NextAt)
	}
}

func TestSynchronizeAvailabilityLeaseAndRestoreOrdering(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	adapter := newFakeAvailabilityAdapter("command", "enabled")
	adapter.acquireResult = false
	service, _ := newAvailabilityTestService(adapter)
	if syncErr, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan"); syncErr != "" || err != nil {
		t.Fatalf("unlocked result = %q, %v", syncErr, err)
	}
	if len(adapter.releaseArgs) != 0 || len(adapter.renewArgs) != 0 {
		t.Fatalf("unlocked calls = %v", adapter.calls)
	}

	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.renewResult = false
	service, _ = newAvailabilityTestService(adapter)
	if syncErr, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan"); syncErr != "" || err != nil {
		t.Fatalf("lost lease result = %q, %v", syncErr, err)
	}
	if len(adapter.releaseArgs) != 1 {
		t.Fatalf("lost lease did not release: %v", adapter.calls)
	}

	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.docs["id1"] = &AvailabilityDocument{
		ID: "id1", IDString: "id1", ChannelID: "chan", Enabled: false, EnabledRaw: false,
		Availability: &AvailabilityState{
			Token: "old", TokenPresent: true, PreviousEnabled: true,
			RestoreAt: timePtr(now.Add(-time.Second)), Pending: false, NextAt: now.Add(-time.Second),
		},
	}
	service, _ = newAvailabilityTestService(adapter)
	if syncErr, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan"); syncErr != "" || err != nil {
		t.Fatalf("restore result = %q, %v", syncErr, err)
	}
	stored := adapter.docs["id1"]
	if !stored.Enabled || stored.EnabledRaw != true {
		t.Fatalf("restored enabled = %+v", stored)
	}
	if stored.Availability != nil {
		t.Fatalf("restored document left availability: %+v", stored.Availability)
	}
	if len(adapter.restoreArgs) != 1 || len(adapter.syncCalls) != 1 || adapter.syncCalls[0].Enabled != true {
		t.Fatalf("restore calls restore=%v sync=%+v", adapter.restoreArgs, adapter.syncCalls)
	}
	if len(adapter.releaseArgs) != 1 {
		t.Fatalf("restore release calls = %v", adapter.releaseArgs)
	}

	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.docs["id1"] = &AvailabilityDocument{
		ID: "id1", IDString: "id1", ChannelID: "chan", Enabled: false, EnabledRaw: false,
		Availability: &AvailabilityState{
			Token: "pending", TokenPresent: true, PreviousEnabled: true,
			RestoreAt: timePtr(now.Add(time.Minute)), Pending: false, NextAt: now.Add(time.Minute),
		},
	}
	service, _ = newAvailabilityTestService(adapter)
	if syncErr, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan"); syncErr != "" || err != nil {
		t.Fatalf("not-pending result = %q, %v", syncErr, err)
	}
	if len(adapter.syncCalls) != 0 {
		t.Fatalf("not-pending state synced: %d", len(adapter.syncCalls))
	}

	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.docs["id1"] = &AvailabilityDocument{
		ID: "id1", IDString: "id1", ChannelID: "chan", Enabled: false, EnabledRaw: false,
		Availability: &AvailabilityState{
			Token: "pending", TokenPresent: true, PreviousEnabled: true,
			Pending: true, NextAt: now,
		},
	}
	adapter.restoreNoop = true
	adapter.docs["id1"].Availability.RestoreAt = timePtr(now.Add(-time.Second))
	service, _ = newAvailabilityTestService(adapter)
	if syncErr, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan"); syncErr != "" || err != nil {
		t.Fatalf("bounded passes result = %q, %v", syncErr, err)
	}
	if len(adapter.restoreArgs) != availabilityMaxPasses {
		t.Fatalf("restore passes = %d, want %d", len(adapter.restoreArgs), availabilityMaxPasses)
	}

	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.docs["id1"] = &AvailabilityDocument{
		ID: "id1", IDString: "id1", ChannelID: "chan", Enabled: false, EnabledRaw: false,
		Availability: &AvailabilityState{Token: "pending", TokenPresent: true, Pending: true, NextAt: now},
	}
	adapter.syncFn = func(context.Context, *AvailabilityDocument) error { return errors.New("falla ñ😀") }
	service, _ = newAvailabilityTestService(adapter)
	syncErr, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan")
	if err != nil || syncErr != "falla ñ😀" {
		t.Fatalf("sync error = %q, %v", syncErr, err)
	}
	if !adapter.docs["id1"].Availability.NextAt.Equal(now.Add(availabilityRetryDuration)) {
		t.Fatalf("retry nextAt = %v", adapter.docs["id1"].Availability.NextAt)
	}

	releaseErr := errors.New("release ñ😀")
	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.docs["id1"] = &AvailabilityDocument{
		ID: "id1", IDString: "id1", ChannelID: "chan", Enabled: false, EnabledRaw: false,
		Availability: &AvailabilityState{Token: "pending", TokenPresent: true, Pending: true, NextAt: now},
	}
	adapter.releaseErr = releaseErr
	service, _ = newAvailabilityTestService(adapter)
	if _, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan"); !errors.Is(err, releaseErr) {
		t.Fatalf("release error = %v", err)
	}

	acquireErr := errors.New("mongo ñ")
	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.acquireErr = acquireErr
	service, _ = newAvailabilityTestService(adapter)
	if _, err := service.SynchronizeAvailability(ctx, adapter, "id1", "chan"); !errors.Is(err, acquireErr) {
		t.Fatalf("acquire error = %v", err)
	}
}

func timePtr(value time.Time) *time.Time {
	return &value
}

func TestAvailabilityRecoverProcessesDueBatchesAndLogsFailures(t *testing.T) {
	ctx := context.Background()
	adapter := newFakeAvailabilityAdapter("command", "enabled")
	adapter.findDueErr = errors.New("find due ñ")
	service, _ := newAvailabilityTestService(adapter)
	if err := service.Recover(ctx); !errors.Is(err, adapter.findDueErr) {
		t.Fatalf("find due error = %v", err)
	}

	adapter = newFakeAvailabilityAdapter("command", "enabled")
	for i := 0; i < 7; i++ {
		id := "id" + string(rune('0'+i))
		adapter.due = append(adapter.due, AvailabilityDue{IDString: id, ChannelID: "chan"})
	}
	service, logs := newAvailabilityTestService(adapter)
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("Recover error = %v", err)
	}
	if len(adapter.acquireArgs) != 7 || len(adapter.releaseArgs) != 7 {
		t.Fatalf("processed acquires=%d releases=%d", len(adapter.acquireArgs), len(adapter.releaseArgs))
	}
	if len(*logs) != 0 {
		t.Fatalf("unexpected logs = %+v", *logs)
	}

	adapter = newFakeAvailabilityAdapter("command", "enabled")
	adapter.docs["id1"] = &AvailabilityDocument{
		ID: "id1", IDString: "id1", ChannelID: "chan-ñ", Enabled: false, EnabledRaw: false,
		Availability: &AvailabilityState{Token: "pending", TokenPresent: true, Pending: true, NextAt: time.Now()},
	}
	adapter.docs["id2"] = &AvailabilityDocument{ID: "id2", IDString: "id2", ChannelID: "chan2"}
	adapter.syncFn = func(_ context.Context, document *AvailabilityDocument) error {
		if document.IDString == "id1" {
			return errors.New("falla ñ😀")
		}
		return nil
	}
	adapter.acquireFn = func(_ context.Context, id, channelID, owner string, until, now time.Time) (bool, error) {
		if id == "id2" {
			return false, errors.New("mongo ñ")
		}
		return true, nil
	}
	adapter.due = []AvailabilityDue{
		{IDString: "id1", ChannelID: "chan-ñ"},
		{IDString: "id2", ChannelID: "chan2"},
	}
	service, logs = newAvailabilityTestService(adapter)
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("Recover with failures error = %v", err)
	}
	if len(*logs) != 2 {
		t.Fatalf("logs = %+v", *logs)
	}
	foundRetry := false
	foundRecovery := false
	for _, entry := range *logs {
		if entry.message == "Availability synchronization will retry" {
			foundRetry = true
			if entry.fields["kind"] != "command" || entry.fields["channelID"] != "chan-ñ" || entry.fields["error"] != "falla ñ😀" {
				t.Fatalf("retry log fields = %+v", entry.fields)
			}
		}
		if entry.message == "Availability recovery failed" {
			foundRecovery = true
			if entry.fields["error"] != "mongo ñ" {
				t.Fatalf("recovery log fields = %+v", entry.fields)
			}
		}
	}
	if !foundRetry || !foundRecovery {
		t.Fatalf("missing expected log entries: %+v", *logs)
	}
}

func TestAvailabilityServiceAdapterList(t *testing.T) {
	service := NewAvailabilityServiceWithAdapters(nil, []AvailabilityAdapter{
		newFakeAvailabilityAdapter("command", "enabled"),
		newFakeAvailabilityAdapter("redemption", "isEnabled"),
	})
	adapters := service.Adapters()
	if len(adapters) != 2 || adapters[0].Name() != "command" || adapters[1].Name() != "redemption" {
		t.Fatalf("adapters = %+v", adapters)
	}
	adapters[0] = nil
	if service.Adapters()[0] == nil {
		t.Fatal("Adapters returned the internal slice")
	}
	if _, err := service.GetAdapter("missing"); err == nil || err.Error() != "Unsupported availability target: missing" {
		t.Fatalf("missing adapter error = %v", err)
	}
}
