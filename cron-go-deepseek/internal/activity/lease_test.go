package activity

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestLeaseHeartbeatRenewsAndStopsWaitingForInFlight(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	entered := make(chan struct{})
	release := make(chan struct{})
	var renewals atomic.Int64
	hb := StartLeaseHeartbeat(context.Background(), clock, 10*time.Second, func(ctx context.Context) (bool, error) {
		renewals.Add(1)
		close(entered)
		<-release
		return true, nil
	})
	timer := <-clock.timers
	timer <- now
	<-entered

	stopStarted := make(chan struct{})
	stopDone := make(chan struct{})
	go func() {
		close(stopStarted)
		hb.Stop()
		close(stopDone)
	}()
	<-stopStarted
	select {
	case <-stopDone:
		t.Fatal("Stop returned while renewal was in flight")
	default:
	}
	close(release)
	<-stopDone
	if hb.Lost() {
		t.Fatal("successful renewal must not mark lease lost")
	}
	if renewals.Load() != 1 {
		t.Fatalf("renewals = %d, want 1", renewals.Load())
	}
}

func TestLeaseHeartbeatMarksLostAndStopsScheduling(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	done := make(chan struct{})
	hb := StartLeaseHeartbeat(context.Background(), clock, 10*time.Second, func(ctx context.Context) (bool, error) {
		close(done)
		return false, nil
	})
	timer := <-clock.timers
	timer <- now
	<-done
	// Wait for Lost to become visible without sleeping.
	for i := 0; !hb.Lost(); i++ {
		if i > 100000 {
			t.Fatal("lease never became lost")
		}
		runtime.Gosched()
	}
	select {
	case <-clock.timers:
		t.Fatal("lost lease must not schedule another renewal")
	default:
	}
	hb.Stop()
}
