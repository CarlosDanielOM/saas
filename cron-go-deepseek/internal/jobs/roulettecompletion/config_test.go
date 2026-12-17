package roulettecompletion

import (
	"errors"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestWorkerIdentityAndReadyDelay(t *testing.T) {
	if workerName != "roulette-completion" || prefix != "roulette_completion" || batchMetric != "batch_channels" {
		t.Fatalf("worker identity drifted: %q %q %q", workerName, prefix, batchMetric)
	}
	if dryRunText != "roulette-completion: durable Mongo deadlines, no external providers" {
		t.Fatalf("dry-run text = %q", dryRunText)
	}
	if watchdog != 20*time.Second || idleDelay != time.Second {
		t.Fatalf("watchdog=%v idle=%v", watchdog, idleDelay)
	}
	svc := NewService(nil, nil)
	if got := svc.Delay(platform.Outcome{Ready: true}, nil); got != 0 {
		t.Fatalf("ready delay = %v", got)
	}
	if got := svc.Delay(platform.Outcome{Ready: true}, errors.New("failed")); got != time.Second {
		t.Fatalf("failed delay = %v", got)
	}
	if got := svc.Delay(platform.Outcome{Ready: false}, nil); got != time.Second {
		t.Fatalf("idle delay = %v", got)
	}
}
