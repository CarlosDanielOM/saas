package usage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestUsageQueueKeysAndScripts(t *testing.T) {
	now := testTime("2026-09-19T12:00:00Z")
	cache := newFakeCache()
	cache.evalResult = "raw-job"
	raw, err := ClaimUsageJob(context.Background(), cache, UsageQueues[0], now)
	if err != nil || raw != "raw-job" {
		t.Fatalf("claim=%q err=%v", raw, err)
	}
	if len(cache.evalCalls) != 1 {
		t.Fatalf("eval calls %d", len(cache.evalCalls))
	}
	call := cache.evalCalls[0]
	if call.keys[0] != AIUsageReceiptQueueKey || call.keys[1] != AIUsageReceiptProcessingKey ||
		call.keys[2] != "ai-usage:queue-health:receipts" || evalString(call.args[0]) != itoa64(now.UnixMilli()) {
		t.Fatalf("unexpected claim eval %#v", call)
	}
	sum := sha256.Sum256([]byte("raw-job"))
	wantRetry := AIUsageReceiptQueueKey + ":attempts:" + hex.EncodeToString(sum[:])
	if UsageRetryKey(UsageQueues[0], "raw-job") != wantRetry {
		t.Fatal("retry key mismatch")
	}
	if err := CompleteUsageJob(context.Background(), cache, UsageQueues[0], "raw-job"); err != nil {
		t.Fatal(err)
	}
	call = cache.evalCalls[1]
	if call.keys[0] != AIUsageReceiptProcessingKey || call.keys[1] != wantRetry || evalString(call.args[0]) != "raw-job" {
		t.Fatalf("unexpected complete eval %#v", call)
	}
	cache.evalResult = int64(2)
	outcome, err := FailUsageJob(context.Background(), cache, UsageQueues[0], "raw-job", true)
	if err != nil || outcome != 2 {
		t.Fatalf("fail outcome=%d err=%v", outcome, err)
	}
	call = cache.evalCalls[2]
	if call.keys[2] != AIUsageReceiptDeadKey || call.keys[3] != wantRetry || evalString(call.args[1]) != "1" {
		t.Fatalf("unexpected invalid fail eval %#v", call)
	}
	_, err = FailUsageJob(context.Background(), cache, UsageQueues[1], "raw-backfill", false, 7)
	if err != nil {
		t.Fatal(err)
	}
	call = cache.evalCalls[3]
	if call.keys[2] != AIUsageBackfillDeadKey || evalString(call.args[1]) != "7" {
		t.Fatalf("unexpected maxAttempts fail eval %#v", call)
	}
}

func TestMonitorAiUsageQueuesReasonsAndAlertOnce(t *testing.T) {
	now := testTime("2026-09-19T12:00:00Z")
	cache := newFakeCache()
	cache.lists[UsageQueues[0].Queue] = []string{`{"enqueuedAt":"2026-09-19T11:44:50.000Z"}`}
	cache.lists[UsageQueues[0].Dead] = []string{`{"id":"dead"}`}
	cache.hashes["ai-usage:queue-health:receipts"] = map[string]string{
		"failures": "3", "observedFailures": "0",
	}
	warns := 0
	statuses, err := MonitorAiUsageQueues(context.Background(), cache, MonitorConfig{
		Now: now,
		Warn: func(ctx context.Context, status QueueStatus) error {
			warns++
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 {
		t.Fatalf("statuses %#v", statuses)
	}
	receipts := statuses[0]
	if receipts.Queue != "receipts" || receipts.Pending != 1 || receipts.Dead != 1 ||
		receipts.OldestAgeSeconds != 910 || receipts.Failures != 3 {
		t.Fatalf("unexpected status %#v", receipts)
	}
	want := map[string]bool{"queue_age": true, "dead_letters": true, "repeated_failures": true}
	for _, reason := range receipts.Reasons {
		delete(want, reason)
	}
	if len(want) != 0 || warns != 1 {
		t.Fatalf("missing reasons %v warns=%d status=%#v", want, warns, receipts)
	}
	if _, ok := cache.values["ai-usage:queue-health:receipts:snapshot"]; !ok {
		t.Fatal("snapshot missing")
	}
	if cache.hashes["ai-usage:queue-health:receipts"]["observedFailures"] != "3" {
		t.Fatalf("observedFailures not stored: %#v", cache.hashes["ai-usage:queue-health:receipts"])
	}
	statuses, err = MonitorAiUsageQueues(context.Background(), cache, MonitorConfig{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 || statuses[0].ProcessingAgeSeconds != 0 {
		t.Fatalf("unexpected second statuses %#v", statuses)
	}
}
