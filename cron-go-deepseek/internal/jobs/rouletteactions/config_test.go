package rouletteactions

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestWorkerIdentityFixedDelayAndStoreGuard(t *testing.T) {
	if workerName != "roulette-actions" || prefix != "roulette-actions" || batchMetric != "batch_channels" {
		t.Fatalf("worker identity drifted: %q %q %q", workerName, prefix, batchMetric)
	}
	if dryRunText != "roulette-actions: durable, single-claim winner AST execution" {
		t.Fatalf("dry-run text = %q", dryRunText)
	}
	if idleDelay != time.Second {
		t.Fatalf("idle delay = %v", idleDelay)
	}
	svc := NewService(nil, nil, nil, nil, nil)
	if got := svc.Delay(platform.Outcome{}, nil); got != time.Second {
		t.Fatalf("delay = %v", got)
	}
	outcome, err := svc.Pass(context.Background())
	if err == nil || outcome.Events != 0 {
		t.Fatalf("nil store pass = %#v err=%v", outcome, err)
	}
}
