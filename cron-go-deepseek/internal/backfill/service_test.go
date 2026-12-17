package backfill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

type failCall struct {
	raw         string
	invalid     bool
	maxAttempts int64
}

type releaseCall struct {
	key   string
	owner string
}

type fakeDeps struct {
	now        time.Time
	sleepCalls []time.Duration
	sleepErr   error
	logs       []fakeLogEntry

	claimFn  func(context.Context) (string, error)
	claimRaw string
	claimErr error

	completeFn    func(context.Context, string) error
	completeCalls []string

	failFn      func(context.Context, string, bool, int64) (int64, error)
	failCalls   []failCall
	failOutcome int64
	failErr     error

	releaseFn    func(context.Context, string, string) error
	releaseCalls []releaseCall

	user    *JobUser
	userErr error

	sweepUsers []SweepUser
	sweepErr   error

	enqueueFn    func(context.Context, usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error)
	enqueueCalls []usage.BackfillEnqueueInput

	acquireSweep    bool
	acquireSweepErr error
	acquireOwners   []string

	releaseSweepErr   error
	releaseSweepCalls []releaseCall

	syncFn    func(context.Context, usage.AiUsageBackfillJob, time.Time) (usage.AiUsageBackfillResult, error)
	syncCalls []usage.AiUsageBackfillJob
}

type fakeLogEntry struct {
	level, message string
	fields         map[string]any
	opt            platform.LogOptions
}

func (f *fakeDeps) Now() time.Time { return f.now }
func (f *fakeDeps) Sleep(ctx context.Context, d time.Duration) error {
	f.sleepCalls = append(f.sleepCalls, d)
	return f.sleepErr
}
func (f *fakeDeps) Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) error {
	f.logs = append(f.logs, fakeLogEntry{level: level, message: message, fields: fields, opt: opt})
	return nil
}
func (f *fakeDeps) ClaimUsageJob(ctx context.Context) (string, error) {
	if f.claimFn != nil {
		return f.claimFn(ctx)
	}
	return f.claimRaw, f.claimErr
}
func (f *fakeDeps) CompleteUsageJob(ctx context.Context, raw string) error {
	f.completeCalls = append(f.completeCalls, raw)
	if f.completeFn != nil {
		return f.completeFn(ctx, raw)
	}
	return nil
}
func (f *fakeDeps) FailUsageJob(ctx context.Context, raw string, invalid bool, maxAttempts int64) (int64, error) {
	f.failCalls = append(f.failCalls, failCall{raw: raw, invalid: invalid, maxAttempts: maxAttempts})
	if f.failFn != nil {
		return f.failFn(ctx, raw, invalid, maxAttempts)
	}
	return f.failOutcome, f.failErr
}
func (f *fakeDeps) ReleaseDedupe(ctx context.Context, dedupeKey, owner string) error {
	f.releaseCalls = append(f.releaseCalls, releaseCall{key: dedupeKey, owner: owner})
	if f.releaseFn != nil {
		return f.releaseFn(ctx, dedupeKey, owner)
	}
	return nil
}
func (f *fakeDeps) FindJobUser(ctx context.Context, channelID string) (*JobUser, error) {
	return f.user, f.userErr
}
func (f *fakeDeps) FindSweepUsers(ctx context.Context) ([]SweepUser, error) {
	return f.sweepUsers, f.sweepErr
}
func (f *fakeDeps) EnqueueBackfill(ctx context.Context, input usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error) {
	f.enqueueCalls = append(f.enqueueCalls, input)
	if f.enqueueFn != nil {
		return f.enqueueFn(ctx, input)
	}
	return usage.BackfillEnqueueResult{Enqueued: true}, nil
}
func (f *fakeDeps) AcquireSweepLock(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	f.acquireOwners = append(f.acquireOwners, owner)
	return f.acquireSweep, f.acquireSweepErr
}
func (f *fakeDeps) ReleaseSweepLock(ctx context.Context, key, owner string) error {
	f.releaseSweepCalls = append(f.releaseSweepCalls, releaseCall{key: key, owner: owner})
	return f.releaseSweepErr
}
func (f *fakeDeps) SyncBackfill(ctx context.Context, job usage.AiUsageBackfillJob, now time.Time) (usage.AiUsageBackfillResult, error) {
	f.syncCalls = append(f.syncCalls, job)
	if f.syncFn != nil {
		return f.syncFn(ctx, job, now)
	}
	return usage.AiUsageBackfillResult{Status: "synced", ChannelID: job.ChannelID}, nil
}

var _ Dependencies = (*fakeDeps)(nil)
var _ usage.Cache = (*recordingCache)(nil)

func defaultConfig() Config {
	return Config{
		RequestDelay:  1000 * time.Millisecond,
		MaxAttempts:   3,
		QueueWait:     5 * time.Second,
		SweepLock:     86400 * time.Second,
		DedupeSeconds: 172800,
	}
}

func validRawJob() string {
	return `{"id":"job-1","channelID":"channel-1","customerId":"customer-1","planTier":"free","coverageStart":"2026-09-01T00:00:00.000Z","requestedAt":"2026-09-19T12:00:00.000Z","reason":"api_request","attempts":0,"dedupeKey":"cron:ai-usage-backfills:dedupe:v3:channel-1:customer-1"}`
}

func TestProcessOneEmptyQueueDoesNotSleep(t *testing.T) {
	deps := &fakeDeps{now: time.Unix(0, 0).UTC()}
	svc := NewService(deps, defaultConfig())
	processed, err := svc.ProcessOne(context.Background())
	if err != nil || processed {
		t.Fatalf("ProcessOne() = %v, %v; want false, nil", processed, err)
	}
	if len(deps.sleepCalls) != 0 || len(deps.failCalls) != 0 || len(deps.completeCalls) != 0 {
		t.Fatalf("empty queue touched work: sleep=%v fail=%v complete=%v", deps.sleepCalls, deps.failCalls, deps.completeCalls)
	}
}

func TestProcessOneInvalidJobDeadLettersWithoutDelay(t *testing.T) {
	deps := &fakeDeps{now: time.Unix(0, 0).UTC(), claimRaw: "{", failOutcome: 2}
	svc := NewService(deps, defaultConfig())
	processed, err := svc.ProcessOne(context.Background())
	if err != nil || !processed {
		t.Fatalf("ProcessOne() = %v, %v; want true, nil", processed, err)
	}
	if len(deps.failCalls) != 1 {
		t.Fatalf("fail calls = %d, want 1", len(deps.failCalls))
	}
	call := deps.failCalls[0]
	if call.raw != "{" || !call.invalid || call.maxAttempts != 3 {
		t.Fatalf("fail call = %+v, want raw {, invalid=true, maxAttempts=3", call)
	}
	if len(deps.logs) != 1 || deps.logs[0].level != "warn" ||
		deps.logs[0].message != "Invalid backfill job moved to dead-letter queue" ||
		deps.logs[0].opt.Destination != "console" {
		t.Fatalf("logs = %+v", deps.logs)
	}
	if len(deps.sleepCalls) != 0 || len(deps.completeCalls) != 0 || len(deps.releaseCalls) != 0 {
		t.Fatalf("invalid job should not sleep/complete/release: %+v", deps)
	}
}

func TestProcessOneMissingOrMismatchedUserCompletesAndClearsDedupe(t *testing.T) {
	for _, test := range []struct {
		name string
		user *JobUser
	}{
		{name: "missing user", user: nil},
		{name: "customer mismatch", user: &JobUser{CustomerID: "other", PlanTier: "pro"}},
		{name: "empty customer", user: &JobUser{CustomerID: "", PlanTier: "pro"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			deps := &fakeDeps{now: time.Unix(0, 0).UTC(), claimRaw: validRawJob(), user: test.user}
			svc := NewService(deps, defaultConfig())
			processed, err := svc.ProcessOne(context.Background())
			if err != nil || !processed {
				t.Fatalf("ProcessOne() = %v, %v; want true, nil", processed, err)
			}
			if len(deps.completeCalls) != 1 || deps.completeCalls[0] != validRawJob() {
				t.Fatalf("complete calls = %v", deps.completeCalls)
			}
			if len(deps.releaseCalls) != 1 || deps.releaseCalls[0].owner != "job-1" ||
				!strings.HasPrefix(deps.releaseCalls[0].key, "cron:ai-usage-backfills:dedupe:v3:channel-1:customer-1") {
				t.Fatalf("release calls = %+v", deps.releaseCalls)
			}
			if len(deps.syncCalls) != 0 || len(deps.logs) != 0 || len(deps.sleepCalls) != 0 || len(deps.failCalls) != 0 {
				t.Fatalf("mismatch should not sync/log/sleep/fail: %+v", deps)
			}
		})
	}
}

func TestProcessOneSuccessSyncsCurrentTierAndLogs(t *testing.T) {
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	fetched := "2026-09-17T12:00:00.000Z"
	deps := &fakeDeps{
		now:      now,
		claimRaw: validRawJob(),
		user:     &JobUser{CustomerID: "customer-1", PlanTier: "premium"},
		syncFn: func(ctx context.Context, job usage.AiUsageBackfillJob, at time.Time) (usage.AiUsageBackfillResult, error) {
			if !at.Equal(now) {
				t.Fatalf("sync now = %s, want %s", at, now)
			}
			return usage.AiUsageBackfillResult{
				Status: "synced", ChannelID: "channel-1", CoverageStart: "2026-09-01T00:00:00.000Z",
				FetchedFrom: &fetched, TransactionCount: 2,
			}, nil
		},
	}
	svc := NewService(deps, defaultConfig())
	processed, err := svc.ProcessOne(context.Background())
	if err != nil || !processed {
		t.Fatalf("ProcessOne() = %v, %v; want true, nil", processed, err)
	}
	if len(deps.syncCalls) != 1 || deps.syncCalls[0].PlanTier != usage.TierPremium ||
		deps.syncCalls[0].ChannelID != "channel-1" || deps.syncCalls[0].CustomerID != "customer-1" {
		t.Fatalf("sync calls = %+v", deps.syncCalls)
	}
	if len(deps.completeCalls) != 1 || len(deps.releaseCalls) != 1 || deps.releaseCalls[0].owner != "job-1" {
		t.Fatalf("complete=%v release=%+v", deps.completeCalls, deps.releaseCalls)
	}
	if len(deps.sleepCalls) != 1 || deps.sleepCalls[0] != time.Second {
		t.Fatalf("sleep calls = %v, want [1s]", deps.sleepCalls)
	}
	if len(deps.logs) != 1 {
		t.Fatalf("logs = %+v", deps.logs)
	}
	log := deps.logs[0]
	if log.level != "info" || log.message != "AI usage ledger sync completed" ||
		log.opt.Destination != "console" || log.opt.ChannelID != "channel-1" {
		t.Fatalf("log = %+v", log)
	}
	if log.fields["jobID"] != "job-1" || log.fields["reason"] != "api_request" ||
		log.fields["status"] != "synced" || log.fields["channelID"] != "channel-1" ||
		log.fields["coverageStart"] != "2026-09-01T00:00:00.000Z" ||
		log.fields["fetchedFrom"] != fetched || log.fields["transactionCount"] != 2 {
		t.Fatalf("log fields = %+v", log.fields)
	}
}

func TestProcessOneFailureRequeuesOrExhausts(t *testing.T) {
	for _, outcome := range []int64{1, 2} {
		t.Run(fmt.Sprintf("outcome-%d", outcome), func(t *testing.T) {
			deps := &fakeDeps{
				now:      time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC),
				claimRaw: validRawJob(),
				user:     &JobUser{CustomerID: "customer-1", PlanTier: "pro"},
				syncFn: func(context.Context, usage.AiUsageBackfillJob, time.Time) (usage.AiUsageBackfillResult, error) {
					return usage.AiUsageBackfillResult{}, errors.New("provider down")
				},
				failOutcome: outcome,
			}
			svc := NewService(deps, defaultConfig())
			processed, err := svc.ProcessOne(context.Background())
			if err != nil || !processed {
				t.Fatalf("ProcessOne() = %v, %v; want true, nil", processed, err)
			}
			if len(deps.completeCalls) != 0 {
				t.Fatal("failed sync must not complete")
			}
			if len(deps.failCalls) != 1 || deps.failCalls[0].invalid || deps.failCalls[0].raw != validRawJob() {
				t.Fatalf("fail calls = %+v", deps.failCalls)
			}
			if outcome == 2 {
				if len(deps.releaseCalls) != 1 || deps.releaseCalls[0].owner != "job-1" {
					t.Fatalf("exhaustion must clear dedupe: %+v", deps.releaseCalls)
				}
			} else if len(deps.releaseCalls) != 0 {
				t.Fatalf("requeue must keep dedupe: %+v", deps.releaseCalls)
			}
			if len(deps.logs) != 1 || deps.logs[0].level != "error" || deps.logs[0].opt.Destination != "both" {
				t.Fatalf("logs = %+v", deps.logs)
			}
			wantMessage := "AI usage backfill requeued after failure"
			if outcome == 2 {
				wantMessage = "AI usage backfill exhausted retries"
			}
			if deps.logs[0].message != wantMessage || deps.logs[0].fields["channelID"] != "channel-1" ||
				deps.logs[0].fields["error"] != "provider down" {
				t.Fatalf("error log = %+v", deps.logs[0])
			}
			if len(deps.sleepCalls) != 1 || deps.sleepCalls[0] != time.Second {
				t.Fatalf("sleep calls = %v", deps.sleepCalls)
			}
		})
	}
}

func TestProcessOneCatchesCompletionAndReleaseErrors(t *testing.T) {
	for _, test := range []struct {
		name      string
		configure func(*fakeDeps)
	}{
		{name: "complete error", configure: func(d *fakeDeps) {
			d.completeFn = func(context.Context, string) error { return errors.New("complete failed") }
		}},
		{name: "release error", configure: func(d *fakeDeps) {
			d.releaseFn = func(context.Context, string, string) error { return errors.New("release failed") }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			deps := &fakeDeps{now: time.Unix(0, 0).UTC(), claimRaw: validRawJob(), user: &JobUser{CustomerID: "customer-1"}, failOutcome: 1}
			test.configure(deps)
			svc := NewService(deps, defaultConfig())
			processed, err := svc.ProcessOne(context.Background())
			if err != nil || !processed {
				t.Fatalf("ProcessOne() = %v, %v", processed, err)
			}
			if len(deps.failCalls) != 1 || deps.failCalls[0].invalid {
				t.Fatalf("expected retryable failure, got %+v", deps.failCalls)
			}
			if len(deps.sleepCalls) != 1 {
				t.Fatalf("sleep calls = %v", deps.sleepCalls)
			}
		})
	}
}

func TestProcessOneReturnsFailErrorAndSkipsFailureOnCancellation(t *testing.T) {
	deps := &fakeDeps{now: time.Unix(0, 0).UTC(), claimRaw: validRawJob(), user: &JobUser{CustomerID: "customer-1"},
		syncFn: func(context.Context, usage.AiUsageBackfillJob, time.Time) (usage.AiUsageBackfillResult, error) {
			return usage.AiUsageBackfillResult{}, errors.New("sync failed")
		}, failErr: errors.New("queue unavailable")}
	svc := NewService(deps, defaultConfig())
	processed, err := svc.ProcessOne(context.Background())
	if !processed || err == nil || err.Error() != "queue unavailable" {
		t.Fatalf("ProcessOne() = %v, %v; want true, queue unavailable", processed, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	deps2 := &fakeDeps{now: time.Unix(0, 0).UTC(), claimRaw: validRawJob(), user: &JobUser{CustomerID: "customer-1"},
		syncFn: func(context.Context, usage.AiUsageBackfillJob, time.Time) (usage.AiUsageBackfillResult, error) {
			cancel()
			return usage.AiUsageBackfillResult{}, context.Canceled
		}}
	svc2 := NewService(deps2, defaultConfig())
	processed, err = svc2.ProcessOne(ctx)
	if err != nil || !processed {
		t.Fatalf("cancelled ProcessOne() = %v, %v; want true, nil", processed, err)
	}
	if len(deps2.failCalls) != 0 || len(deps2.sleepCalls) != 0 || len(deps2.logs) != 0 {
		t.Fatalf("cancelled failure should leave processing without logging/sleep: %+v", deps2)
	}
}

func TestDrainProcessesSequentiallyUntilEmpty(t *testing.T) {
	raws := []string{"{", "{"}
	calls := 0
	deps := &fakeDeps{
		now: time.Unix(0, 0).UTC(),
		claimFn: func(context.Context) (string, error) {
			calls++
			if len(raws) == 0 {
				return "", nil
			}
			raw := raws[0]
			raws = raws[1:]
			return raw, nil
		},
		failOutcome: 2,
	}
	svc := NewService(deps, defaultConfig())
	count, err := svc.Drain(context.Background())
	if err != nil || count != 2 {
		t.Fatalf("Drain() = %d, %v; want 2, nil", count, err)
	}
	if calls != 3 || len(deps.failCalls) != 2 {
		t.Fatalf("calls=%d failCalls=%d", calls, len(deps.failCalls))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	count, err = NewService(&fakeDeps{}, defaultConfig()).Drain(ctx)
	if err != nil || count != 0 {
		t.Fatalf("canceled Drain() = %d, %v; want 0, nil", count, err)
	}
}

func TestTwitchChannelsUniqueAndNonEmpty(t *testing.T) {
	got := TwitchChannels([]Account{
		{Type: "twitch", ID: "100"},
		{Type: "youtube", ID: "200"},
		{Type: "twitch", ID: ""},
		{Type: "twitch", ID: "100"},
		{Type: "twitch", ID: "300"},
	})
	want := []string{"100", "300"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("TwitchChannels() = %v, want %v", got, want)
	}
}

func TestNextUTCMidnightDelayBoundaries(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
		want time.Duration
	}{
		{"midday", time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC), 12 * time.Hour},
		{"exact midnight", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), 24 * time.Hour},
		{"month end millisecond clamps to one second", time.Date(2026, 2, 28, 23, 59, 59, 999_000_000, time.UTC), time.Second},
		{"leap day top", time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), 24 * time.Hour},
		{"leap day end", time.Date(2024, 2, 29, 23, 59, 59, 500_000_000, time.UTC), time.Second},
		{"non-UTC offset uses UTC date", time.Date(2026, 12, 31, 23, 30, 0, 0, time.FixedZone("x", 2*3600)), 2*time.Hour + 30*time.Minute},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := NextUTCMidnightDelay(tt.now); got != tt.want {
				t.Fatalf("NextUTCMidnightDelay(%s) = %s, want %s", tt.now, got, tt.want)
			}
		})
	}
}

func TestEnqueueSweepLockContentionAndAcquireError(t *testing.T) {
	deps := &fakeDeps{now: time.UnixMilli(1000)}
	svc := NewService(deps, defaultConfig())
	n, err := svc.EnqueueSweep(context.Background(), "daily_sweep")
	if err != nil || n != 0 || len(deps.enqueueCalls) != 0 || len(deps.releaseSweepCalls) != 0 {
		t.Fatalf("contended sweep = %d,%v enqueue=%d release=%d", n, err, len(deps.enqueueCalls), len(deps.releaseSweepCalls))
	}

	deps = &fakeDeps{now: time.UnixMilli(1000), acquireSweepErr: errors.New("redis down")}
	_, err = NewService(deps, defaultConfig()).EnqueueSweep(context.Background(), "daily_sweep")
	if err == nil || err.Error() != "redis down" || len(deps.releaseSweepCalls) != 0 {
		t.Fatalf("acquire error = %v release=%d", err, len(deps.releaseSweepCalls))
	}
}

type recordingCache struct {
	usage.Cache
	evalCalls []cacheEvalCall
	evalValue any
}

type cacheEvalCall struct {
	script string
	keys   []string
	args   []any
}

func (c *recordingCache) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	c.evalCalls = append(c.evalCalls, cacheEvalCall{script: script, keys: append([]string(nil), keys...), args: append([]any(nil), args...)})
	return c.evalValue, nil
}

func TestEnqueueSweepEnqueuesUniqueChannelsWithResolvedCoverageDates(t *testing.T) {
	now := time.Date(2026, 3, 1, 23, 30, 0, 0, time.UTC)
	deps := &fakeDeps{
		now:          now,
		acquireSweep: true,
		sweepUsers: []SweepUser{
			{CustomerID: "cust-free", PlanTier: "free", Accounts: []Account{
				{Type: "twitch", ID: "ch-free"}, {Type: "twitch", ID: "ch-free"}, {Type: "youtube", ID: "yt"},
			}},
			{CustomerID: "cust-premium", PlanTier: "premium", Accounts: []Account{{Type: "twitch", ID: "ch-premium"}}},
			{CustomerID: "cust-pro", PlanTier: "pro", Accounts: []Account{{Type: "twitch", ID: "ch-pro"}}},
		},
	}
	cache := &recordingCache{evalValue: int64(1)}
	deps.enqueueFn = func(ctx context.Context, input usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error) {
		return usage.EnqueueAiUsageBackfill(ctx, cache, input)
	}
	svc := NewService(deps, defaultConfig())
	count, err := svc.EnqueueSweep(context.Background(), "daily_sweep")
	if err != nil || count != 3 {
		t.Fatalf("EnqueueSweep() = %d, %v; want 3, nil", count, err)
	}
	if len(deps.enqueueCalls) != 3 {
		t.Fatalf("enqueue calls = %d, want 3", len(deps.enqueueCalls))
	}
	wantCoverage := map[string]string{
		"ch-free":    "2026-01-31T00:00:00.000Z",
		"ch-premium": "2026-01-01T00:00:00.000Z",
		"ch-pro":     "2025-12-02T00:00:00.000Z",
	}
	if len(cache.evalCalls) != 3 {
		t.Fatalf("cache eval calls = %d, want 3", len(cache.evalCalls))
	}
	for i, call := range deps.enqueueCalls {
		if call.Reason != "daily_sweep" || call.DedupeSeconds != 172800 || call.Now == nil || !call.Now.Equal(now) {
			t.Fatalf("enqueue input[%d] = %+v", i, call)
		}
		eval := cache.evalCalls[i]
		if len(eval.keys) != 2 || eval.keys[1] != usage.AIUsageBackfillQueueKey ||
			eval.keys[0] != usage.AIUsageBackfillDedupePrefix+":v3:"+call.ChannelID+":"+call.CustomerID {
			t.Fatalf("enqueue keys[%d] = %v", i, eval.keys)
		}
		if len(eval.args) != 3 || eval.args[1] != "172800" {
			t.Fatalf("enqueue args[%d] = %v", i, eval.args)
		}
		payload, ok := eval.args[2].(string)
		if !ok {
			t.Fatalf("payload[%d] type %T", i, eval.args[2])
		}
		job := usage.ParseAiUsageBackfillJob(payload)
		if job == nil || job.ID != eval.args[0] || job.CoverageStart != wantCoverage[call.ChannelID] ||
			job.RequestedAt != "2026-03-01T23:30:00.000Z" || job.Reason != "daily_sweep" {
			t.Fatalf("job[%d] = %+v payload=%s", i, job, payload)
		}
	}
	if len(deps.releaseSweepCalls) != 1 || deps.releaseSweepCalls[0].key != SweepKey {
		t.Fatalf("release sweep calls = %+v", deps.releaseSweepCalls)
	}
	wantOwner := fmt.Sprintf("%d-%d", os.Getpid(), now.UnixMilli())
	if deps.releaseSweepCalls[0].owner != wantOwner || len(deps.acquireOwners) != 1 || deps.acquireOwners[0] != wantOwner {
		t.Fatalf("owners acquire=%v release=%+v want=%s", deps.acquireOwners, deps.releaseSweepCalls, wantOwner)
	}
	if len(deps.logs) != 1 || deps.logs[0].message != "AI usage backfill sweep queued" ||
		deps.logs[0].fields["reason"] != "daily_sweep" || deps.logs[0].fields["users"] != 3 || deps.logs[0].fields["jobs"] != int64(3) {
		t.Fatalf("sweep log = %+v", deps.logs)
	}
}

func TestEnqueueSweepReleasesOnFailureAndReportsReleaseErrors(t *testing.T) {
	deps := &fakeDeps{now: time.UnixMilli(1000), acquireSweep: true, sweepErr: errors.New("users failed")}
	svc := NewService(deps, defaultConfig())
	_, err := svc.EnqueueSweep(context.Background(), "startup_sweep")
	if err == nil || err.Error() != "users failed" || len(deps.releaseSweepCalls) != 1 {
		t.Fatalf("sweep error = %v release=%+v", err, deps.releaseSweepCalls)
	}
	if len(deps.logs) != 0 {
		t.Fatalf("failed sweep must not log queued: %+v", deps.logs)
	}

	deps = &fakeDeps{now: time.UnixMilli(1000), acquireSweep: true,
		sweepUsers: []SweepUser{{CustomerID: "cust", PlanTier: "free", Accounts: []Account{{Type: "twitch", ID: "ch"}}}},
		enqueueFn: func(context.Context, usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error) {
			return usage.BackfillEnqueueResult{}, errors.New("queue failed")
		},
		releaseSweepErr: errors.New("release failed"),
	}
	_, err = NewService(deps, defaultConfig()).EnqueueSweep(context.Background(), "daily_sweep")
	if err == nil || err.Error() != "release failed" || len(deps.releaseSweepCalls) != 1 {
		t.Fatalf("release error = %v calls=%+v", err, deps.releaseSweepCalls)
	}
	if len(deps.logs) != 0 {
		t.Fatalf("failed sweep must not log queued: %+v", deps.logs)
	}
}

func TestEnqueueSweepPartialEnqueueAndErrorAfterFirst(t *testing.T) {
	deps := &fakeDeps{
		now:          time.UnixMilli(1000),
		acquireSweep: true,
		sweepUsers: []SweepUser{{CustomerID: "cust", PlanTier: "pro", Accounts: []Account{
			{Type: "twitch", ID: "ch1"}, {Type: "twitch", ID: "ch2"},
		}}},
	}
	call := 0
	deps.enqueueFn = func(ctx context.Context, input usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error) {
		call++
		if call == 1 {
			return usage.BackfillEnqueueResult{Enqueued: false}, nil
		}
		return usage.BackfillEnqueueResult{}, errors.New("second failed")
	}
	count, err := NewService(deps, defaultConfig()).EnqueueSweep(context.Background(), "daily_sweep")
	if err == nil || err.Error() != "second failed" || count != 0 || len(deps.releaseSweepCalls) != 1 {
		t.Fatalf("EnqueueSweep() = %d, %v, release=%d", count, err, len(deps.releaseSweepCalls))
	}
	if len(deps.logs) != 0 {
		t.Fatalf("partial sweep error must not log queued: %+v", deps.logs)
	}
}
