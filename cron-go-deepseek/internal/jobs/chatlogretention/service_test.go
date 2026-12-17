package chatlogretention

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"dimacron/internal/integrations/qdrant"
)

type logRecord struct {
	level   string
	message string
	fields  map[string]any
}

type fakeDeps struct {
	now       time.Time
	completed string
	attempts  map[string]string

	completedErr error
	attemptsErr  error
	recordErr    error
	setErr       error
	listErr      error

	attemptDays []string
	recordDays  []string
	setDays     []string

	listCalls  int
	listResult qdrant.ChannelList
	listFn     func(context.Context) (qdrant.ChannelList, error)

	processCalls []string
	processTimes []time.Time
	processFn    func(context.Context, string, time.Time) qdrant.ChannelOutcome

	logs []logRecord
}

func newFakeDeps(now time.Time) *fakeDeps {
	return &fakeDeps{now: now, attempts: map[string]string{}}
}

func (f *fakeDeps) Now() time.Time { return f.now }

func (f *fakeDeps) Completed(context.Context) (string, error) {
	return f.completed, f.completedErr
}

func (f *fakeDeps) Attempts(_ context.Context, day string) (string, error) {
	f.attemptDays = append(f.attemptDays, day)
	return f.attempts[day], f.attemptsErr
}

func (f *fakeDeps) RecordAttempt(_ context.Context, day string) error {
	f.recordDays = append(f.recordDays, day)
	return f.recordErr
}

func (f *fakeDeps) SetCompleted(_ context.Context, day string) error {
	f.setDays = append(f.setDays, day)
	return f.setErr
}

func (f *fakeDeps) ListChannels(ctx context.Context) (qdrant.ChannelList, error) {
	f.listCalls++
	if f.listFn != nil {
		return f.listFn(ctx)
	}
	return f.listResult, f.listErr
}

func (f *fakeDeps) ProcessChannel(ctx context.Context, channelID string, now time.Time) qdrant.ChannelOutcome {
	f.processCalls = append(f.processCalls, channelID)
	f.processTimes = append(f.processTimes, now)
	if f.processFn != nil {
		return f.processFn(ctx, channelID, now)
	}
	return qdrant.ChannelOutcome{
		ChannelID: channelID,
		Result: &qdrant.ChannelRetentionResult{
			ChannelID: channelID,
			Tier:      qdrant.TierFree,
			Deleted:   1,
		},
	}
}

func (f *fakeDeps) Log(_ context.Context, level, message string, fields map[string]any) {
	f.logs = append(f.logs, logRecord{level: level, message: message, fields: fields})
}

func testConfig() Config {
	return Config{Enabled: true, IdleWake: 60 * time.Second, Retry: 60 * time.Second, Watchdog: 5 * time.Minute}
}

func findLog(logs []logRecord, level, message string) (logRecord, bool) {
	for _, entry := range logs {
		if entry.level == level && entry.message == message {
			return entry, true
		}
	}
	return logRecord{}, false
}

func countLogs(logs []logRecord, level, message string) int {
	count := 0
	for _, entry := range logs {
		if entry.level == level && entry.message == message {
			count++
		}
	}
	return count
}

func TestInitializeCatchUpDecisions(t *testing.T) {
	start := time.Date(2026, 12, 10, 12, 0, 0, 250_000_000, time.UTC)
	midnight := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name            string
		completed       string
		attempts        string
		completedErr    error
		attemptsErr     error
		runOnStart      bool
		wantCatchUp     bool
		wantAttemptRead bool
	}{
		{name: "completed today waits", completed: "2026-12-10", attempts: "0", wantCatchUp: false, wantAttemptRead: false},
		{name: "missing completed with zero attempts catches up", completed: "", attempts: "0", wantCatchUp: true, wantAttemptRead: true},
		{name: "two attempts catches up", completed: "2026-12-09", attempts: "2", wantCatchUp: true, wantAttemptRead: true},
		{name: "three attempts waits", completed: "2026-12-09", attempts: "3", wantCatchUp: false, wantAttemptRead: true},
		{name: "empty attempts means zero", completed: "2026-12-09", attempts: "", wantCatchUp: true, wantAttemptRead: true},
		{name: "blank attempts means zero", completed: "2026-12-09", attempts: "  ", wantCatchUp: true, wantAttemptRead: true},
		{name: "malformed attempts is NaN waits", completed: "2026-12-09", attempts: "2abc", wantCatchUp: false, wantAttemptRead: true},
		{name: "completed read error waits and warns", completedErr: errors.New("redis down"), wantCatchUp: false, wantAttemptRead: false},
		{name: "attempts read error waits and warns", completed: "2026-12-09", attemptsErr: errors.New("redis down"), wantCatchUp: false, wantAttemptRead: true},
		{name: "run on start forces now despite attempts", completed: "2026-12-09", attempts: "3", runOnStart: true, wantCatchUp: false, wantAttemptRead: true},
		{name: "run on start forces now with completed today", completed: "2026-12-10", runOnStart: true, wantCatchUp: false, wantAttemptRead: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := newFakeDeps(start)
			deps.completed = tc.completed
			deps.attempts["2026-12-10"] = tc.attempts
			deps.completedErr = tc.completedErr
			deps.attemptsErr = tc.attemptsErr
			svc := NewService(deps, testConfig())
			svc.Initialize(context.Background(), tc.runOnStart)

			wantNext := midnight
			if tc.wantCatchUp || tc.runOnStart {
				wantNext = start
			}
			if !svc.nextRunAt.Equal(wantNext) {
				t.Fatalf("nextRunAt = %s, want %s", svc.nextRunAt, wantNext)
			}
			if got := len(deps.attemptDays) > 0; got != tc.wantAttemptRead {
				t.Fatalf("attempts read = %v, want %v", got, tc.wantAttemptRead)
			}
			ready, ok := findLog(deps.logs, "info", "Chat log retention worker ready")
			if !ok {
				t.Fatalf("missing ready log: %#v", deps.logs)
			}
			if ready.fields["nextRunAt"] != isoMillis(wantNext) {
				t.Fatalf("ready nextRunAt = %#v, want %s", ready.fields["nextRunAt"], isoMillis(wantNext))
			}
			warned := countLogs(deps.logs, "warn", "Run state unreadable; waiting for 00:00 UTC")
			wantWarn := 0
			if tc.completedErr != nil || tc.attemptsErr != nil {
				wantWarn = 1
			}
			if warned != wantWarn {
				t.Fatalf("warn logs = %d, want %d", warned, wantWarn)
			}
			if wantWarn == 1 {
				warn, _ := findLog(deps.logs, "warn", "Run state unreadable; waiting for 00:00 UTC")
				if warn.fields["error"] != "Error" {
					t.Fatalf("warn error field = %#v", warn.fields["error"])
				}
			}
		})
	}
}

func TestPassWaitsBeforeDueThenRunsChannelsWithRunStartCutoff(t *testing.T) {
	start := time.Date(2026, 12, 10, 12, 0, 0, 250_000_000, time.UTC)
	deps := newFakeDeps(start)
	deps.completed = "2026-12-10"
	svc := NewService(deps, testConfig())
	svc.Initialize(context.Background(), false)
	// Initialized today as completed: next run is midnight.
	result, err := svc.Pass(context.Background())
	if err != nil || result.Events != 0 || result.Failed {
		t.Fatalf("before due pass = %#v, %v", result, err)
	}
	if deps.listCalls != 0 || len(deps.recordDays) != 0 || len(deps.processCalls) != 0 {
		t.Fatalf("before due touched state: list=%d record=%v process=%v", deps.listCalls, deps.recordDays, deps.processCalls)
	}

	runStart := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	deps.now = runStart
	deps.completed = ""
	deps.listResult = qdrant.ChannelList{Channels: []string{"a", "b"}, Truncated: true}
	deps.processFn = func(_ context.Context, channelID string, now time.Time) qdrant.ChannelOutcome {
		if channelID == "a" {
			return qdrant.ChannelOutcome{ChannelID: channelID, Result: &qdrant.ChannelRetentionResult{
				ChannelID: channelID, Tier: qdrant.TierFree, Cutoff: 1_700_000_000, Deleted: 2,
			}}
		}
		return qdrant.ChannelOutcome{ChannelID: channelID, Result: &qdrant.ChannelRetentionResult{
			ChannelID: channelID, Tier: qdrant.TierPremium, Cutoff: 1_700_000_100, Deleted: 3,
		}}
	}

	result, err = svc.Pass(context.Background())
	if err != nil || result.Events != 1 || result.Failed {
		t.Fatalf("first channel pass = %#v, %v", result, err)
	}
	if fmt.Sprintf("%v", deps.recordDays) != "[2026-12-11]" || deps.listCalls != 1 || fmt.Sprintf("%v", deps.processCalls) != "[a]" {
		t.Fatalf("state after first pass: record=%v list=%d process=%v", deps.recordDays, deps.listCalls, deps.processCalls)
	}
	if !deps.processTimes[0].Equal(runStart) {
		t.Fatalf("process time = %s, want %s", deps.processTimes[0], runStart)
	}
	if _, ok := findLog(deps.logs, "info", "Chat log retention run started"); !ok {
		t.Fatal("missing run started log")
	}
	truncated, ok := findLog(deps.logs, "warn", "More channels than the facet page bound; the rest are not processed")
	if !ok || truncated.fields["channels"] != 2 {
		t.Fatalf("truncated log = %#v, present=%v", truncated, ok)
	}
	started, _ := findLog(deps.logs, "info", "Chat log retention run started")
	if started.fields["channels"] != 2 || started.fields["startedAt"] != isoMillis(runStart) {
		t.Fatalf("started fields = %#v", started.fields)
	}
	applied, _ := findLog(deps.logs, "info", "Chat log retention applied")
	if applied.fields["channelID"] != "a" || applied.fields["tier"] != "free" || applied.fields["cutoff"] != int64(1_700_000_000) ||
		applied.fields["cutoffAt"] != isoMillis(time.Unix(1_700_000_000, 0)) || applied.fields["deleted"] != int64(2) {
		t.Fatalf("applied fields = %#v", applied.fields)
	}
	if len(deps.setDays) != 0 {
		t.Fatalf("marker must wait for run completion: %v", deps.setDays)
	}
	if delay := svc.Delay(result, nil); delay != 0 {
		t.Fatalf("delay between channels = %s", delay)
	}

	// Second channel uses the original run start even though the clock moved.
	deps.now = runStart.Add(10 * time.Second)
	result, err = svc.Pass(context.Background())
	if err != nil || result.Events != 1 || result.Failed {
		t.Fatalf("second channel pass = %#v, %v", result, err)
	}
	if fmt.Sprintf("%v", deps.processCalls) != "[a b]" {
		t.Fatalf("process calls = %v", deps.processCalls)
	}
	if !deps.processTimes[1].Equal(runStart) {
		t.Fatalf("second process time = %s, want run start %s", deps.processTimes[1], runStart)
	}
	if fmt.Sprintf("%v", deps.recordDays) != "[2026-12-11]" {
		t.Fatalf("attempt recorded more than once: %v", deps.recordDays)
	}
	finished, ok := findLog(deps.logs, "info", "Chat log retention run finished")
	if !ok {
		t.Fatal("missing run finished log")
	}
	if finished.fields["channels"] != 2 || finished.fields["deleted"] != int64(5) || finished.fields["skipped"] != 0 || finished.fields["durationMs"] != int64(10_000) {
		t.Fatalf("finished fields = %#v", finished.fields)
	}
	if fmt.Sprintf("%v", deps.setDays) != "[2026-12-11]" {
		t.Fatalf("setDays = %v", deps.setDays)
	}
	wantNext := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	if !svc.nextRunAt.Equal(wantNext) {
		t.Fatalf("nextRunAt = %s, want %s", svc.nextRunAt, wantNext)
	}
	if delay := svc.Delay(result, nil); delay != 60*time.Second {
		t.Fatalf("idle delay = %s", delay)
	}
	health, err := svc.Health(context.Background())
	if err != nil || health["pending_channels"] != 0 || health["next_run_in_seconds"] != int64(86390) {
		t.Fatalf("health = %#v, %v", health, err)
	}

	// The next day is due at midnight and uses the next day's attempt key.
	deps.now = wantNext
	result, err = svc.Pass(context.Background())
	if err != nil || result.Events != 1 {
		t.Fatalf("next day pass = %#v, %v", result, err)
	}
	if fmt.Sprintf("%v", deps.recordDays) != "[2026-12-11 2026-12-12]" {
		t.Fatalf("record days = %v", deps.recordDays)
	}
}

func TestListingFailureRetriesWithoutDuplicatingAttempt(t *testing.T) {
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(start)
	deps.attempts["2026-12-10"] = "0"
	deps.listErr = errors.New("Qdrant unavailable")
	svc := NewService(deps, testConfig())
	svc.Initialize(context.Background(), false)

	result, err := svc.Pass(context.Background())
	if err == nil {
		t.Fatalf("listing failure must return error, got %#v", result)
	}
	if fmt.Sprintf("%v", deps.recordDays) != "[2026-12-10]" || deps.listCalls != 1 {
		t.Fatalf("record=%v list=%d", deps.recordDays, deps.listCalls)
	}
	if countLogs(deps.logs, "info", "Chat log retention run started") != 0 {
		t.Fatal("failed listing must not start a run")
	}
	if delay := svc.Delay(result, err); delay != 60*time.Second {
		t.Fatalf("retry delay = %s", delay)
	}
	health, _ := svc.Health(context.Background())
	if health["pending_channels"] != 0 {
		t.Fatalf("health after failed listing = %#v", health)
	}

	// Same process retries after the delay without incrementing today's start again.
	deps.now = start.Add(60 * time.Second)
	deps.listErr = nil
	deps.listResult = qdrant.ChannelList{Channels: nil}
	result, err = svc.Pass(context.Background())
	if err != nil || result.Events != 0 || result.Failed {
		t.Fatalf("empty listing pass = %#v, %v", result, err)
	}
	if fmt.Sprintf("%v", deps.recordDays) != "[2026-12-10]" {
		t.Fatalf("attempt duplicated in process: %v", deps.recordDays)
	}
	if _, ok := findLog(deps.logs, "info", "Chat log retention run started"); !ok {
		t.Fatal("missing started log for empty run")
	}
	finished, ok := findLog(deps.logs, "info", "Chat log retention run finished")
	if !ok || finished.fields["channels"] != 0 || finished.fields["deleted"] != int64(0) || finished.fields["skipped"] != 0 {
		t.Fatalf("finished = %#v present=%v", finished, ok)
	}
	if fmt.Sprintf("%v", deps.setDays) != "[2026-12-10]" {
		t.Fatalf("setDays = %v", deps.setDays)
	}
}

func TestRecordAttemptFailureLogsWarningAndContinues(t *testing.T) {
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(start)
	deps.attempts["2026-12-10"] = "0"
	deps.recordErr = errors.New("cache unavailable")
	deps.listResult = qdrant.ChannelList{Channels: []string{"a"}}
	svc := NewService(deps, testConfig())
	svc.Initialize(context.Background(), false)
	result, err := svc.Pass(context.Background())
	if err != nil || result.Events != 1 || result.Failed {
		t.Fatalf("pass = %#v, %v", result, err)
	}
	warn, ok := findLog(deps.logs, "warn", "Could not record the run start; the restart limit is not enforced for it")
	if !ok || warn.fields["day"] != "2026-12-10" {
		t.Fatalf("attempt warning = %#v present=%v", warn, ok)
	}
	if fmt.Sprintf("%v", deps.setDays) != "[2026-12-10]" {
		t.Fatalf("setDays = %v", deps.setDays)
	}
}

func TestSkippedChannelNeverMarksCompletedAndPolar429Paces(t *testing.T) {
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(start)
	deps.attempts["2026-12-10"] = "0"
	deps.listResult = qdrant.ChannelList{Channels: []string{"a", "b"}}
	deps.processFn = func(_ context.Context, channelID string, _ time.Time) qdrant.ChannelOutcome {
		if channelID == "a" {
			return qdrant.ChannelOutcome{ChannelID: channelID, Skipped: "tier: Error 429", RateLimited: true}
		}
		return qdrant.ChannelOutcome{ChannelID: channelID, Result: &qdrant.ChannelRetentionResult{
			ChannelID: channelID, Tier: qdrant.TierPro, Cutoff: 1234, Deleted: 5,
		}}
	}
	svc := NewService(deps, testConfig())
	svc.Initialize(context.Background(), false)

	result, err := svc.Pass(context.Background())
	if err != nil || result.Events != 1 || !result.Failed {
		t.Fatalf("skipped pass = %#v, %v", result, err)
	}
	skipped, ok := findLog(deps.logs, "warn", "Chat log retention skipped channel")
	if !ok || skipped.fields["channelID"] != "a" || skipped.fields["reason"] != "tier: Error 429" {
		t.Fatalf("skipped log = %#v present=%v", skipped, ok)
	}
	if delay := svc.Delay(result, nil); delay != 60*time.Second {
		t.Fatalf("429 delay = %s", delay)
	}
	health, _ := svc.Health(context.Background())
	if health["pending_channels"] != 1 || health["next_run_in_seconds"] != int64(0) {
		t.Fatalf("active health = %#v", health)
	}

	deps.now = start.Add(60 * time.Second)
	result, err = svc.Pass(context.Background())
	if err != nil || result.Events != 1 || result.Failed {
		t.Fatalf("second pass = %#v, %v", result, err)
	}
	if !deps.processTimes[1].Equal(start) {
		t.Fatalf("second channel processed at %s, want run start %s", deps.processTimes[1], start)
	}
	finished, _ := findLog(deps.logs, "info", "Chat log retention run finished")
	if finished.fields["skipped"] != 1 || finished.fields["deleted"] != int64(5) {
		t.Fatalf("finished = %#v", finished.fields)
	}
	if len(deps.setDays) != 0 {
		t.Fatalf("skipped run must not complete: %v", deps.setDays)
	}
	if !svc.nextRunAt.Equal(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("nextRunAt = %s", svc.nextRunAt)
	}

	// A non-rate-limited skip still continues to the next channel immediately.
	deps = newFakeDeps(start)
	deps.attempts["2026-12-10"] = "0"
	deps.listResult = qdrant.ChannelList{Channels: []string{"a", "b"}}
	deps.processFn = func(_ context.Context, channelID string, _ time.Time) qdrant.ChannelOutcome {
		return qdrant.ChannelOutcome{ChannelID: channelID, Skipped: "qdrant: Error"}
	}
	svc = NewService(deps, testConfig())
	svc.Initialize(context.Background(), false)
	result, err = svc.Pass(context.Background())
	if err != nil || result.Events != 1 || !result.Failed {
		t.Fatalf("non-429 skip pass = %#v, %v", result, err)
	}
	if delay := svc.Delay(result, nil); delay != 0 {
		t.Fatalf("non-429 skip delay = %s", delay)
	}
}

func TestCompletedMarkerWriteFailureOnlyWarns(t *testing.T) {
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(start)
	deps.attempts["2026-12-10"] = "0"
	deps.setErr = errors.New("cache unavailable")
	deps.listResult = qdrant.ChannelList{Channels: []string{"a"}}
	svc := NewService(deps, testConfig())
	svc.Initialize(context.Background(), false)
	result, err := svc.Pass(context.Background())
	if err != nil || result.Events != 1 || result.Failed {
		t.Fatalf("pass = %#v, %v", result, err)
	}
	if fmt.Sprintf("%v", deps.setDays) != "[2026-12-10]" {
		t.Fatalf("setDays = %v", deps.setDays)
	}
	warn, ok := findLog(deps.logs, "warn", "Could not record the completed run")
	if !ok || len(warn.fields) != 0 {
		t.Fatalf("completion warning = %#v present=%v", warn, ok)
	}
	if _, ok := findLog(deps.logs, "info", "Chat log retention run finished"); !ok {
		t.Fatal("finished log missing")
	}
}

func TestDelayAndHealthBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	svc := NewService(deps, testConfig())

	svc.nextRunAt = now.Add(30 * time.Minute)
	if delay := svc.Delay(PassResult{}, nil); delay != 60*time.Second {
		t.Fatalf("idle clamp delay = %s", delay)
	}
	svc.nextRunAt = now.Add(10 * time.Second)
	if delay := svc.Delay(PassResult{}, nil); delay != 10*time.Second {
		t.Fatalf("remaining delay = %s", delay)
	}
	svc.nextRunAt = now.Add(-5 * time.Second)
	if delay := svc.Delay(PassResult{}, nil); delay != 0 {
		t.Fatalf("past due delay = %s", delay)
	}
	if delay := svc.Delay(PassResult{}, errors.New("pass failed")); delay != 60*time.Second {
		t.Fatalf("failed pass delay = %s", delay)
	}

	svc.run = &runState{queue: []string{"a", "b"}}
	svc.rateLimited = false
	if delay := svc.Delay(PassResult{}, nil); delay != 0 {
		t.Fatalf("active run delay = %s", delay)
	}
	health, err := svc.Health(context.Background())
	if err != nil || health["pending_channels"] != 2 || health["next_run_in_seconds"] != int64(0) {
		t.Fatalf("active health = %#v, %v", health, err)
	}
	svc.rateLimited = true
	if delay := svc.Delay(PassResult{}, nil); delay != 60*time.Second {
		t.Fatalf("rate-limited active delay = %s", delay)
	}

	svc.run = nil
	svc.nextRunAt = now.Add(90*time.Second + 400*time.Millisecond)
	health, _ = svc.Health(context.Background())
	if health["pending_channels"] != 0 || health["next_run_in_seconds"] != int64(90) {
		t.Fatalf("health rounding down = %#v", health)
	}
	svc.nextRunAt = now.Add(90*time.Second + 500*time.Millisecond)
	health, _ = svc.Health(context.Background())
	if health["next_run_in_seconds"] != int64(91) {
		t.Fatalf("health rounding half up = %#v", health)
	}
	svc.nextRunAt = now.Add(-2 * time.Second)
	health, _ = svc.Health(context.Background())
	if health["next_run_in_seconds"] != int64(0) {
		t.Fatalf("health past due = %#v", health)
	}
}

func TestJSNumberLessThanMatchesNumberSemantics(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"", true},
		{" ", true},
		{"0", true},
		{"2", true},
		{"2.5", true},
		{"3", false},
		{"10", false},
		{"-1", true},
		{"not-a-number", false},
		{"2abc", false},
		{"NaN", false},
		{"Infinity", false},
		{"-5", true},
	}
	for _, tc := range cases {
		if got := jsNumberLessThan(tc.raw, 3); got != tc.want {
			t.Fatalf("jsNumberLessThan(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}
