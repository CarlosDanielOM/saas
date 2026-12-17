package mongo

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/event"
)

const (
	maxPendingSpans    = 1000
	commandSpanKind    = "database"
	databaseSpanPrefix = "mongo."
)

// Command names excluded from database spans, matching mongodb.database.ts.
var ignoredCommands = map[string]struct{}{
	"hello":        {},
	"ismaster":     {},
	"saslstart":    {},
	"saslcontinue": {},
	"authenticate": {},
	"endsessions":  {},
}

type pendingCommand struct {
	name    string
	started time.Time
	ctx     context.Context
}

// commandSpanTracker is the pure span state shared by command monitor
// callbacks and offline tests. It bounds pending commands and reports one
// duration metric per finished command.
type commandSpanTracker struct {
	mu         sync.Mutex
	pending    map[int64]pendingCommand
	now        func() time.Time
	observe    func(kind, name string, value float64, outcome, channel string)
	recordSpan func(ctx context.Context, event platform.SpanEvent)
	enabled    atomic.Bool
}

func newCommandSpanTracker(metrics platform.Metrics) *commandSpanTracker {
	tracker := &commandSpanTracker{
		pending: make(map[int64]pendingCommand),
		now:     time.Now,
	}
	if metrics != nil {
		tracker.observe = metrics.Observe
		if recorder, ok := metrics.(platform.SpanRecorder); ok {
			tracker.recordSpan = recorder.RecordSpan
		}
	}
	return tracker
}

func (t *commandSpanTracker) enable() {
	if t != nil {
		t.enabled.Store(true)
	}
}

func (t *commandSpanTracker) started(requestID int64, commandName string) {
	t.startedContext(context.Background(), requestID, commandName)
}

func (t *commandSpanTracker) startedContext(ctx context.Context, requestID int64, commandName string) {
	if t == nil || !t.enabled.Load() || isIgnoredCommand(commandName) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t.mu.Lock()
	if t.pending == nil {
		t.pending = make(map[int64]pendingCommand)
	}
	if len(t.pending) < maxPendingSpans {
		t.pending[requestID] = pendingCommand{
			name:    databaseSpanPrefix + commandName,
			started: t.now(),
			ctx:     ctx,
		}
	}
	t.mu.Unlock()
}

func (t *commandSpanTracker) finished(requestID int64, outcome string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	entry, ok := t.pending[requestID]
	if ok {
		delete(t.pending, requestID)
	}
	t.mu.Unlock()
	if !ok {
		return
	}
	elapsed := float64(t.now().Sub(entry.started)) / float64(time.Millisecond)
	if t.observe != nil {
		t.observe(commandSpanKind, entry.name, elapsed, outcome, "")
	}
	if t.recordSpan != nil {
		if elapsed < 0 {
			elapsed = 0
		}
		t.recordSpan(entry.ctx, platform.SpanEvent{
			At:       entry.started.UnixMilli(),
			Duration: elapsed,
			Kind:     commandSpanKind,
			Name:     entry.name,
			Outcome:  outcome,
			Channel:  platform.ChannelFromContext(entry.ctx),
		})
	}
}

func isIgnoredCommand(commandName string) bool {
	_, ok := ignoredCommands[strings.ToLower(commandName)]
	return ok
}

func newCommandMonitor(tracker *commandSpanTracker) *event.CommandMonitor {
	return &event.CommandMonitor{
		Started: func(ctx context.Context, e *event.CommandStartedEvent) {
			if e == nil {
				return
			}
			tracker.startedContext(ctx, e.RequestID, e.CommandName)
		},
		Succeeded: func(_ context.Context, e *event.CommandSucceededEvent) {
			if e == nil {
				return
			}
			tracker.finished(e.RequestID, "ok")
		},
		Failed: func(_ context.Context, e *event.CommandFailedEvent) {
			if e == nil {
				return
			}
			tracker.finished(e.RequestID, "error")
		},
	}
}
