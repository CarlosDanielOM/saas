package followledger

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/ledger"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

type serviceLog struct {
	level     string
	message   string
	fields    map[string]any
	channelID string
}

type channelLockCall struct {
	key   string
	value string
	ttl   time.Duration
}

type dailyLockCall struct {
	key   string
	runID string
	ttl   time.Duration
}

type syncCall struct {
	channelID string
	opts      ledger.SyncOptions
}

type popResult struct {
	payload string
	ok      bool
	err     error
}

type fakeDeps struct {
	mu  sync.Mutex
	now time.Time

	sleeps []time.Duration
	logs   []serviceLog
	events []string

	popResults  []popResult
	popIndex    int
	popTimeouts []time.Duration
	popHook     func(ctx context.Context, timeout time.Duration) (string, bool, error)

	dailyAcquireErr error
	dailyReleaseErr error
	dailyBusy       bool
	dailyLocks      []dailyLockCall
	dailyReleases   []string

	channelAcquireErr error
	channelReleaseErr error
	channelBusy       map[string]bool
	channelLocks      []channelLockCall
	channelReleases   []string

	pushQueueErr error
	pushDeadErr  error
	clearErr     error
	pushedQueue  []string
	pushedDead   []string
	cleared      []string

	channelIDs []string
	syncFn     func(channelID string, opts ledger.SyncOptions) ledger.SyncResult
	syncCtxFn  func(ctx context.Context, channelID string, opts ledger.SyncOptions) ledger.SyncResult
	syncCalls  []syncCall

	refreshCalls int

	afterDelays []time.Duration
	timerCh     chan chan time.Time
	logHook     func(serviceLog)
}

func newFakeDeps(now time.Time) *fakeDeps {
	return &fakeDeps{now: now, channelBusy: map[string]bool{}}
}

func (d *fakeDeps) setNow(now time.Time) {
	d.mu.Lock()
	d.now = now
	d.mu.Unlock()
}

func (d *fakeDeps) Now() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.now
}

func (d *fakeDeps) After(delay time.Duration) <-chan time.Time {
	timer := make(chan time.Time, 1)
	d.mu.Lock()
	d.afterDelays = append(d.afterDelays, delay)
	notify := d.timerCh
	d.mu.Unlock()
	if notify != nil {
		select {
		case notify <- timer:
		default:
		}
	}
	return timer
}

func (d *fakeDeps) Sleep(ctx context.Context, duration time.Duration) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sleeps = append(d.sleeps, duration)
	d.now = d.now.Add(duration)
	return nil
}

func (d *fakeDeps) Log(_ context.Context, level, message string, fields map[string]any, channelID string) {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	entry := serviceLog{level: level, message: message, fields: copied, channelID: channelID}
	d.mu.Lock()
	d.logs = append(d.logs, entry)
	hook := d.logHook
	d.mu.Unlock()
	if hook != nil {
		hook(entry)
	}
}

func (d *fakeDeps) AcquireDailyLock(_ context.Context, key, runID string, ttl time.Duration) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dailyLocks = append(d.dailyLocks, dailyLockCall{key: key, runID: runID, ttl: ttl})
	if d.dailyAcquireErr != nil {
		return false, d.dailyAcquireErr
	}
	if d.dailyBusy {
		return false, nil
	}
	return true, nil
}

func (d *fakeDeps) ReleaseDailyLock(_ context.Context, key, runID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dailyReleases = append(d.dailyReleases, key+":"+runID)
	d.events = append(d.events, "daily-release:"+runID)
	return d.dailyReleaseErr
}

func (d *fakeDeps) AcquireChannelLock(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.channelLocks = append(d.channelLocks, channelLockCall{key: key, value: value, ttl: ttl})
	if d.channelAcquireErr != nil {
		return false, d.channelAcquireErr
	}
	if d.channelBusy[key] {
		return false, nil
	}
	return true, nil
}

func (d *fakeDeps) ReleaseChannelLock(_ context.Context, key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.channelReleases = append(d.channelReleases, key)
	d.events = append(d.events, "release:"+key)
	return d.channelReleaseErr
}

func (d *fakeDeps) PopJob(ctx context.Context, timeout time.Duration) (string, bool, error) {
	d.mu.Lock()
	d.popTimeouts = append(d.popTimeouts, timeout)
	hook := d.popHook
	if hook != nil {
		d.mu.Unlock()
		return hook(ctx, timeout)
	}
	if d.popIndex >= len(d.popResults) {
		d.mu.Unlock()
		return "", false, nil
	}
	result := d.popResults[d.popIndex]
	d.popIndex++
	d.mu.Unlock()
	return result.payload, result.ok, result.err
}

func (d *fakeDeps) PushQueue(_ context.Context, payload string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pushQueueErr != nil {
		return d.pushQueueErr
	}
	d.pushedQueue = append(d.pushedQueue, payload)
	return nil
}

func (d *fakeDeps) PushDeadLetter(_ context.Context, payload string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pushDeadErr != nil {
		return d.pushDeadErr
	}
	d.pushedDead = append(d.pushedDead, payload)
	return nil
}

func (d *fakeDeps) ClearDedupe(_ context.Context, dedupeKey string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cleared = append(d.cleared, dedupeKey)
	d.events = append(d.events, "clear:"+dedupeKey)
	return d.clearErr
}

func (d *fakeDeps) RefreshAccounts(_ context.Context) {
	d.mu.Lock()
	d.refreshCalls++
	d.mu.Unlock()
}

func (d *fakeDeps) ListChannelIDs(context.Context) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.channelIDs...)
}

func (d *fakeDeps) SyncChannel(ctx context.Context, channelID string, opts ledger.SyncOptions) ledger.SyncResult {
	d.mu.Lock()
	d.syncCalls = append(d.syncCalls, syncCall{channelID: channelID, opts: opts})
	d.events = append(d.events, "sync:"+channelID)
	ctxFn := d.syncCtxFn
	fn := d.syncFn
	d.mu.Unlock()
	if ctxFn != nil {
		return ctxFn(ctx, channelID, opts)
	}
	if fn != nil {
		return fn(channelID, opts)
	}
	return ledger.SyncResult{Error: false, Message: ledger.JobName, ChannelID: channelID}
}

func baseConfig() Config {
	return Config{
		LockTTLSeconds:           86400,
		LockTTL:                  24 * time.Hour,
		RequestDelayMS:           1000,
		RequestDelay:             time.Second,
		WriteBatchSize:           250,
		ChannelLockSeconds:       3600,
		ChannelLockTTL:           time.Hour,
		QueueBlockTimeoutSeconds: 5,
		QueueBlockTimeout:        5 * time.Second,
	}
}

func findServiceLog(logs []serviceLog, level, message string) (serviceLog, bool) {
	for _, entry := range logs {
		if entry.level == level && entry.message == message {
			return entry, true
		}
	}
	return serviceLog{}, false
}

func countServiceLogs(logs []serviceLog, level, message string) int {
	count := 0
	for _, entry := range logs {
		if entry.level == level && entry.message == message {
			count++
		}
	}
	return count
}

func TestInitializeSchedulerLogsAndSchedule(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 30, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	cfg := baseConfig()
	svc := NewService(deps, cfg)
	svc.Initialize(context.Background())

	if len(deps.logs) != 3 {
		t.Fatalf("logs = %+v", deps.logs)
	}
	if deps.logs[0].message != "Follow-ledger worker initialized" ||
		deps.logs[1].message != "Run-on-start is disabled. Worker will process queued jobs and wait for 00:00 UTC sweep." ||
		deps.logs[2].message != "Scheduled next daily follow-ledger sync" {
		t.Fatalf("log order = %+v", deps.logs)
	}
	init := deps.logs[0].fields
	if init["mode"] != "scheduler" || init["runOnStart"] != false ||
		init["requestDelayMs"] != int64(1000) || init["writeBatchSize"] != int64(250) ||
		init["queueBlockTimeoutSeconds"] != int64(5) || init["channelLockSeconds"] != int64(3600) {
		t.Fatalf("init fields = %#v", init)
	}
	scheduled := deps.logs[2].fields
	if scheduled["delayMs"] != int64(30*60*1000) || scheduled["nextRunAtUtc"] != "2026-12-18T00:00:00.000Z" {
		t.Fatalf("scheduled fields = %#v", scheduled)
	}
	if !svc.nextRunAt.Equal(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("nextRunAt = %s", svc.nextRunAt)
	}

	// Before midnight the pass only polls the queue.
	_, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(deps.popTimeouts) != 1 || deps.popTimeouts[0] != 5*time.Second {
		t.Fatalf("pop timeouts = %v", deps.popTimeouts)
	}
	if len(deps.dailyLocks) != 0 {
		t.Fatalf("daily ran early: %v", deps.dailyLocks)
	}
}

func waitForServiceLog(t *testing.T, logs <-chan serviceLog, level, message string) serviceLog {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case entry := <-logs:
			if entry.level == level && entry.message == message {
				return entry
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for log %s %q", level, message)
		}
	}
}

func TestStartupSweepRunsConcurrentlyWithQueueConsumer(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 30, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.channelIDs = []string{"sweep-ch"}
	logsCh := make(chan serviceLog, 64)
	deps.logHook = func(entry serviceLog) { logsCh <- entry }
	sweepStarted := make(chan struct{})
	releaseSweep := make(chan struct{})
	var sweepOnce sync.Once
	deps.syncFn = func(channelID string, _ ledger.SyncOptions) ledger.SyncResult {
		if channelID == "sweep-ch" {
			sweepOnce.Do(func() { close(sweepStarted) })
			<-releaseSweep
		}
		return ledger.SyncResult{Message: "Follow ledger sync completed", ChannelID: channelID}
	}
	deps.popResults = []popResult{{
		payload: `{"id":"job-1","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","channelID":"queue-ch","data":{"reason":"queued"},"dedupeKey":"dq"}`,
		ok:      true,
	}}
	cfg := baseConfig()
	cfg.RunOnStart = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := NewService(deps, cfg)
	svc.Initialize(ctx)

	select {
	case <-sweepStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("startup sweep did not start")
	}
	// The queue consumer stays ready while the startup sweep is in flight.
	outcome, err := svc.Pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 1 {
		t.Fatalf("queue outcome during startup sweep = %+v", outcome)
	}
	deps.mu.Lock()
	if len(deps.popTimeouts) != 1 || deps.popTimeouts[0] != 5*time.Second {
		deps.mu.Unlock()
		t.Fatalf("pop timeouts = %v", deps.popTimeouts)
	}
	sawQueue := false
	for _, call := range deps.syncCalls {
		if call.channelID == "queue-ch" {
			sawQueue = true
		}
	}
	if len(deps.syncCalls) != 2 || !sawQueue {
		deps.mu.Unlock()
		t.Fatalf("sync calls = %+v", deps.syncCalls)
	}
	deps.mu.Unlock()

	close(releaseSweep)
	finished := waitForServiceLog(t, logsCh, "info", "Daily follow-ledger sync queue finished")
	if finished.fields["processed"] != 1 || finished.fields["failed"] != 0 {
		t.Fatalf("finished fields = %#v", finished.fields)
	}
	scheduled := waitForServiceLog(t, logsCh, "info", "Scheduled next daily follow-ledger sync")
	if scheduled.fields["delayMs"] != int64(30*60*1000) ||
		scheduled.fields["nextRunAtUtc"] != "2026-12-18T00:00:00.000Z" {
		t.Fatalf("scheduled fields = %#v", scheduled.fields)
	}
	wantRunID := strconv.FormatInt(now.UnixMilli(), 10)
	deps.mu.Lock()
	dailyLocks := append([]dailyLockCall(nil), deps.dailyLocks...)
	dailyReleases := append([]string(nil), deps.dailyReleases...)
	deps.mu.Unlock()
	if len(dailyLocks) != 1 || dailyLocks[0].key != dailyLockKey ||
		dailyLocks[0].runID != wantRunID || dailyLocks[0].ttl != 24*time.Hour {
		t.Fatalf("daily lock = %+v", dailyLocks)
	}
	if !reflect.DeepEqual(dailyReleases, []string{dailyLockKey + ":" + wantRunID}) {
		t.Fatalf("daily releases = %v", dailyReleases)
	}
	cancel()
	svc.stopSchedulerAndWait()
}

func TestMidnightSweepStartsWhileQueuePopIsBlocked(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 59, 59, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.timerCh = make(chan chan time.Time, 4)
	logsCh := make(chan serviceLog, 64)
	deps.logHook = func(entry serviceLog) { logsCh <- entry }
	deps.channelIDs = []string{"midnight-ch"}

	popStarted := make(chan struct{})
	releasePop := make(chan struct{})
	var popOnce sync.Once
	deps.popHook = func(ctx context.Context, _ time.Duration) (string, bool, error) {
		popOnce.Do(func() { close(popStarted) })
		select {
		case <-releasePop:
			return "", false, nil
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := NewService(deps, baseConfig())
	svc.Initialize(ctx)

	var timer chan time.Time
	select {
	case timer = <-deps.timerCh:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not arm the midnight timer")
	}
	deps.mu.Lock()
	delays := append([]time.Duration(nil), deps.afterDelays...)
	deps.mu.Unlock()
	if len(delays) != 1 || delays[0] != time.Second {
		t.Fatalf("timer delays = %v, want [1s]", delays)
	}

	type passResult struct {
		outcome platform.Outcome
		err     error
	}
	resultCh := make(chan passResult, 1)
	go func() {
		outcome, err := svc.Pass(ctx)
		resultCh <- passResult{outcome: outcome, err: err}
	}()
	select {
	case <-popStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("queue consumer did not enter PopJob")
	}

	deps.setNow(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))
	close(timer)
	finished := waitForServiceLog(t, logsCh, "info", "Daily follow-ledger sync queue finished")
	if finished.fields["processed"] != 1 || finished.fields["failed"] != 0 {
		t.Fatalf("finished fields = %#v", finished.fields)
	}
	scheduled := waitForServiceLog(t, logsCh, "info", "Scheduled next daily follow-ledger sync")
	if scheduled.fields["delayMs"] != int64(24*time.Hour/time.Millisecond) ||
		scheduled.fields["nextRunAtUtc"] != "2026-12-19T00:00:00.000Z" {
		t.Fatalf("scheduled fields = %#v", scheduled.fields)
	}
	select {
	case res := <-resultCh:
		t.Fatalf("Pass returned before PopJob unblocked: %+v", res)
	default:
	}

	deps.mu.Lock()
	sawMidnight := false
	for _, call := range deps.syncCalls {
		if call.channelID == "midnight-ch" {
			sawMidnight = true
		}
	}
	deps.mu.Unlock()
	if !sawMidnight {
		t.Fatal("midnight sweep did not run while PopJob was blocked")
	}

	close(releasePop)
	select {
	case res := <-resultCh:
		if res.err != nil || res.outcome.Events != 0 {
			t.Fatalf("queue pass result = %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queue Pass did not return after PopJob unblocked")
	}
	outcome, err := svc.Pass(ctx)
	if err != nil || outcome.Events != 1 {
		t.Fatalf("daily outcome = %+v err=%v", outcome, err)
	}
	cancel()
	svc.stopSchedulerAndWait()
}

func TestMidnightSweepDoesNotDelayReadyQueueConsumer(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 59, 59, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.timerCh = make(chan chan time.Time, 4)
	logsCh := make(chan serviceLog, 64)
	deps.logHook = func(entry serviceLog) { logsCh <- entry }
	deps.channelIDs = []string{"sweep-mid"}
	sweepStarted := make(chan struct{})
	releaseSweep := make(chan struct{})
	var sweepOnce sync.Once
	deps.syncFn = func(channelID string, _ ledger.SyncOptions) ledger.SyncResult {
		if channelID == "sweep-mid" {
			sweepOnce.Do(func() { close(sweepStarted) })
			<-releaseSweep
		}
		return ledger.SyncResult{Message: "Follow ledger sync completed", ChannelID: channelID}
	}
	deps.popResults = []popResult{{
		payload: `{"id":"job-mid","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","channelID":"queue-mid","data":{"reason":"queued"},"dedupeKey":"dq-mid"}`,
		ok:      true,
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := NewService(deps, baseConfig())
	svc.Initialize(ctx)

	var timer chan time.Time
	select {
	case timer = <-deps.timerCh:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not arm the midnight timer")
	}
	deps.setNow(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))
	close(timer)
	select {
	case <-sweepStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("midnight sweep did not start")
	}

	outcome, err := svc.Pass(ctx)
	if err != nil || outcome.Events != 1 {
		t.Fatalf("queue outcome = %+v err=%v", outcome, err)
	}
	deps.mu.Lock()
	sawSweep, sawQueue := false, false
	for _, call := range deps.syncCalls {
		switch call.channelID {
		case "sweep-mid":
			sawSweep = true
		case "queue-mid":
			sawQueue = true
		}
	}
	deps.mu.Unlock()
	if !sawSweep || !sawQueue {
		t.Fatalf("expected concurrent sweep and queue sync calls (sweep=%v queue=%v)", sawSweep, sawQueue)
	}

	close(releaseSweep)
	waitForServiceLog(t, logsCh, "info", "Daily follow-ledger sync queue finished")
	waitForServiceLog(t, logsCh, "info", "Scheduled next daily follow-ledger sync")
	cancel()
	svc.stopSchedulerAndWait()
}

func TestSchedulerDailyFailurePropagatesAndCancelsQueueConsumer(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 59, 59, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.timerCh = make(chan chan time.Time, 4)
	deps.channelIDs = []string{"fail-ch"}
	deps.dailyReleaseErr = errors.New("daily release down")
	popStarted := make(chan struct{})
	var popOnce sync.Once
	deps.popHook = func(ctx context.Context, _ time.Duration) (string, bool, error) {
		popOnce.Do(func() { close(popStarted) })
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := NewService(deps, baseConfig())
	svc.Initialize(ctx)

	var timer chan time.Time
	select {
	case timer = <-deps.timerCh:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not arm the midnight timer")
	}
	type passResult struct {
		outcome platform.Outcome
		err     error
	}
	resultCh := make(chan passResult, 1)
	go func() {
		outcome, err := svc.Pass(ctx)
		resultCh <- passResult{outcome: outcome, err: err}
	}()
	select {
	case <-popStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("queue consumer did not enter PopJob")
	}
	deps.setNow(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))
	close(timer)
	select {
	case res := <-resultCh:
		if res.err == nil || !strings.Contains(res.err.Error(), "daily release down") {
			t.Fatalf("daily failure result = %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queue Pass did not surface the scheduler failure")
	}
	deps.mu.Lock()
	syncCalls := append([]syncCall(nil), deps.syncCalls...)
	dailyReleases := append([]string(nil), deps.dailyReleases...)
	deps.mu.Unlock()
	if len(syncCalls) != 1 || syncCalls[0].channelID != "fail-ch" {
		t.Fatalf("sync calls = %+v", syncCalls)
	}
	if len(dailyReleases) != 1 {
		t.Fatalf("daily release attempts = %v", dailyReleases)
	}
	cancel()
	svc.stopSchedulerAndWait()
}

func TestShutdownStopsSweepAndBlockedQueueAndReleasesLocks(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 30, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.channelIDs = []string{"slow-ch", "never-ch"}
	sweepStarted := make(chan struct{})
	var startedOnce sync.Once
	deps.syncCtxFn = func(ctx context.Context, channelID string, _ ledger.SyncOptions) ledger.SyncResult {
		if channelID == "slow-ch" {
			startedOnce.Do(func() { close(sweepStarted) })
			<-ctx.Done()
			return ledger.SyncResult{Error: true, Message: ctx.Err().Error(), ChannelID: channelID}
		}
		return ledger.SyncResult{Message: "Follow ledger sync completed", ChannelID: channelID}
	}
	popStarted := make(chan struct{})
	var popOnce sync.Once
	deps.popHook = func(ctx context.Context, _ time.Duration) (string, bool, error) {
		popOnce.Do(func() { close(popStarted) })
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := baseConfig()
	cfg.RunOnStart = true
	svc := NewService(deps, cfg)
	svc.Initialize(ctx)

	select {
	case <-sweepStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("startup sweep did not start")
	}
	type passResult struct {
		outcome platform.Outcome
		err     error
	}
	resultCh := make(chan passResult, 1)
	go func() {
		outcome, err := svc.Pass(ctx)
		resultCh <- passResult{outcome: outcome, err: err}
	}()
	select {
	case <-popStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("queue consumer did not enter PopJob")
	}

	cancel()
	select {
	case res := <-resultCh:
		if res.err != nil {
			t.Fatalf("graceful shutdown returned error: %v", res.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not finish")
	}
	deps.mu.Lock()
	syncCalls := append([]syncCall(nil), deps.syncCalls...)
	channelReleases := append([]string(nil), deps.channelReleases...)
	dailyReleases := append([]string(nil), deps.dailyReleases...)
	deps.mu.Unlock()
	if len(syncCalls) != 1 || syncCalls[0].channelID != "slow-ch" {
		t.Fatalf("sync calls after shutdown = %+v", syncCalls)
	}
	if !reflect.DeepEqual(channelReleases, []string{"cron:follow-ledger:running:slow-ch"}) {
		t.Fatalf("channel releases = %v", channelReleases)
	}
	if len(dailyReleases) != 1 {
		t.Fatalf("daily releases = %v", dailyReleases)
	}
}

func TestOnceInterruptedStopsSweepWithoutQueueConsumption(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.channelIDs = []string{"slow-ch", "never-ch"}
	started := make(chan struct{})
	var startedOnce sync.Once
	deps.syncCtxFn = func(ctx context.Context, channelID string, _ ledger.SyncOptions) ledger.SyncResult {
		startedOnce.Do(func() { close(started) })
		<-ctx.Done()
		return ledger.SyncResult{Error: true, Message: ctx.Err().Error(), ChannelID: channelID}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := baseConfig()
	cfg.RunOnce = true
	svc := NewService(deps, cfg)
	svc.Initialize(ctx)
	type passResult struct {
		outcome platform.Outcome
		err     error
	}
	resultCh := make(chan passResult, 1)
	go func() {
		outcome, err := svc.Pass(ctx)
		resultCh <- passResult{outcome: outcome, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("once sweep did not start")
	}
	cancel()
	var res passResult
	select {
	case res = <-resultCh:
	case <-time.After(2 * time.Second):
		t.Fatal("interrupted once sweep did not stop")
	}
	if res.err != nil || res.outcome.Events != 1 {
		t.Fatalf("interrupted once result = %+v", res)
	}
	deps.mu.Lock()
	syncCalls := append([]syncCall(nil), deps.syncCalls...)
	channelReleases := append([]string(nil), deps.channelReleases...)
	dailyReleases := append([]string(nil), deps.dailyReleases...)
	popTimeouts := append([]time.Duration(nil), deps.popTimeouts...)
	deps.mu.Unlock()
	if len(syncCalls) != 1 || syncCalls[0].channelID != "slow-ch" {
		t.Fatalf("once sync calls = %+v", syncCalls)
	}
	if !reflect.DeepEqual(channelReleases, []string{"cron:follow-ledger:running:slow-ch"}) {
		t.Fatalf("channel releases = %v", channelReleases)
	}
	if len(dailyReleases) != 1 {
		t.Fatalf("daily releases = %v", dailyReleases)
	}
	if len(popTimeouts) != 0 {
		t.Fatalf("once consumed queue: %v", popTimeouts)
	}
}

func TestOnceRunsDailyOnlyAndPerChannelFailureContinues(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.channelIDs = []string{"ch1", "ch2"}
	deps.syncFn = func(channelID string, _ ledger.SyncOptions) ledger.SyncResult {
		if channelID == "ch2" {
			return ledger.SyncResult{Error: true, Message: "provider failed", ChannelID: channelID}
		}
		return ledger.SyncResult{Error: false, Message: "Follow ledger sync completed", ChannelID: channelID}
	}
	cfg := baseConfig()
	cfg.RunOnce = true
	svc := NewService(deps, cfg)
	svc.Initialize(context.Background())
	if len(deps.logs) != 1 || deps.logs[0].message != "Follow-ledger worker initialized" ||
		deps.logs[0].fields["mode"] != "once" {
		t.Fatalf("init logs = %+v", deps.logs)
	}

	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 2 || outcome.Failed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(deps.popTimeouts) != 0 {
		t.Fatalf("once popped queue: %v", deps.popTimeouts)
	}
	if len(deps.syncCalls) != 2 || len(deps.channelReleases) != 2 {
		t.Fatalf("sync/release = %d/%d", len(deps.syncCalls), len(deps.channelReleases))
	}
	if deps.refreshCalls != 1 {
		t.Fatalf("refresh accounts calls = %d, want 1", deps.refreshCalls)
	}
	if countServiceLogs(deps.logs, "warn", "Channel follow-ledger sync failed") != 1 {
		t.Fatalf("logs = %+v", deps.logs)
	}
	if countServiceLogs(deps.logs, "info", "Daily follow-ledger sync queue finished") != 1 {
		t.Fatalf("missing finished log: %+v", deps.logs)
	}
	finished, _ := findServiceLog(deps.logs, "info", "Daily follow-ledger sync queue finished")
	if finished.fields["processed"] != 2 || finished.fields["failed"] != 1 || finished.fields["channels"] != 2 {
		t.Fatalf("finished fields = %#v", finished.fields)
	}
	if len(deps.dailyReleases) != 1 {
		t.Fatalf("daily releases = %v", deps.dailyReleases)
	}

	// Duplicate daily lock skips without listing or releasing.
	deps2 := newFakeDeps(now)
	deps2.dailyBusy = true
	deps2.channelIDs = []string{"should-not-run"}
	svc2 := NewService(deps2, cfg)
	svc2.Initialize(context.Background())
	outcome, err = svc2.Pass(context.Background())
	if err != nil || outcome.Events != 0 {
		t.Fatalf("busy outcome=%+v err=%v", outcome, err)
	}
	if len(deps2.syncCalls) != 0 || len(deps2.dailyReleases) != 0 {
		t.Fatalf("busy side effects sync=%v releases=%v", deps2.syncCalls, deps2.dailyReleases)
	}
	if countServiceLogs(deps2.logs, "warn", "Daily follow-ledger sync already running. Skipping duplicate run.") != 1 {
		t.Fatalf("busy logs = %+v", deps2.logs)
	}
}

func TestDailyChannelLocksValuesAndProgress(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 34, 56, 789000000, time.UTC)
	deps := newFakeDeps(now)
	deps.channelIDs = []string{"  ch-ñ  ", "busy"}
	deps.channelBusy[channelLockKey("busy")] = true
	deps.syncFn = func(channelID string, opts ledger.SyncOptions) ledger.SyncResult {
		if opts.BeforeFollowersRequest == nil || opts.BeforeFollowingRequest == nil {
			t.Errorf("missing pacing callbacks for %s", channelID)
		}
		return ledger.SyncResult{Error: false, Message: "Follow ledger sync completed", ChannelID: channelID}
	}
	cfg := baseConfig()
	cfg.RunOnce = true
	cfg.WriteBatchSize = 7
	svc := NewService(deps, cfg)
	svc.Initialize(context.Background())
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 1 || outcome.Failed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if deps.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", deps.refreshCalls)
	}
	if len(deps.channelLocks) != 2 {
		t.Fatalf("channel locks = %+v", deps.channelLocks)
	}
	first := deps.channelLocks[0]
	if first.key != "cron:follow-ledger:running:ch-ñ" || first.ttl != time.Hour {
		t.Fatalf("first lock = %+v", first)
	}
	if first.value != `{"reason":"daily_utc_sweep","at":"2026-12-17T12:34:56.789Z"}` {
		t.Fatalf("lock value = %s", first.value)
	}
	if len(deps.syncCalls) != 1 || deps.syncCalls[0].channelID != "ch-ñ" ||
		deps.syncCalls[0].opts.WriteBatchSize != 7 {
		t.Fatalf("sync calls = %+v", deps.syncCalls)
	}
	if !reflect.DeepEqual(deps.channelReleases, []string{"cron:follow-ledger:running:ch-ñ"}) {
		t.Fatalf("channel releases = %v", deps.channelReleases)
	}
	skip, ok := findServiceLog(deps.logs, "warn", "Skipping daily follow-ledger sync because channel lock is busy")
	if !ok || skip.channelID != "busy" || skip.fields["channelID"] != "busy" {
		t.Fatalf("skip log = %+v ok=%v", skip, ok)
	}
	completed, ok := findServiceLog(deps.logs, "info", "Channel follow-ledger sync completed")
	if !ok || completed.channelID != "ch-ñ" || completed.fields["progress"] != "1/2" {
		t.Fatalf("completed log = %+v", completed)
	}
	starting, _ := findServiceLog(deps.logs, "info", "Starting daily follow-ledger sync queue")
	if starting.fields["channels"] != 2 || starting.fields["requestDelayMs"] != int64(1000) || starting.fields["writeBatchSize"] != int64(7) {
		t.Fatalf("starting fields = %#v", starting.fields)
	}
	finished, _ := findServiceLog(deps.logs, "info", "Daily follow-ledger sync queue finished")
	if finished.fields["processed"] != 1 || finished.fields["failed"] != 0 || finished.fields["channels"] != 2 {
		t.Fatalf("finished fields = %#v", finished.fields)
	}
	if len(deps.dailyReleases) != 1 || deps.dailyLocks[0].runID != strconv.FormatInt(now.UnixMilli(), 10) {
		t.Fatalf("daily = %+v / %v", deps.dailyLocks, deps.dailyReleases)
	}
}

func TestDailyUnexpectedErrorsAndRelease(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cfg := baseConfig()
	cfg.RunOnce = true
	t.Run("channel release stops loop and still releases daily", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.channelIDs = []string{"a", "b"}
		deps.channelReleaseErr = errors.New("channel release down")
		svc := NewService(deps, cfg)
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 1 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if len(deps.syncCalls) != 1 {
			t.Fatalf("sync calls = %d, want 1", len(deps.syncCalls))
		}
		if countServiceLogs(deps.logs, "error", "Unexpected error during daily follow-ledger sync") != 1 {
			t.Fatalf("logs = %+v", deps.logs)
		}
		if countServiceLogs(deps.logs, "info", "Daily follow-ledger sync queue finished") != 0 {
			t.Fatalf("unexpected finished log: %+v", deps.logs)
		}
		if len(deps.dailyReleases) != 1 {
			t.Fatalf("daily releases = %v", deps.dailyReleases)
		}
	})
	t.Run("channel lock acquire error caught", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.channelIDs = []string{"a"}
		deps.channelAcquireErr = errors.New("lock store down")
		svc := NewService(deps, cfg)
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if len(deps.syncCalls) != 0 || len(deps.dailyReleases) != 1 {
			t.Fatalf("side effects sync=%d releases=%d", len(deps.syncCalls), len(deps.dailyReleases))
		}
		if countServiceLogs(deps.logs, "error", "Unexpected error during daily follow-ledger sync") != 1 {
			t.Fatalf("logs = %+v", deps.logs)
		}
	})
	t.Run("daily acquire error returned", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.dailyAcquireErr = errors.New("redis down")
		svc := NewService(deps, cfg)
		svc.Initialize(context.Background())
		_, err := svc.Pass(context.Background())
		if err == nil || !strings.Contains(err.Error(), "redis down") {
			t.Fatalf("err = %v", err)
		}
		if len(deps.dailyReleases) != 0 {
			t.Fatalf("released after failed acquire: %v", deps.dailyReleases)
		}
	})
	t.Run("daily release error returned", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.dailyReleaseErr = errors.New("release down")
		svc := NewService(deps, cfg)
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err == nil || !strings.Contains(err.Error(), "release down") || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if svc.Delay(outcome, err) != time.Second {
			t.Fatalf("delay = %s", svc.Delay(outcome, err))
		}
	})
}

func TestQueueDiscardAndDeadLetter(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("invalid payload discarded", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.popResults = []popResult{{payload: "{broken", ok: true}}
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		entry, ok := findServiceLog(deps.logs, "warn", "Discarding invalid cron queue payload")
		if !ok || entry.fields["raw"] != "{broken" {
			t.Fatalf("log = %+v ok=%v", entry, ok)
		}
		if len(deps.channelLocks) != 0 || len(deps.cleared) != 0 || len(deps.pushedDead) != 0 {
			t.Fatalf("side effects = %+v %+v %+v", deps.channelLocks, deps.cleared, deps.pushedDead)
		}
	})
	t.Run("unsupported job dead-lettered and dedupe cleared", func(t *testing.T) {
		deps := newFakeDeps(now)
		raw := `{"id":"job-9","job":"other-job","requestedAt":"2026-01-01T00:00:00.000Z","channelID":" ch ","dedupeKey":"cron:jobs:dedupe:other"}`
		deps.popResults = []popResult{{payload: raw, ok: true}}
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if len(deps.pushedDead) != 1 || deps.pushedDead[0] != `{"id":"job-9","job":"other-job","requestedAt":"2026-01-01T00:00:00.000Z","channelID":"ch","dedupeKey":"cron:jobs:dedupe:other"}` {
			t.Fatalf("dead letters = %q", deps.pushedDead)
		}
		if !reflect.DeepEqual(deps.cleared, []string{"cron:jobs:dedupe:other"}) {
			t.Fatalf("cleared = %v", deps.cleared)
		}
		entry, ok := findServiceLog(deps.logs, "info", "Moved unsupported cron job to dead-letter queue")
		if !ok || entry.fields["job"] != "other-job" || entry.fields["jobID"] != "job-9" {
			t.Fatalf("log = %+v ok=%v", entry, ok)
		}
		if len(deps.channelLocks) != 0 || len(deps.syncCalls) != 0 {
			t.Fatalf("unexpected lock/sync")
		}
	})
	t.Run("missing channel discarded and dedupe cleared", func(t *testing.T) {
		deps := newFakeDeps(now)
		raw := `{"id":"job-10","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","channelID":"   ","data":{"reason":"x","type":"follow-ledger-sync"},"dedupeKey":"cron:jobs:dedupe:follow-ledger-sync:x"}`
		deps.popResults = []popResult{{payload: raw, ok: true}}
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if !reflect.DeepEqual(deps.cleared, []string{"cron:jobs:dedupe:follow-ledger-sync:x"}) {
			t.Fatalf("cleared = %v", deps.cleared)
		}
		entry, ok := findServiceLog(deps.logs, "warn", "Discarding follow-ledger cron job without channel ID")
		if !ok {
			t.Fatalf("logs = %+v", deps.logs)
		}
		jobMap, _ := entry.fields["job"].(map[string]any)
		if jobMap["id"] != "job-10" || jobMap["job"] != "follow-ledger-sync" {
			t.Fatalf("job field = %#v", entry.fields["job"])
		}
		if len(deps.channelLocks) != 0 {
			t.Fatalf("locks = %+v", deps.channelLocks)
		}
	})
}

func TestQueueBusyRequeueAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("channel busy requeues serialized job and waits 1.5s", func(t *testing.T) {
		deps := newFakeDeps(now)
		raw := `{"id":"job-1","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","channelID":" ch-ñ ","data":{"reason":"  why  ","type":"follow-ledger-sync"},"dedupeKey":"dk"}`
		deps.popResults = []popResult{{payload: raw, ok: true}}
		deps.channelBusy["cron:follow-ledger:running:ch-ñ"] = true
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if len(deps.channelLocks) != 1 {
			t.Fatalf("locks = %+v", deps.channelLocks)
		}
		lock := deps.channelLocks[0]
		if lock.key != "cron:follow-ledger:running:ch-ñ" || lock.ttl != time.Hour {
			t.Fatalf("lock = %+v", lock)
		}
		if lock.value != `{"reason":"queue:  why  ","at":"2026-12-17T12:00:00.000Z"}` {
			t.Fatalf("lock value = %s", lock.value)
		}
		parsed, ok := queue.Parse(raw)
		if !ok {
			t.Fatal("test payload parse failed")
		}
		expected, err := queue.Serialize(parsed)
		if err != nil {
			t.Fatal(err)
		}
		if len(deps.pushedQueue) != 1 || deps.pushedQueue[0] != expected {
			t.Fatalf("pushed = %v, want %s", deps.pushedQueue, expected)
		}
		if !reflect.DeepEqual(deps.sleeps, []time.Duration{1500 * time.Millisecond}) {
			t.Fatalf("sleeps = %v", deps.sleeps)
		}
		if len(deps.cleared) != 0 || len(deps.syncCalls) != 0 {
			t.Fatalf("unexpected clear/sync")
		}
	})
	t.Run("pop error logs and sleeps 1s", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.popResults = []popResult{{err: errors.New("redis pop failed")}}
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		entry, ok := findServiceLog(deps.logs, "error", "Queue consumer loop error")
		if !ok || entry.fields["error"] != "redis pop failed" {
			t.Fatalf("log = %+v ok=%v", entry, ok)
		}
		if !reflect.DeepEqual(deps.sleeps, []time.Duration{time.Second}) {
			t.Fatalf("sleeps = %v", deps.sleeps)
		}
	})
	t.Run("lock acquire error logs and sleeps 1s", func(t *testing.T) {
		deps := newFakeDeps(now)
		raw := `{"id":"job-2","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","accountID":"acc-1","data":{"reason":"r"},"dedupeKey":"dk"}`
		deps.popResults = []popResult{{payload: raw, ok: true}}
		deps.channelAcquireErr = errors.New("lock store down")
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if len(deps.channelLocks) != 1 || deps.channelLocks[0].key != "cron:follow-ledger:running:acc-1" {
			t.Fatalf("locks = %+v", deps.channelLocks)
		}
		if entry, ok := findServiceLog(deps.logs, "error", "Queue consumer loop error"); !ok || entry.fields["error"] != "lock store down" {
			t.Fatalf("log = %+v ok=%v", entry, ok)
		}
		if !reflect.DeepEqual(deps.sleeps, []time.Duration{time.Second}) || len(deps.cleared) != 0 {
			t.Fatalf("sleeps=%v cleared=%v", deps.sleeps, deps.cleared)
		}
	})
}

func TestQueueSyncLogsAndCleanupOrdering(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	raw := `{"id":"job-7","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","requestedBy":"op-ñ","channelID":"ch-ñ","accountID":"acc","data":{"reason":"manual","type":"follow-ledger-sync"},"dedupeKey":"cron:jobs:dedupe:follow-ledger-sync:ch-ñ"}`
	t.Run("success releases then clears dedupe", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.popResults = []popResult{{payload: raw, ok: true}}
		deps.syncFn = func(channelID string, opts ledger.SyncOptions) ledger.SyncResult {
			if err := opts.BeforeFollowersRequest(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := opts.BeforeFollowingRequest(context.Background()); err != nil {
				t.Fatal(err)
			}
			return ledger.SyncResult{
				Error: false, Message: "Follow ledger sync completed", ChannelID: channelID,
				TotalFromApi: 2, Requests: 1, Pages: 1, ActiveUpserts: 1, EndedCount: 0,
			}
		}
		deps.events = nil
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 1 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		wantEvents := []string{
			"sync:ch-ñ",
			"release:cron:follow-ledger:running:ch-ñ",
			"clear:cron:jobs:dedupe:follow-ledger-sync:ch-ñ",
		}
		if !reflect.DeepEqual(deps.events, wantEvents) {
			t.Fatalf("events = %v, want %v", deps.events, wantEvents)
		}
		if len(deps.sleeps) != 0 {
			t.Fatalf("sleeps = %v", deps.sleeps)
		}
		entry, ok := findServiceLog(deps.logs, "info", "Queued follow-ledger sync job completed")
		if !ok || entry.channelID != "ch-ñ" {
			t.Fatalf("completed log = %+v ok=%v", entry, ok)
		}
		jobMap := entry.fields["job"].(map[string]any)
		if jobMap["id"] != "job-7" || jobMap["channelID"] != "ch-ñ" || jobMap["requestedBy"] != "op-ñ" {
			t.Fatalf("job field = %#v", jobMap)
		}
		resultMap := entry.fields["syncResult"].(map[string]any)
		if resultMap["message"] != "Follow ledger sync completed" || resultMap["totalFromApi"] != int64(2) {
			t.Fatalf("syncResult = %#v", resultMap)
		}
	})
	t.Run("sync error warns and still releases and clears", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.popResults = []popResult{{payload: raw, ok: true}}
		deps.syncFn = func(channelID string, _ ledger.SyncOptions) ledger.SyncResult {
			return ledger.SyncResult{Error: true, Message: "provider down", ChannelID: channelID}
		}
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 1 || outcome.Failed {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if countServiceLogs(deps.logs, "warn", "Queued follow-ledger sync job failed") != 1 {
			t.Fatalf("logs = %+v", deps.logs)
		}
		if len(deps.channelReleases) != 1 || len(deps.cleared) != 1 {
			t.Fatalf("release/clear = %v %v", deps.channelReleases, deps.cleared)
		}
	})
	t.Run("release error skips clear and logs queue error", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.popResults = []popResult{{payload: raw, ok: true}}
		deps.channelReleaseErr = errors.New("unlock failed")
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if len(deps.cleared) != 0 {
			t.Fatalf("dedupe cleared after release failure: %v", deps.cleared)
		}
		entry, ok := findServiceLog(deps.logs, "error", "Queue consumer loop error")
		if !ok || entry.fields["error"] != "unlock failed" {
			t.Fatalf("log = %+v ok=%v", entry, ok)
		}
		if !reflect.DeepEqual(deps.sleeps, []time.Duration{time.Second}) {
			t.Fatalf("sleeps = %v", deps.sleeps)
		}
	})
	t.Run("dedupe clear error logs and sleeps", func(t *testing.T) {
		deps := newFakeDeps(now)
		deps.popResults = []popResult{{payload: raw, ok: true}}
		deps.clearErr = errors.New("clear failed")
		svc := NewService(deps, baseConfig())
		svc.Initialize(context.Background())
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if len(deps.channelReleases) != 1 || len(deps.cleared) != 1 {
			t.Fatalf("release/clear = %v %v", deps.channelReleases, deps.cleared)
		}
		if entry, ok := findServiceLog(deps.logs, "error", "Queue consumer loop error"); !ok || entry.fields["error"] != "clear failed" {
			t.Fatalf("log = %+v ok=%v", entry, ok)
		}
		if !reflect.DeepEqual(deps.sleeps, []time.Duration{time.Second}) {
			t.Fatalf("sleeps = %v", deps.sleeps)
		}
	})
}

func TestServiceSharesIndependentLimitersAcrossQueueJobs(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	raw1 := `{"id":"j1","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","channelID":"ch1","dedupeKey":"d1"}`
	raw2 := `{"id":"j2","job":"follow-ledger-sync","requestedAt":"2026-01-01T00:00:00.000Z","channelID":"ch2","dedupeKey":"d2"}`
	deps := newFakeDeps(now)
	deps.popResults = []popResult{{payload: raw1, ok: true}, {payload: raw2, ok: true}}
	deps.syncFn = func(channelID string, opts ledger.SyncOptions) ledger.SyncResult {
		if err := opts.BeforeFollowersRequest(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := opts.BeforeFollowingRequest(context.Background()); err != nil {
			t.Fatal(err)
		}
		return ledger.SyncResult{Message: "Follow ledger sync completed", ChannelID: channelID}
	}
	svc := NewService(deps, baseConfig())
	svc.Initialize(context.Background())
	for i := 0; i < 2; i++ {
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(deps.syncCalls) != 2 {
		t.Fatalf("sync calls = %d", len(deps.syncCalls))
	}
	if !reflect.DeepEqual(deps.sleeps, []time.Duration{time.Second}) {
		t.Fatalf("limiter sleeps = %v, want one 1s pause", deps.sleeps)
	}
}

func TestLockValueAndJobHelpers(t *testing.T) {
	if got := channelLockKey("  ch-ñ \u00a0"); got != "cron:follow-ledger:running:ch-ñ" {
		t.Fatalf("channelLockKey = %q", got)
	}
	at := time.Date(2026, 12, 17, 12, 0, 0, 250000000, time.UTC)
	value := channelLockValue("queue:re<ason 世界", at)
	if !utf8.ValidString(value) || strings.Contains(value, `\u`) || strings.Contains(value, `\u003c`) {
		t.Fatalf("lock value encoding = %q", value)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(value), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["reason"] != "queue:re<ason 世界" || parsed["at"] != "2026-12-17T12:00:00.250Z" {
		t.Fatalf("parsed = %#v", parsed)
	}

	job := queue.Job{ID: "id", Job: "follow-ledger-sync", RequestedAt: "2026-01-01T00:00:00.000Z", ChannelID: "ch", Data: map[string]any{"reason": "r"}}
	fields := jobFields(job)
	if fields["id"] != "id" || fields["channelID"] != "ch" || fields["data"] == nil {
		t.Fatalf("jobFields = %#v", fields)
	}
	if _, has := fields["accountID"]; has {
		t.Fatalf("empty optional field present: %#v", fields)
	}
	if got := jobChannelID(queue.Job{AccountID: " acc ", Data: map[string]any{"channelID": "data-ch"}}); got != "acc" {
		t.Fatalf("jobChannelID account = %q", got)
	}
	if got := jobChannelID(queue.Job{ChannelID: "   ", AccountID: "acc"}); got != "" {
		t.Fatalf("jobChannelID whitespace precedence = %q", got)
	}
	if got := jobChannelID(queue.Job{Data: map[string]any{"channelID": "  data-ch  "}}); got != "data-ch" {
		t.Fatalf("jobChannelID data = %q", got)
	}
	if got := jobChannelID(queue.Job{Data: map[string]any{"channelID": true}}); got != "" {
		t.Fatalf("jobChannelID non-string data = %q", got)
	}
	if !ledger.IsTruthy("x") {
		t.Fatal("ledger helper unavailable")
	}
}
