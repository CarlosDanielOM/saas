package usage

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/usage/usagetest"
)

type recordedLog struct {
	mu      sync.Mutex
	entries []string
	fields  []core.Fields
}

func (l *recordedLog) add(level, message string, fields core.Fields) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, level+": "+message)
	l.fields = append(l.fields, fields)
}
func (l *recordedLog) Info(m string, f core.Fields)  { l.add("info", m, f) }
func (l *recordedLog) Warn(m string, f core.Fields)  { l.add("warn", m, f) }
func (l *recordedLog) Error(m string, f core.Fields) { l.add("error", m, f) }

func TestQueueRetriesThenDeadLetters(t *testing.T) {
	ctx, cache, now := context.Background(), usagetest.NewCache(), time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	raw := `{"id":"é","n":1}`
	cache.Push(ReceiptQueueKey, raw)
	for attempt := 1; attempt <= 3; attempt++ {
		claimed, ok, err := ClaimJob(ctx, cache, ReceiptsQueue, now)
		if err != nil || !ok || claimed != raw {
			t.Fatalf("claim %d = %q %v %v", attempt, claimed, ok, err)
		}
		if got := cache.Hashes[ReceiptsQueue.HealthKey()]["processingSince"]; got != "1797465600000" {
			t.Fatalf("processingSince = %q", got)
		}
		outcome, err := FailJob(ctx, cache, ReceiptsQueue, raw, false, 3)
		if err != nil {
			t.Fatal(err)
		}
		want := FailRequeued
		if attempt == 3 {
			want = FailDead
		}
		if outcome != want {
			t.Fatalf("attempt %d outcome = %d, want %d", attempt, outcome, want)
		}
	}
	if dead := cache.List(ReceiptsQueue.Dead); len(dead) != 1 || dead[0] != raw {
		t.Fatalf("dead = %v", dead)
	}
	if _, ok := cache.KV[ReceiptsQueue.RetryKey(raw)]; ok {
		t.Fatal("the attempt counter is cleared on dead-lettering")
	}
	if len(cache.List(ReceiptQueueKey)) != 0 || len(cache.List(ReceiptProcessingKey)) != 0 {
		t.Fatal("a dead entry leaves the queue")
	}
	if _, ok, _ := ClaimJob(ctx, cache, ReceiptsQueue, now); ok {
		t.Fatal("empty queue")
	}
}

func TestInvalidEntriesDeadLetterAtOnceAndCompleteClearsAttempts(t *testing.T) {
	ctx, cache, now := context.Background(), usagetest.NewCache(), time.Unix(0, 0)
	cache.Push(BackfillQueueKey, "garbage", "good")
	raw, _, _ := ClaimJob(ctx, cache, BackfillsQueue, now)
	if outcome, _ := FailJob(ctx, cache, BackfillsQueue, raw, true, 3); outcome != FailDead {
		t.Fatalf("invalid outcome = %d", outcome)
	}
	raw, _, _ = ClaimJob(ctx, cache, BackfillsQueue, now)
	_, _ = FailJob(ctx, cache, BackfillsQueue, raw, false, 3)
	raw, _, _ = ClaimJob(ctx, cache, BackfillsQueue, now)
	if err := CompleteJob(ctx, cache, BackfillsQueue, raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.KV[BackfillsQueue.RetryKey("good")]; ok || len(cache.List(BackfillProcessingKey)) != 0 {
		t.Fatal("completion clears processing and attempts")
	}
	if outcome, _ := FailJob(ctx, cache, BackfillsQueue, "good", false, 3); outcome != FailNotClaimed {
		t.Fatal("failing an entry that is no longer claimed changes nothing")
	}
	if !strings.HasPrefix(BackfillsQueue.RetryKey("good"), "cron:ai-usage-backfills:queue:attempts:") {
		t.Fatal("retry key prefix differs")
	}
}

func TestStorageFailuresSurface(t *testing.T) {
	ctx, cache := context.Background(), usagetest.NewCache()
	down := errors.New("connection refused")
	cache.Errors["claim"] = down
	if _, _, err := ClaimJob(ctx, cache, ReceiptsQueue, time.Now()); !errors.Is(err, down) {
		t.Fatalf("claim error = %v", err)
	}
	cache.Errors["fail"] = down
	if _, err := FailJob(ctx, cache, ReceiptsQueue, "x", false, 3); !errors.Is(err, down) {
		t.Fatalf("fail error = %v", err)
	}
}

func TestMonitorQueuesSnapshotsAndAlertsOnce(t *testing.T) {
	ctx, cache, log := context.Background(), usagetest.NewCache(), &recordedLog{}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cache.Push(ReceiptQueueKey, `{"enqueuedAt":"2026-12-17T11:00:00.000Z"}`)
	cache.Push(BackfillsQueue.Dead, "x")
	cache.Hashes[BackfillsQueue.HealthKey()] = map[string]string{"failures": "5", "observedFailures": "1"}
	statuses, err := MonitorQueues(ctx, cache, core.MapVars{}, log, now)
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].OldestAgeSeconds != 3600 || strings.Join(statuses[0].Reasons, ",") != "queue_age" {
		t.Fatalf("receipts = %+v", statuses[0])
	}
	if strings.Join(statuses[1].Reasons, ",") != "dead_letters,repeated_failures" {
		t.Fatalf("backfills = %+v", statuses[1])
	}
	snapshot := cache.KV["ai-usage:queue-health:receipts:snapshot"]
	want := `{"queue":"receipts","pending":1,"processing":0,"dead":0,"oldestAgeSeconds":3600,"processingAgeSeconds":0,"failures":0,"reasons":["queue_age"],"checkedAt":"2026-12-17T12:00:00.000Z"}`
	if snapshot != want || cache.TTL["ai-usage:queue-health:receipts:snapshot"] != "300" {
		t.Fatalf("snapshot = %s", snapshot)
	}
	if cache.Hashes[ReceiptsQueue.HealthKey()]["pendingSince"] != "1797508800000" || cache.Hashes[BackfillsQueue.HealthKey()]["observedFailures"] != "5" {
		t.Fatalf("health hash = %v", cache.Hashes)
	}
	if len(log.entries) != 2 {
		t.Fatalf("one warning per queue, got %v", log.entries)
	}
	if _, err := MonitorQueues(ctx, cache, core.MapVars{"AI_USAGE_QUEUE_MAX_AGE_SECONDS": "7200"}, log, now); err != nil {
		t.Fatal(err)
	}
	if len(log.entries) != 2 {
		t.Fatalf("alerts are rate-limited for 300 s, got %v", log.entries)
	}
}

func TestLockKeyHashesTheJSONPair(t *testing.T) {
	// sha256 of ["1","c"]: the key must not depend on separator ambiguity.
	if LockKey("1:2", "c") == LockKey("1", "2:c") {
		t.Fatal("distinct pairs must not collide")
	}
	if !strings.HasPrefix(LockKey("ñ", "c"), "locks:ai-usage-write:") || len(LockKey("ñ", "c")) != len("locks:ai-usage-write:")+64 {
		t.Fatal("lock key shape differs")
	}
}

func TestWithLockWaitsThenReportsBusy(t *testing.T) {
	cache := usagetest.NewCache()
	clock := usagetest.NewClock(time.Unix(0, 0))
	cache.KV[LockKey("1", "c")] = "someone"
	_, err := WithLock(context.Background(), cache, clock, "1", "c", func(context.Context) (int, error) { return 1, nil })
	if !errors.Is(err, ErrLedgerBusy) || clock.Now().Sub(time.Unix(0, 0)) < 10*time.Second {
		t.Fatalf("busy lock = %v after %v", err, clock.Now())
	}
	delete(cache.KV, LockKey("1", "c"))
	got, err := WithLock(context.Background(), cache, clock, "1", "c", func(context.Context) (int, error) { return 7, nil })
	if err != nil || got != 7 {
		t.Fatalf("lock = %d %v", got, err)
	}
	if _, held := cache.KV[LockKey("1", "c")]; held {
		t.Fatal("the lock is released afterwards")
	}
	cache.Errors["release"] = errors.New("release failed")
	if _, err := WithLock(context.Background(), cache, clock, "1", "c", func(context.Context) (int, error) { return 7, nil }); err == nil {
		t.Fatal("a failed release replaces the result, as in a finally block")
	}
}

func TestLedgerLeaseLossWhileWriting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := usagetest.NewCache()
		key := LockKey("1", "c")
		_, err := WithLock(t.Context(), cache, core.RealClock{}, "1", "c", func(context.Context) (int, error) {
			if err := cache.Do(t.Context(), "SET", key, "replacement").Err(); err != nil {
				return 0, err
			}
			time.Sleep(lockHeartbeat)
			synctest.Wait()
			return 7, nil
		})
		if !errors.Is(err, ErrLeaseLost) || cache.KV[key] != "replacement" {
			t.Fatalf("lost ledger lock = %v, current owner = %q", err, cache.KV[key])
		}
		if got := strings.Join(cache.Calls, ","); got != "set,set,extend,release" {
			t.Fatalf("lock operations = %s", got)
		}
	})
}
