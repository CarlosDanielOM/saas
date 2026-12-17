package mongo

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/event"
)

func TestCommandSpanTrackerSuccessFailureAndSkips(t *testing.T) {
	var observed []observation
	tracker := newCommandSpanTracker(nil)
	tracker.observe = func(kind, name string, value float64, outcome, channel string) {
		observed = append(observed, observation{kind: kind, name: name, value: value, outcome: outcome, channel: channel})
	}
	now := time.Unix(1000, 0)
	tracker.now = func() time.Time { return now }

	// Disabled trackers ignore commands.
	tracker.started(1, "find")
	now = now.Add(5 * time.Millisecond)
	tracker.finished(1, "ok")
	if len(observed) != 0 {
		t.Fatalf("disabled tracker recorded observations: %+v", observed)
	}

	tracker.enable()
	tracker.started(2, "find")
	now = now.Add(25 * time.Millisecond)
	tracker.finished(2, "ok")

	tracker.started(3, "insert")
	now = now.Add(3 * time.Millisecond)
	tracker.finished(3, "error")

	// Duplicate finish and unknown request IDs emit nothing.
	tracker.finished(2, "ok")
	tracker.finished(99, "ok")

	// Handshake/administrative commands are ignored.
	for _, name := range []string{"hello", "isMaster", "saslStart", "saslContinue", "authenticate", "endSessions"} {
		tracker.started(10, name)
		now = now.Add(time.Millisecond)
		tracker.finished(10, "ok")
	}

	if len(observed) != 2 {
		t.Fatalf("observations = %+v, want 2", observed)
	}
	if got := observed[0]; got.kind != "database" || got.name != "mongo.find" || got.value != 25 || got.outcome != "ok" || got.channel != "" {
		t.Fatalf("unexpected success observation: %+v", got)
	}
	if got := observed[1]; got.kind != "database" || got.name != "mongo.insert" || got.value != 3 || got.outcome != "error" || got.channel != "" {
		t.Fatalf("unexpected failure observation: %+v", got)
	}
}

func TestCommandSpanTrackerBoundsPendingCommands(t *testing.T) {
	tracker := newCommandSpanTracker(nil)
	tracker.observe = func(kind, name string, value float64, outcome, channel string) {}
	tracker.now = func() time.Time { return time.Unix(0, 0) }
	tracker.enable()
	for i := int64(0); i < maxPendingSpans; i++ {
		tracker.started(i, "find")
	}
	tracker.started(maxPendingSpans+1, "find")
	tracker.mu.Lock()
	pending := len(tracker.pending)
	_, overflowTracked := tracker.pending[maxPendingSpans+1]
	tracker.mu.Unlock()
	if pending != maxPendingSpans || overflowTracked {
		t.Fatalf("pending=%d overflowTracked=%v, want %d/false", pending, overflowTracked, maxPendingSpans)
	}
}

func TestCommandMonitorWiresCallbacks(t *testing.T) {
	var observed []observation
	tracker := newCommandSpanTracker(nil)
	tracker.observe = func(kind, name string, value float64, outcome, channel string) {
		observed = append(observed, observation{kind: kind, name: name, value: value, outcome: outcome, channel: channel})
	}
	now := time.Unix(50, 0)
	tracker.now = func() time.Time { return now }
	tracker.enable()
	monitor := newCommandMonitor(tracker)
	monitor.Started(context.Background(), &event.CommandStartedEvent{RequestID: 7, CommandName: "aggregate"})
	now = now.Add(7 * time.Millisecond)
	monitor.Failed(context.Background(), &event.CommandFailedEvent{
		CommandFinishedEvent: event.CommandFinishedEvent{RequestID: 7, CommandName: "aggregate"},
	})
	if len(observed) != 1 || observed[0].name != "mongo.aggregate" || observed[0].value != 7 || observed[0].outcome != "error" {
		t.Fatalf("unexpected monitor observations: %+v", observed)
	}
	// Nil events are ignored.
	monitor.Started(context.Background(), nil)
	monitor.Succeeded(context.Background(), nil)
	monitor.Failed(context.Background(), nil)
}

func TestNewCommandSpanTrackerUsesMetrics(t *testing.T) {
	metrics := &fakeMetrics{}
	tracker := newCommandSpanTracker(metrics)
	tracker.now = func() time.Time { return time.Unix(0, 0) }
	tracker.enable()
	tracker.started(1, "count")
	tracker.now = func() time.Time { return time.Unix(0, int64(2*time.Millisecond)) }
	tracker.finished(1, "ok")
	got := metrics.snapshot()
	if len(got) != 1 || got[0].name != "mongo.count" || got[0].value != 2 {
		t.Fatalf("unexpected metrics observations: %+v", got)
	}
}
