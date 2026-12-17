package duel

import (
	"testing"
	"time"
)

func TestWorkerConfiguration(t *testing.T) {
	if workerName != "duel" || prefix != "duel" || batchMetric != "batch_events" {
		t.Fatal("worker identity drift")
	}
	if dryRunText != "duel: durable battle deadlines, winner announcements and moderator restoration" {
		t.Fatalf("dry run text = %q", dryRunText)
	}
	if idleDelay != 500*time.Millisecond {
		t.Fatalf("idle delay = %v", idleDelay)
	}
	if !hasArg([]string{"--once", "--dry-run"}, "--dry-run") || hasArg([]string{"--once"}, "--dry-run") {
		t.Fatal("hasArg mismatch")
	}
}

func TestServiceDelayAndNilSafety(t *testing.T) {
	service := NewService(nil, nil)
	outcome, err := service.Pass(nil)
	if err != nil || outcome.Events != 0 {
		t.Fatalf("nil pass = %+v %v", outcome, err)
	}
	if got := service.Delay(outcome, nil); got != idleDelay {
		t.Fatalf("delay = %v", got)
	}
	service.Flush()
	var nilService *Service
	nilService.Flush()
}
