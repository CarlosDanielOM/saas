package aiusagebackfill

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/usage"
	"dimacron/internal/usage/usagetest"
)

type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) add(message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, message)
}
func (r *recorder) Info(m string, _ core.Fields)  { r.add(m) }
func (r *recorder) Warn(m string, _ core.Fields)  { r.add(m) }
func (r *recorder) Error(m string, _ core.Fields) { r.add(m) }

func (r *recorder) count(message string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, line := range r.lines {
		if line == message {
			n++
		}
	}
	return n
}

var start = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

const dedupeKey = "cron:ai-usage-backfills:dedupe:v3:1:cus_1"

func billingUser(customer, tier any, channels ...string) usage.BillingUser {
	u := usage.BillingUser{PlanTier: tier, CustomerID: customer}
	for _, id := range channels {
		u.Accounts = append(u.Accounts, struct {
			Type any `bson:"type"`
			ID   any `bson:"id"`
		}{"twitch", id})
	}
	return u
}

type harness struct {
	c     *consumer
	cache *usagetest.Cache
	clock *usagetest.Clock
	log   *recorder
	users []usage.BillingUser
	owner *usage.BillingUser
	jobs  []usage.BackfillJob
	fail  error
}

func newHarness(vars core.MapVars) *harness {
	h := &harness{cache: usagetest.NewCache(), clock: usagetest.NewClock(start), log: &recorder{}}
	env := &core.Env{Vars: vars, Clock: h.clock, Log: h.log, Stdout: &bytes.Buffer{}}
	h.c = &consumer{env: env, cfg: loadConfig(vars), cache: h.cache, once: true}
	h.c.lookupUser = func(context.Context, string) (*usage.BillingUser, error) { return h.owner, nil }
	h.c.eachUser = func(ctx context.Context, visit func(usage.BillingUser) error) (int, error) {
		for _, u := range h.users {
			if err := visit(u); err != nil {
				return 0, err
			}
		}
		return len(h.users), nil
	}
	h.c.sync = func(_ context.Context, job usage.BackfillJob) (usage.BackfillResult, error) {
		h.jobs = append(h.jobs, job)
		if h.fail != nil {
			return usage.BackfillResult{}, h.fail
		}
		return usage.BackfillResult{Status: "synced", ChannelID: job.ChannelID, CoverageStart: job.CoverageStart, TransactionCount: 2}, nil
	}
	return h
}

func (h *harness) withOwner() *harness {
	u := billingUser("cus_1", usage.TierPro, "1")
	h.users = []usage.BillingUser{u}
	h.owner = &u
	return h
}

func (h *harness) drained(t *testing.T) {
	t.Helper()
	if len(h.cache.List(usage.BackfillQueueKey)) != 0 || len(h.cache.List(usage.BackfillProcessingKey)) != 0 {
		t.Fatal("queue and processing list are drained")
	}
	for _, key := range []string{consumerKey, sweepLockKey, dedupeKey} {
		if _, held := h.cache.KV[key]; held {
			t.Fatalf("%s is still held", key)
		}
	}
}

func TestConfigAndDryRun(t *testing.T) {
	var out bytes.Buffer
	env := &core.Env{Args: []string{"--dry-run"}, Vars: core.MapVars{"AI_USAGE_BACKFILL_REQUEST_DELAY_MS": "abc"}, Stdout: &out}
	want := `{"worker":"ai_usage_backfill","message":"Dry run mode - resolved configuration","config":{"runOnStart":true,"requestDelayMs":null,"maxAttempts":3}}` + "\n"
	if err := Run(context.Background(), env); err != nil || out.String() != want {
		t.Fatalf("dry run = %q %v", out.String(), err)
	}
	if timerDelay(loadConfig(env.Vars).requestDelayMS) != time.Millisecond {
		t.Fatal("a NaN delay is a 1 ms timer, as setTimeout")
	}
	out.Reset()
	env = &core.Env{Vars: core.MapVars{"AI_USAGE_BACKFILL_ENABLED": "false"}, Stdout: &out}
	if err := Run(context.Background(), env); err != nil || out.String() != disabledLine+"\n" {
		t.Fatalf("disabled = %q %v", out.String(), err)
	}
	if delayToNextUTCMidnight(start) != 12*time.Hour || delayToNextUTCMidnight(time.Date(2026, 12, 17, 23, 59, 59, 999_900_000, time.UTC)) != time.Second {
		t.Fatal("the daily sweep waits for the next UTC midnight, at least 1 s")
	}
}

func TestOnceSweepsAndSyncsTheChannel(t *testing.T) {
	h := newHarness(core.MapVars{}).withOwner()
	if err := h.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.jobs) != 1 {
		t.Fatalf("sync calls = %d", len(h.jobs))
	}
	job := h.jobs[0]
	if job.ChannelID != "1" || job.CustomerID != "cus_1" || job.PlanTier != usage.TierPro || job.Reason != usage.ReasonStartupSweep || job.CoverageStart != "2026-09-19T00:00:00.000Z" {
		t.Fatalf("job = %+v", job)
	}
	h.drained(t)
	if h.log.count("AI usage backfill sweep queued") != 1 || h.log.count("AI usage ledger sync completed") != 1 {
		t.Fatalf("logs = %v", h.log.lines)
	}
	if !h.clock.Now().Equal(start.Add(time.Second)) {
		t.Fatal("each synced job is paced by the request delay")
	}
}

func TestOwnerChangeCompletesWithoutSyncOrPacing(t *testing.T) {
	h := newHarness(core.MapVars{}).withOwner()
	other := billingUser("cus_other", usage.TierPro, "1")
	h.owner = &other
	if err := h.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.jobs) != 0 || !h.clock.Now().Equal(start) {
		t.Fatal("a channel that changed owner is skipped at once")
	}
	h.drained(t)
}

func TestProviderFailureRetriesThenDeadLetters(t *testing.T) {
	h := newHarness(core.MapVars{}).withOwner()
	h.fail = errors.New("Polar events request failed with status 503")
	if err := h.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.jobs) != 3 || len(h.cache.List(usage.BackfillDeadKey)) != 1 {
		t.Fatalf("sync calls = %d, dead = %v", len(h.jobs), h.cache.List(usage.BackfillDeadKey))
	}
	if h.log.count("AI usage backfill requeued after failure") != 2 || h.log.count("AI usage backfill exhausted retries") != 1 {
		t.Fatalf("logs = %v", h.log.lines)
	}
	h.drained(t) // the dedupe key is released so the next sweep retries
	if !h.clock.Now().Equal(start.Add(3 * time.Second)) {
		t.Fatal("failed attempts are paced too")
	}
}

func TestMalformedJobGoesToDeadLetters(t *testing.T) {
	h := newHarness(core.MapVars{})
	h.cache.Push(usage.BackfillProcessingKey, `{"id":"j","channelID":"1"}`)
	h.cache.Push(usage.BackfillQueueKey, "{bad")
	if err := h.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if dead := h.cache.List(usage.BackfillDeadKey); len(dead) != 2 || dead[0] != `{"id":"j","channelID":"1"}` || dead[1] != "{bad" {
		t.Fatalf("reclaimed and queued malformed jobs die at once: %v", dead)
	}
	if h.log.count("Invalid backfill job moved to dead-letter queue") != 2 || len(h.jobs) != 0 {
		t.Fatalf("logs = %v", h.log.lines)
	}
}

func TestHeldConsumerLeaseEndsOnceRun(t *testing.T) {
	h := newHarness(core.MapVars{}).withOwner()
	h.cache.KV[consumerKey] = "other"
	if err := h.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.cache.KV[consumerKey] != "other" || len(h.jobs) != 0 || h.log.count("AI usage backfill sweep queued") != 0 {
		t.Fatal("another consumer's lease is left alone")
	}
}

func TestSweepDedupesChannels(t *testing.T) {
	h := newHarness(core.MapVars{})
	h.users = []usage.BillingUser{billingUser("cus_1", "premium", "1", "1", "2")}
	n, err := h.c.sweep(context.Background(), usage.ReasonDailySweep)
	if err != nil || n != 2 {
		t.Fatalf("first sweep = %d %v", n, err)
	}
	if n, err = h.c.sweep(context.Background(), usage.ReasonDailySweep); err != nil || n != 0 {
		t.Fatalf("second sweep = %d %v", n, err)
	}
	if len(h.cache.List(usage.BackfillQueueKey)) != 2 {
		t.Fatal("one job per distinct channel")
	}
	h.cache.Errors["release"] = errors.New("valkey down")
	if _, err := h.c.sweep(context.Background(), usage.ReasonDailySweep); err == nil || err.Error() != "valkey down" {
		t.Fatalf("a failed lock release replaces the outcome: %v", err)
	}
}

// synctest advances the real clock implementation in virtual time. Start
// two seconds before UTC midnight so neither polling nor a heartbeat is due.
func nearMidnight() *harness {
	time.Sleep(delayToNextUTCMidnight(time.Now()) - 2*time.Second)
	h := newHarness(core.MapVars{"AI_USAGE_BACKFILL_RUN_ON_START": "false"}).withOwner()
	h.c.env.Clock = core.RealClock{}
	h.c.once = false
	return h
}

func TestMidnightDuringProviderJobAndGracefulStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := nearMidnight()
		h.c.cfg.runOnStart = true
		// A second channel becomes eligible after the startup scan.
		scan := h.c.eachUser
		h.c.eachUser = func(ctx context.Context, visit func(usage.BillingUser) error) (int, error) {
			n, err := scan(ctx, visit)
			if n == 1 {
				h.users = append(h.users, billingUser("cus_2", usage.TierFree, "2"))
			}
			return n, err
		}
		unblock := make(chan struct{})
		syncJob := h.c.sync
		h.c.sync = func(ctx context.Context, job usage.BackfillJob) (usage.BackfillResult, error) {
			select {
			case <-unblock:
				return syncJob(ctx, job)
			case <-ctx.Done():
				return usage.BackfillResult{}, ctx.Err()
			}
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		done := make(chan error, 1)
		go func() { done <- h.c.run(ctx) }()
		synctest.Wait()
		if len(h.cache.List(usage.BackfillProcessingKey)) != 1 {
			t.Fatal("startup job did not reach provider")
		}
		time.Sleep(2*time.Second - time.Millisecond)
		synctest.Wait()
		if h.log.count("AI usage backfill sweep queued") != 1 {
			t.Fatal("daily sweep ran early")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		pending := h.cache.List(usage.BackfillQueueKey)
		if len(pending) != 1 || len(h.cache.List(usage.BackfillProcessingKey)) != 1 {
			t.Fatalf("daily sweep must enqueue independently, with one job still in flight: %v", pending)
		}
		job, ok := usage.ParseBackfillJob(pending[0])
		if !ok || job.ChannelID != "2" || job.Reason != usage.ReasonDailySweep || job.RequestedAt != usage.ISO(time.Now()) {
			t.Fatalf("midnight job = %+v", job)
		}
		stop()
		synctest.Wait()
		if h.cache.KV[consumerKey] == "" {
			t.Fatal("consumer lease released while provider still busy")
		}
		close(unblock)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(h.jobs) != 1 || len(h.cache.List(usage.BackfillProcessingKey)) != 0 || len(h.cache.List(usage.BackfillQueueKey)) != 1 || h.cache.KV[consumerKey] != "" {
			t.Fatal("shutdown must finish only the in-flight job before releasing the lease")
		}
	})
}

func TestOnceCrossingMidnightOnlySweepsOnStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := nearMidnight()
		h.c.once = true
		syncJob := h.c.sync
		h.c.sync = func(ctx context.Context, job usage.BackfillJob) (usage.BackfillResult, error) {
			time.Sleep(3 * time.Second)
			return syncJob(ctx, job)
		}
		if err := h.c.run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(h.jobs) != 1 || h.jobs[0].Reason != usage.ReasonStartupSweep || h.log.count("AI usage backfill sweep queued") != 1 {
			t.Fatal("--once must sweep once even with run-on-start disabled")
		}
		h.drained(t)
	})
}

func TestDailySweepRearmsAfterSlowFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := nearMidnight()
		var starts []time.Time
		h.c.eachUser = func(context.Context, func(usage.BillingUser) error) (int, error) {
			starts = append(starts, time.Now())
			if len(starts) == 1 {
				time.Sleep(25 * time.Hour)
				return 0, errors.New("sweep failed")
			}
			return 0, nil
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		next := time.After(delayToNextUTCMidnight(time.Now()))
		midnight := time.Now().Add(2 * time.Second)
		go h.c.dailySweeps(ctx, next)
		time.Sleep(2*time.Second + 48*time.Hour)
		synctest.Wait()
		if len(starts) != 2 || !starts[0].Equal(midnight) || !starts[1].Equal(midnight.Add(48*time.Hour)) || h.log.count("Daily AI usage sweep failed") != 1 {
			t.Fatalf("sweeps should skip the occupied midnight and resume at the next: %v", starts)
		}
		if len(h.cache.Calls) != 4 {
			t.Fatalf("only two sweep lock acquisitions and releases expected: %v", h.cache.Calls)
		}
	})
}

func TestLeaseLossStopsProviderAndJoinsDailySweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := nearMidnight()
		if _, _, err := usage.EnqueueBackfill(t.Context(), h.cache, h.c.env.Vars, h.c.env.Clock, usage.EnqueueInput{ChannelID: "1", CustomerID: "cus_1"}); err != nil {
			t.Fatal(err)
		}
		h.c.sync = func(ctx context.Context, _ usage.BackfillJob) (usage.BackfillResult, error) {
			<-ctx.Done()
			return usage.BackfillResult{}, ctx.Err()
		}
		finishSweep := make(chan struct{})
		h.c.eachUser = func(ctx context.Context, _ func(usage.BillingUser) error) (int, error) {
			<-ctx.Done()
			<-finishSweep
			return 0, ctx.Err()
		}
		done := make(chan error, 1)
		go func() { done <- h.c.run(t.Context()) }()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if h.cache.KV[sweepLockKey] == "" || len(h.cache.List(usage.BackfillProcessingKey)) != 1 {
			t.Fatal("expected blocked daily sweep and provider")
		}
		if err := h.cache.Do(t.Context(), "SET", consumerKey, "new-owner").Err(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(consumerBeat - 2*time.Second)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("consumer exited before sweep cleanup: %v", err)
		default:
		}
		close(finishSweep)
		if err := <-done; !errors.Is(err, errLeaseLost) {
			t.Fatalf("lease loss = %v", err)
		}
		if h.cache.KV[consumerKey] != "new-owner" || h.cache.KV[sweepLockKey] != "" || h.cache.KV[dedupeKey] == "" || len(h.cache.List(usage.BackfillProcessingKey)) != 1 {
			t.Fatal("lost lease must leave the claimed job for reclaim and release only the owned sweep lock")
		}
	})
}
