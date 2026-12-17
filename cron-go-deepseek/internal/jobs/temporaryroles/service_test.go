package temporaryroles

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
	"dimacron/internal/roles"
)

type enqueueCall struct {
	channelID string
	role      string
	username  string
	userID    string
}

type serviceLog struct {
	level     string
	message   string
	fields    map[string]any
	channelID string
}

type fakeDeps struct {
	mu sync.Mutex

	now        time.Time
	sleepCalls []time.Duration
	sleepErr   error
	sleepHook  func(context.Context, time.Duration) error

	acquireResults []bool
	acquireCalls   int
	acquireErr     error
	renewResults   []bool
	renewCalls     int
	renewErr       error
	releaseTokens  []string
	releaseErr     error

	vips         []map[string]any
	vipErr       error
	vipFindLimit int64
	moderators   []map[string]any
	modFindErr   error
	modFindLimit int64
	modFindNow   time.Time
	deletedVips  []any
	deletedMods  []any
	deleteVipErr error
	deleteModErr error

	removeVipFn func(context.Context, string, string) roles.RemovalResult
	removeModFn func(context.Context, string, string) roles.RemovalResult

	enqueueFn  func(context.Context, string, string, string, string) error
	enqueued   []enqueueCall
	flushErr   map[string]error
	flushCalls []string
	liveMap    map[string]bool
	liveErr    map[string]error
	liveCalls  []string
	logs       []serviceLog
}

func newFakeDeps(now time.Time) *fakeDeps {
	return &fakeDeps{
		now:      now,
		liveMap:  map[string]bool{},
		liveErr:  map[string]error{},
		flushErr: map[string]error{},
	}
}

func (d *fakeDeps) Now() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.now
}

func (d *fakeDeps) Sleep(ctx context.Context, duration time.Duration) error {
	d.mu.Lock()
	d.sleepCalls = append(d.sleepCalls, duration)
	err := d.sleepErr
	hook := d.sleepHook
	d.mu.Unlock()
	if hook != nil {
		return hook(ctx, duration)
	}
	return err
}

func (d *fakeDeps) AcquireLock(_ context.Context, token string, ttl time.Duration) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	index := d.acquireCalls
	d.acquireCalls++
	if d.acquireErr != nil {
		return false, d.acquireErr
	}
	if index < len(d.acquireResults) {
		return d.acquireResults[index], nil
	}
	return true, nil
}

func (d *fakeDeps) RenewLock(_ context.Context, token string, ttl time.Duration) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	index := d.renewCalls
	d.renewCalls++
	if d.renewErr != nil {
		return false, d.renewErr
	}
	if index < len(d.renewResults) {
		return d.renewResults[index], nil
	}
	return true, nil
}

func (d *fakeDeps) ReleaseLock(_ context.Context, token string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.releaseTokens = append(d.releaseTokens, token)
	return d.releaseErr
}

func (d *fakeDeps) FindExpiringVips(_ context.Context, limit int64) ([]map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.vipFindLimit = limit
	if d.vipErr != nil {
		return nil, d.vipErr
	}
	return append([]map[string]any(nil), d.vips...), nil
}

func (d *fakeDeps) DeleteVip(_ context.Context, id any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.deleteVipErr != nil {
		return d.deleteVipErr
	}
	d.deletedVips = append(d.deletedVips, id)
	return nil
}

func (d *fakeDeps) FindExpiringModerators(_ context.Context, now time.Time, limit int64) ([]map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.modFindLimit = limit
	d.modFindNow = now
	if d.modFindErr != nil {
		return nil, d.modFindErr
	}
	return append([]map[string]any(nil), d.moderators...), nil
}

func (d *fakeDeps) DeleteModerator(_ context.Context, id any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.deleteModErr != nil {
		return d.deleteModErr
	}
	d.deletedMods = append(d.deletedMods, id)
	return nil
}

func (d *fakeDeps) RemoveVIP(ctx context.Context, channelID, userID string) roles.RemovalResult {
	d.mu.Lock()
	fn := d.removeVipFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, channelID, userID)
	}
	return roles.RemovalResult{Error: false, Message: "Success", Status: 200}
}

func (d *fakeDeps) RemoveModerator(ctx context.Context, channelID, userID string) roles.RemovalResult {
	d.mu.Lock()
	fn := d.removeModFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, channelID, userID)
	}
	return roles.RemovalResult{Error: false, Message: "Moderator removed", Status: 200, Type: "success"}
}

func (d *fakeDeps) EnqueueAnnouncement(ctx context.Context, channelID, role, username, userID string) error {
	d.mu.Lock()
	d.enqueued = append(d.enqueued, enqueueCall{channelID: channelID, role: role, username: username, userID: userID})
	fn := d.enqueueFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, channelID, role, username, userID)
	}
	return nil
}

func (d *fakeDeps) FlushAnnouncements(_ context.Context, channelID string) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.flushCalls = append(d.flushCalls, channelID)
	if err := d.flushErr[channelID]; err != nil {
		return 0, err
	}
	return 1, nil
}

func (d *fakeDeps) LiveStatus(_ context.Context, channelID string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.liveCalls = append(d.liveCalls, channelID)
	if err := d.liveErr[channelID]; err != nil {
		return false, err
	}
	return d.liveMap[channelID], nil
}

func (d *fakeDeps) Log(_ context.Context, level, message string, fields map[string]any, channelID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	d.logs = append(d.logs, serviceLog{level: level, message: message, fields: copied, channelID: channelID})
}

func (d *fakeDeps) snapshot() fakeSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fakeSnapshot{
		acquireCalls: d.acquireCalls,
		renewCalls:   d.renewCalls,
		release:      append([]string(nil), d.releaseTokens...),
		deletedVips:  append([]any(nil), d.deletedVips...),
		deletedMods:  append([]any(nil), d.deletedMods...),
		vipLimit:     d.vipFindLimit,
		modLimit:     d.modFindLimit,
		modNow:       d.modFindNow,
		enqueued:     append([]enqueueCall(nil), d.enqueued...),
		liveCalls:    append([]string(nil), d.liveCalls...),
		flushCalls:   append([]string(nil), d.flushCalls...),
		logs:         append([]serviceLog(nil), d.logs...),
		sleepCalls:   append([]time.Duration(nil), d.sleepCalls...),
	}
}

type fakeSnapshot struct {
	acquireCalls int
	renewCalls   int
	release      []string
	deletedVips  []any
	deletedMods  []any
	vipLimit     int64
	modLimit     int64
	modNow       time.Time
	enqueued     []enqueueCall
	liveCalls    []string
	flushCalls   []string
	logs         []serviceLog
	sleepCalls   []time.Duration
}

func testConfig() Config {
	return Config{
		IntervalMS:     60000,
		BatchSize:      100,
		LockKey:        "worker:temporary-roles:lock",
		LockTTLSeconds: 900,
		LockRetryMS:    10000,
		RunOnStart:     true,
	}
}

func initializedService(t *testing.T, deps *fakeDeps, cfg Config) *Service {
	t.Helper()
	svc := NewService(deps, cfg)
	if err := svc.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return svc
}

func TestTickRemovesDueRolesEnqueuesAndFlushesOnlyLiveChannels(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.vips = []map[string]any{
		{"_id": "v1", "channelID": "chan-1", "userID": "u1", "username": "Alice", "expireTimestamp": now.Add(-time.Second)},
		{"_id": "v2", "channelID": "chan-1", "userID": "u2", "username": "Future", "expireTimestamp": now.Add(time.Hour)},
		{"_id": "v3", "channelID": "chan-1", "userID": "u3", "username": "NoDate"},
		{"_id": "v4", "channelID": "chan-2", "userID": "u4", "username": "Ñandú😀", "expireDate": map[string]any{"year": int32(2026), "month": int32(11), "day": int32(16)}},
	}
	deps.moderators = []map[string]any{
		{"_id": "m1", "channelID": "chan-1", "userID": "u5", "username": "Mod😀", "expireTimestamp": now.Add(-time.Minute)},
	}
	deps.liveMap["chan-1"] = true
	deps.liveMap["chan-2"] = false
	svc := initializedService(t, deps, testConfig())
	result, err := svc.Tick(context.Background(), "startup")
	if err != nil {
		t.Fatalf("Tick error: %v", err)
	}
	if result.RemovedVips != 2 || result.RemovedModerators != 1 || result.Events != 3 {
		t.Fatalf("result = %+v", result)
	}
	snap := deps.snapshot()
	if len(snap.deletedVips) != 2 || snap.deletedVips[0] != "v1" || snap.deletedVips[1] != "v4" {
		t.Fatalf("deletedVips = %v", snap.deletedVips)
	}
	if len(snap.deletedMods) != 1 || snap.deletedMods[0] != "m1" {
		t.Fatalf("deletedMods = %v", snap.deletedMods)
	}
	if snap.vipLimit != 100 || snap.modLimit != 100 || !snap.modNow.Equal(now) {
		t.Fatalf("limits = %d/%d now=%s", snap.vipLimit, snap.modLimit, snap.modNow)
	}
	wantEnqueued := []enqueueCall{
		{channelID: "chan-1", role: roles.RoleVIP, username: "Alice", userID: "u1"},
		{channelID: "chan-2", role: roles.RoleVIP, username: "Ñandú😀", userID: "u4"},
		{channelID: "chan-1", role: roles.RoleModerator, username: "Mod😀", userID: "u5"},
	}
	if len(snap.enqueued) != len(wantEnqueued) {
		t.Fatalf("enqueued = %+v", snap.enqueued)
	}
	for index := range wantEnqueued {
		if snap.enqueued[index] != wantEnqueued[index] {
			t.Fatalf("enqueued[%d] = %+v, want %+v", index, snap.enqueued[index], wantEnqueued[index])
		}
	}
	if strings.Join(snap.liveCalls, ",") != "chan-1,chan-2" || strings.Join(snap.flushCalls, ",") != "chan-1" {
		t.Fatalf("liveCalls=%v flushCalls=%v", snap.liveCalls, snap.flushCalls)
	}
	if len(snap.logs) != 1 || snap.logs[0].level != platform.LogLevelInfo ||
		snap.logs[0].message != "Processed expired temporary roles" {
		t.Fatalf("logs = %+v", snap.logs)
	}
	fields := snap.logs[0].fields
	if fields["reason"] != "startup" || fields["removedVips"] != 2 ||
		fields["removedModerators"] != 1 || fields["durationMs"] != int64(0) {
		t.Fatalf("info fields = %+v", fields)
	}
}

func TestTickHandlesDefinitiveAndRetryableRemovalErrors(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.vips = []map[string]any{
		{"_id": "v1", "channelID": "chan-1", "userID": "u1", "username": "Gone", "expireTimestamp": now.Add(-time.Second)},
		{"_id": "v2", "channelID": "chan-2", "userID": "u2", "username": "Retry", "expireTimestamp": now.Add(-time.Second)},
	}
	deps.moderators = []map[string]any{
		{"_id": "m1", "channelID": "chan-1", "userID": "u3", "username": "ModGone", "expireTimestamp": now.Add(-time.Second)},
		{"_id": "m2", "channelID": "chan-3", "userID": "u4", "username": "ModRetry", "expireTimestamp": now.Add(-time.Second)},
	}
	deps.removeVipFn = func(_ context.Context, channelID, userID string) roles.RemovalResult {
		if userID == "u1" {
			return roles.RemovalResult{Error: true, Message: "The user is not a VIP of the channel", Status: 400, Type: "Bad Request"}
		}
		return roles.RemovalResult{Error: true, Message: "Service unavailable 😀", Status: 503, Type: "Unavailable"}
	}
	deps.removeModFn = func(_ context.Context, channelID, userID string) roles.RemovalResult {
		if userID == "u3" {
			return roles.RemovalResult{Error: true, Message: "does not have moderator permissions", Status: 400, Type: "Bad Request"}
		}
		return roles.RemovalResult{Error: true, Message: "internal", Status: 500, Type: "error"}
	}
	svc := initializedService(t, deps, testConfig())
	result, err := svc.Tick(context.Background(), "interval")
	if err != nil {
		t.Fatalf("Tick error: %v", err)
	}
	if result.RemovedVips != 1 || result.RemovedModerators != 1 || result.Events != 2 {
		t.Fatalf("result = %+v", result)
	}
	snap := deps.snapshot()
	if len(snap.deletedVips) != 1 || snap.deletedVips[0] != "v1" ||
		len(snap.deletedMods) != 1 || snap.deletedMods[0] != "m1" {
		t.Fatalf("deleted vips=%v mods=%v", snap.deletedVips, snap.deletedMods)
	}
	if len(snap.enqueued) != 2 || snap.enqueued[0].username != "Gone" || snap.enqueued[1].username != "ModGone" {
		t.Fatalf("enqueued = %+v", snap.enqueued)
	}
	warnByChannel := map[string]serviceLog{}
	for _, entry := range snap.logs {
		if entry.level == platform.LogLevelWarn {
			warnByChannel[entry.channelID] = entry
		}
	}
	if len(warnByChannel) != 2 {
		t.Fatalf("warn logs = %+v", snap.logs)
	}
	vipWarn := warnByChannel["chan-2"]
	if vipWarn.message != "Failed removing expired VIP role; will retry" ||
		vipWarn.fields["channelID"] != "chan-2" || vipWarn.fields["userID"] != "u2" ||
		vipWarn.fields["errorMessage"] != "Service unavailable 😀" ||
		vipWarn.fields["status"] != 503 || vipWarn.fields["type"] != "Unavailable" {
		t.Fatalf("vip warn = %+v", vipWarn)
	}
	modWarn := warnByChannel["chan-3"]
	if modWarn.message != "Failed removing expired moderator role; will retry" ||
		modWarn.fields["errorMessage"] != "internal" || modWarn.fields["status"] != 500 {
		t.Fatalf("mod warn = %+v", modWarn)
	}
}

func TestTickIsolatesFlushErrorsAndStopsOnEnqueueOrLiveErrors(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("flush errors isolated per live channel", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.vips = []map[string]any{
			{"_id": "v1", "channelID": "chan-1", "userID": "u1", "username": "Alice", "expireTimestamp": now.Add(-time.Second)},
		}
		deps.moderators = []map[string]any{
			{"_id": "m1", "channelID": "chan-2", "userID": "u2", "username": "Bob", "expireTimestamp": now.Add(-time.Second)},
		}
		deps.liveMap["chan-1"] = true
		deps.liveMap["chan-2"] = true
		deps.flushErr["chan-1"] = errors.New("chat down 😀")
		svc := initializedService(t, deps, testConfig())
		if _, err := svc.Tick(context.Background(), "interval"); err != nil {
			t.Fatalf("Tick error: %v", err)
		}
		snap := deps.snapshot()
		if strings.Join(snap.flushCalls, ",") != "chan-1,chan-2" {
			t.Fatalf("flushCalls = %v", snap.flushCalls)
		}
		var warn *serviceLog
		var info *serviceLog
		for index := range snap.logs {
			switch snap.logs[index].message {
			case "Failed flushing pending role removal announcements for live channel":
				warn = &snap.logs[index]
			case "Processed expired temporary roles":
				info = &snap.logs[index]
			}
		}
		if warn == nil || warn.level != platform.LogLevelWarn || warn.channelID != "chan-1" ||
			warn.fields["error"] != "chat down 😀" {
			t.Fatalf("warn = %+v logs=%+v", warn, snap.logs)
		}
		if info == nil {
			t.Fatalf("expected processed info log after isolated flush failure")
		}
	})
	t.Run("enqueue error stops tick", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.vips = []map[string]any{
			{"_id": "v1", "channelID": "chan-1", "userID": "u1", "username": "Alice", "expireTimestamp": now.Add(-time.Second)},
		}
		deps.enqueueFn = func(context.Context, string, string, string, string) error {
			return errors.New("redis write failed 😀")
		}
		svc := initializedService(t, deps, testConfig())
		_, err := svc.Tick(context.Background(), "startup")
		if err == nil || err.Error() != "redis write failed 😀" {
			t.Fatalf("error = %v", err)
		}
		snap := deps.snapshot()
		if len(snap.liveCalls) != 0 || len(snap.flushCalls) != 0 || len(snap.logs) != 0 {
			t.Fatalf("tick continued after enqueue failure: live=%v flush=%v logs=%v", snap.liveCalls, snap.flushCalls, snap.logs)
		}
	})
	t.Run("live status error stops tick", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.vips = []map[string]any{
			{"_id": "v1", "channelID": "chan-1", "userID": "u1", "username": "Alice", "expireTimestamp": now.Add(-time.Second)},
		}
		deps.liveErr["chan-1"] = errors.New("live cache down 😀")
		svc := initializedService(t, deps, testConfig())
		_, err := svc.Tick(context.Background(), "interval")
		if err == nil || err.Error() != "live cache down 😀" {
			t.Fatalf("error = %v", err)
		}
		if len(deps.snapshot().flushCalls) != 0 {
			t.Fatalf("flush should not run after live status error")
		}
	})
}

func TestTickLockAndDependencyErrors(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("renew false is lock lost", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.renewResults = []bool{false}
		svc := initializedService(t, deps, testConfig())
		_, err := svc.Tick(context.Background(), "interval")
		if !errors.Is(err, errWorkerLockLost) {
			t.Fatalf("error = %v", err)
		}
		if len(deps.snapshot().logs) != 0 {
			t.Fatalf("unexpected logs")
		}
	})
	t.Run("renew error propagates", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.renewErr = errors.New("cache unavailable")
		svc := initializedService(t, deps, testConfig())
		// initializedService called Initialize only (no renew); Tick renew fails.
		_, err := svc.Tick(context.Background(), "interval")
		if err == nil || err.Error() != "cache unavailable" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("find errors return without announcements", func(t *testing.T) {
		for _, which := range []string{"vip", "mod"} {
			deps := newFakeDeps(now)
			if which == "vip" {
				deps.vipErr = errors.New("vip find exploded")
				deps.vips = []map[string]any{{"_id": "v1", "channelID": "c", "userID": "u", "username": "a", "expireTimestamp": now.Add(-time.Second)}}
			} else {
				deps.modFindErr = errors.New("mod find exploded")
				deps.moderators = []map[string]any{{"_id": "m1", "channelID": "c", "userID": "u", "username": "a", "expireTimestamp": now.Add(-time.Second)}}
			}
			svc := initializedService(t, deps, testConfig())
			if _, err := svc.Tick(context.Background(), "interval"); err == nil {
				t.Fatalf("%s expected error", which)
			}
			snap := deps.snapshot()
			if len(snap.enqueued) != 0 || len(snap.liveCalls) != 0 || len(snap.logs) != 0 {
				t.Fatalf("%s continued past find error: %+v", which, snap)
			}
		}
	})
	t.Run("delete error returns without announcements", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.vips = []map[string]any{{"_id": "v1", "channelID": "c", "userID": "u", "username": "a", "expireTimestamp": now.Add(-time.Second)}}
		deps.deleteVipErr = errors.New("delete failed")
		svc := initializedService(t, deps, testConfig())
		if _, err := svc.Tick(context.Background(), "startup"); err == nil || err.Error() != "delete failed" {
			t.Fatalf("error = %v", err)
		}
		if len(deps.snapshot().enqueued) != 0 {
			t.Fatalf("announcement enqueued after delete failure")
		}
	})
}

func TestPassStartupOnceAndIntervalPolicy(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("run once runs one tick and propagates errors", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.vipErr = errors.New("startup boom")
		cfg := testConfig()
		cfg.RunOnce = true
		cfg.RunOnStart = false
		svc := initializedService(t, deps, cfg)
		_, err := svc.Pass(context.Background())
		if err == nil || err.Error() != "startup boom" {
			t.Fatalf("error = %v", err)
		}
		if deps.snapshot().renewCalls != 1 {
			t.Fatalf("renew calls = %d, want 1", deps.snapshot().renewCalls)
		}
	})
	t.Run("run on start false skips first pass", func(t *testing.T) {
		deps := newFakeDeps(now)
		cfg := testConfig()
		cfg.RunOnStart = false
		svc := initializedService(t, deps, cfg)
		result, err := svc.Pass(context.Background())
		if err != nil || result.Events != 0 {
			t.Fatalf("first pass = %+v err=%v", result, err)
		}
		if deps.snapshot().renewCalls != 0 {
			t.Fatalf("first skipped pass should not tick")
		}
		if delay := svc.Delay(platform.Outcome{}, nil); delay != 60*time.Second {
			t.Fatalf("delay = %s", delay)
		}
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatalf("second pass error: %v", err)
		}
		if deps.snapshot().renewCalls != 1 {
			t.Fatalf("second pass renew calls = %d, want 1", deps.snapshot().renewCalls)
		}
	})
	t.Run("run on start true runs startup tick and propagates error", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.vipErr = errors.New("startup tick failed")
		svc := initializedService(t, deps, testConfig())
		if _, err := svc.Pass(context.Background()); err == nil || err.Error() != "startup tick failed" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("interval error is logged and continues when lock valid", func(t *testing.T) {
		deps := newFakeDeps(now)
		cfg := testConfig()
		cfg.RunOnStart = false
		svc := initializedService(t, deps, cfg)
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatalf("first pass: %v", err)
		}
		deps.vipErr = errors.New("transient db error 😀")
		result, err := svc.Pass(context.Background())
		if err != nil || result.Events != 0 {
			t.Fatalf("interval pass = %+v err=%v", result, err)
		}
		snap := deps.snapshot()
		if snap.renewCalls != 2 {
			t.Fatalf("renew calls = %d, want tick renew + recheck = 2", snap.renewCalls)
		}
		if len(snap.logs) != 1 || snap.logs[0].level != platform.LogLevelError ||
			snap.logs[0].message != "Error during temporary roles worker tick" ||
			snap.logs[0].fields["error"] != "transient db error 😀" {
			t.Fatalf("logs = %+v", snap.logs)
		}
	})
	t.Run("interval lock loss logs warning and returns lock error", func(t *testing.T) {
		deps := newFakeDeps(now)
		cfg := testConfig()
		cfg.RunOnStart = false
		svc := initializedService(t, deps, cfg)
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatalf("first pass: %v", err)
		}
		// The new interval tick renews once (true) then errors during work,
		// and the catch recheck sees the lock no longer owned.
		deps.renewResults = []bool{true, false}
		deps.vipErr = errors.New("tick error")
		_, err := svc.Pass(context.Background())
		if !errors.Is(err, errWorkerLockLost) {
			t.Fatalf("error = %v, want lock lost", err)
		}
		snap := deps.snapshot()
		foundWarn := false
		for _, entry := range snap.logs {
			if entry.level == platform.LogLevelWarn &&
				entry.message == "Worker lock is no longer valid. Exiting process to avoid duplicate workers." &&
				entry.fields["lockKey"] == "worker:temporary-roles:lock" {
				foundWarn = true
			}
		}
		if !foundWarn {
			t.Fatalf("logs = %+v", snap.logs)
		}
	})
	t.Run("interval lock recheck error propagates", func(t *testing.T) {
		deps := newFakeDeps(now)
		cfg := testConfig()
		cfg.RunOnStart = false
		svc := initializedService(t, deps, cfg)
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatalf("first pass: %v", err)
		}
		// Tick itself fails before renewing? Tick starts with renew; use
		// renew error on the tick call directly.
		deps.renewErr = errors.New("redis down")
		if _, err := svc.Pass(context.Background()); err == nil || err.Error() != "redis down" {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestInitializeAndReleaseLock(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("retries until acquired", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.acquireResults = []bool{false, false, true}
		cfg := testConfig()
		svc := NewService(deps, cfg)
		if err := svc.Initialize(context.Background()); err != nil {
			t.Fatalf("Initialize error: %v", err)
		}
		snap := deps.snapshot()
		if snap.acquireCalls != 3 || len(snap.sleepCalls) != 2 || snap.sleepCalls[0] != 10*time.Second {
			t.Fatalf("acquire=%d sleeps=%v", snap.acquireCalls, snap.sleepCalls)
		}
		if len(snap.logs) != 2 || snap.logs[0].level != platform.LogLevelWarn ||
			snap.logs[0].message != "Another temporary roles worker is active. Waiting for lock." ||
			snap.logs[0].fields["lockKey"] != "worker:temporary-roles:lock" ||
			snap.logs[0].fields["retryInMs"] != int64(10000) {
			t.Fatalf("logs = %+v", snap.logs)
		}
		if !svc.HasLock() {
			t.Fatalf("expected lock")
		}
		if err := svc.Release(context.Background()); err != nil {
			t.Fatalf("Release error: %v", err)
		}
		if svc.HasLock() || len(deps.snapshot().release) != 1 || deps.snapshot().release[0] == "" {
			t.Fatalf("release snap = %+v hasLock=%v", deps.snapshot(), svc.HasLock())
		}
		if err := svc.Release(context.Background()); err != nil || len(deps.snapshot().release) != 1 {
			t.Fatalf("second release should be a no-op")
		}
	})
	t.Run("shutdown during wait returns context error", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.acquireResults = []bool{false, true}
		deps.sleepHook = func(ctx context.Context, d time.Duration) error {
			return context.Canceled
		}
		svc := NewService(deps, testConfig())
		err := svc.Initialize(context.Background())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v", err)
		}
		if svc.HasLock() || len(deps.snapshot().release) != 0 {
			t.Fatalf("service should not hold lock after canceled wait")
		}
		if len(deps.snapshot().logs) != 1 {
			t.Fatalf("logs = %+v", deps.snapshot().logs)
		}
	})
	t.Run("acquire error propagates", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.acquireErr = errors.New("cache down")
		svc := NewService(deps, testConfig())
		if err := svc.Initialize(context.Background()); err == nil || err.Error() != "cache down" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("release error propagates", func(t *testing.T) {
		deps := newFakeDeps(now)
		svc := NewService(deps, testConfig())
		if err := svc.Initialize(context.Background()); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		deps.releaseErr = errors.New("release failed")
		if err := svc.Release(context.Background()); err == nil || err.Error() != "release failed" {
			t.Fatalf("error = %v", err)
		}
		if svc.HasLock() {
			t.Fatalf("release cleared lock state")
		}
	})
}

func TestLogInitializedUsesBaselineFields(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	svc := initializedService(t, deps, testConfig())
	svc.LogInitialized(context.Background())
	snap := deps.snapshot()
	if len(snap.logs) != 1 || snap.logs[0].level != platform.LogLevelInfo ||
		snap.logs[0].message != "Temporary roles worker initialized" {
		t.Fatalf("logs = %+v", snap.logs)
	}
	fields := snap.logs[0].fields
	if fields["intervalMs"] != int64(60000) || fields["batchSize"] != int64(100) ||
		fields["runOnStart"] != true || fields["runOnce"] != false ||
		fields["lockKey"] != "worker:temporary-roles:lock" ||
		fields["lockTtlSeconds"] != int64(900) {
		t.Fatalf("fields = %+v", fields)
	}
}

func TestRecordsLegacyVipExpiry(t *testing.T) {
	explicit := time.Date(2026, 12, 17, 5, 6, 7, 123_000_000, time.UTC)
	if got, ok := vipExpireTimestamp(map[string]any{"expireTimestamp": explicit}); !ok || !got.Equal(explicit) {
		t.Fatalf("explicit = %v ok=%v", got, ok)
	}
	legacy := map[string]any{"expireTimestamp": bson.DateTime(explicit.UnixMilli())}
	if got, ok := vipExpireTimestamp(legacy); !ok || !got.Equal(explicit) {
		t.Fatalf("bson datetime = %v ok=%v", got, ok)
	}
	dateDoc := map[string]any{"expireDate": map[string]any{"year": int32(2026), "month": int32(11), "day": int32(16)}}
	got, ok := vipExpireTimestamp(dateDoc)
	want := time.Date(2026, 12, 16, 23, 59, 59, 999_000_000, time.UTC)
	if !ok || !got.Equal(want) {
		t.Fatalf("legacy = %v ok=%v, want %v", got, ok, want)
	}
	// JS Date maps years 0..99 to 1900..1999 and normalizes overflowing days.
	got, ok = vipExpireTimestamp(map[string]any{"expireDate": map[string]any{"year": "99", "month": 0, "day": "32"}})
	want = time.Date(1999, 2, 1, 23, 59, 59, 999_000_000, time.UTC)
	if !ok || !got.Equal(want) {
		t.Fatalf("normalized = %v ok=%v, want %v", got, ok, want)
	}
	// Null converts to Number(null) === 0 and is an integer.
	got, ok = vipExpireTimestamp(map[string]any{"expireDate": map[string]any{"year": 2026.0, "month": nil, "day": 1.0}})
	if !ok || got.Year() != 2026 || got.Month() != time.January {
		t.Fatalf("null month = %v ok=%v", got, ok)
	}
	for _, invalid := range []map[string]any{
		nil,
		{},
		{"expireTimestamp": "not-a-date"},
		{"expireDate": map[string]any{"year": 2026, "month": 0}},
		{"expireDate": map[string]any{"year": 2026, "month": 0, "day": 1.5}},
		{"expireDate": map[string]any{"year": "bad", "month": 0, "day": 1}},
		{"expireDate": map[string]any{"year": 300000, "month": 0, "day": 1}},
	} {
		if got, ok := vipExpireTimestamp(invalid); ok {
			t.Fatalf("invalid %+v -> %v", invalid, got)
		}
	}
}

func TestConfigAndDryRun(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{}}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatalf("loadConfig error: %v", err)
	}
	if cfg.IntervalMS != 60000 || cfg.BatchSize != 100 ||
		cfg.LockKey != "worker:temporary-roles:lock" || cfg.LockTTLSeconds != 900 ||
		cfg.LockRetryMS != 10000 || !cfg.RunOnStart || cfg.RunOnce || cfg.DryRun {
		t.Fatalf("default cfg = %+v", cfg)
	}
	env = &platform.Env{
		Args: []string{"--once", "--dry-run"},
		Vars: platform.MapVars{
			"TEMPORARY_ROLES_INTERVAL_MS":             "1000",
			"TEMPORARY_ROLES_BATCH_SIZE":              "0",
			"TEMPORARY_ROLES_WORKER_LOCK_KEY":         "custom:lock",
			"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "5",
			"TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS":    "10",
			"TEMPORARY_ROLES_RUN_ON_START":            "false",
			"NODE_ENV":                                "production",
			"DRAGONFLY_HOST":                          "cache-host",
		},
	}
	cfg, err = loadConfig(env)
	if err != nil {
		t.Fatalf("loadConfig clamps error: %v", err)
	}
	if cfg.IntervalMS != 30000 || cfg.BatchSize != 1 || cfg.LockKey != "custom:lock" ||
		cfg.LockTTLSeconds != 120 || cfg.LockRetryMS != 2000 || cfg.RunOnStart ||
		!cfg.RunOnce || !cfg.DryRun {
		t.Fatalf("clamped cfg = %+v", cfg)
	}
	if _, err := loadConfig(&platform.Env{Vars: platform.MapVars{"TEMPORARY_ROLES_BATCH_SIZE": "abc"}}); err == nil {
		t.Fatalf("invalid batch should error")
	}
	onlyFalseIsOff := &platform.Env{Vars: platform.MapVars{"TEMPORARY_ROLES_RUN_ON_START": "False"}}
	cfgFalse, err := loadConfig(onlyFalseIsOff)
	if err != nil || !cfgFalse.RunOnStart {
		t.Fatalf("non-exact false should keep runOnStart true: %+v err=%v", cfgFalse, err)
	}

	dryEnv := &platform.Env{
		Args: []string{"--once", "--dry-run"},
		Vars: platform.MapVars{
			"TEMPORARY_ROLES_BATCH_SIZE": "7",
			"DRAGONFLY_HOST":             "x",
			"NODE_ENV":                   "production",
		},
	}
	dryCfg, err := loadConfig(dryEnv)
	if err != nil {
		t.Fatalf("loadConfig dry error: %v", err)
	}
	text := dryRunText(dryEnv, dryCfg)
	if !strings.HasPrefix(strings.TrimSpace(text), `{`) || strings.Contains(text, "\t") {
		t.Fatalf("dry run not 2-space JSON: %q", text)
	}
	if !strings.Contains(text, "\n  \"worker\": \"temporary_roles\"") {
		t.Fatalf("dry run worker/indentation = %q", text)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("dry run JSON invalid: %v", err)
	}
	if decoded["worker"] != "temporary_roles" || decoded["mode"] != "once" || decoded["dryRun"] != true {
		t.Fatalf("decoded = %+v", decoded)
	}
	flags := decoded["flags"].(map[string]any)
	if flags["RUN_ONCE"] != true || flags["RUN_ON_START"] != true || flags["DRY_RUN"] != true {
		t.Fatalf("flags = %+v", flags)
	}
	intervals := decoded["intervals"].(map[string]any)
	if intervals["INTERVAL_MS"] != float64(60000) || intervals["BATCH_SIZE"] != float64(7) ||
		intervals["LOCK_TTL_SECONDS"] != float64(900) || intervals["LOCK_RETRY_MS"] != float64(10000) {
		t.Fatalf("intervals = %+v", intervals)
	}
	keys := decoded["keys"].(map[string]any)
	if keys["LOCK_KEY"] != "worker:temporary-roles:lock" {
		t.Fatalf("keys = %+v", keys)
	}
	envd := decoded["environment"].(map[string]any)
	wantEnv := map[string]any{
		"NODE_ENV":                                "production",
		"DRAGONFLY_HOST":                          "(set)",
		"TEMPORARY_ROLES_INTERVAL_MS":             "60000 (default)",
		"TEMPORARY_ROLES_BATCH_SIZE":              "7",
		"TEMPORARY_ROLES_WORKER_LOCK_KEY":         "worker:temporary-roles:lock (default)",
		"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS": "900 (default)",
		"TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS":    "10000 (default)",
		"TEMPORARY_ROLES_RUN_ON_START":            "true (default)",
	}
	for key, want := range wantEnv {
		if envd[key] != want {
			t.Fatalf("environment[%s] = %#v, want %#v", key, envd[key], want)
		}
	}
}
