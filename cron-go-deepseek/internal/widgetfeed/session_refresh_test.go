package widgetfeed

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type widgetClockTimer struct {
	deadline time.Time
	ch       chan time.Time
}

type widgetClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []widgetClockTimer
}

func newWidgetClock(now time.Time) *widgetClock {
	return &widgetClock{now: now}
}

func (c *widgetClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *widgetClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, widgetClockTimer{deadline: c.now.Add(d), ch: ch})
	return ch
}

func (c *widgetClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	<-c.After(d)
	return nil
}

func (c *widgetClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	remaining := c.timers[:0]
	for _, timer := range c.timers {
		if !timer.deadline.After(c.now) {
			select {
			case timer.ch <- c.now:
			default:
			}
		} else {
			remaining = append(remaining, timer)
		}
	}
	c.timers = remaining
}

type publishedMessage struct {
	channel string
	message string
}

type widgetTransport struct {
	mu       sync.Mutex
	calls    []publishedMessage
	started  chan struct{}
	release  chan struct{}
	block    bool
	blockErr error
	err      error
}

func newWidgetTransport() *widgetTransport {
	return &widgetTransport{started: make(chan struct{}, 8)}
}

func (t *widgetTransport) Publish(ctx context.Context, channel, message string) error {
	t.mu.Lock()
	t.calls = append(t.calls, publishedMessage{channel: channel, message: message})
	block, release, blockErr, err := t.block, t.release, t.blockErr, t.err
	t.mu.Unlock()
	select {
	case t.started <- struct{}{}:
	default:
	}
	if block {
		select {
		case <-release:
			return blockErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (t *widgetTransport) snapshot() []publishedMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]publishedMessage(nil), t.calls...)
}

type widgetLogger struct {
	mu      sync.Mutex
	entries []widgetLogEntry
}

type widgetLogEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

func (l *widgetLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.mu.Lock()
	l.entries = append(l.entries, widgetLogEntry{level: level, worker: worker, message: message, fields: copied, opt: opt})
	l.mu.Unlock()
	return nil
}

func (l *widgetLogger) snapshot() []widgetLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]widgetLogEntry(nil), l.entries...)
}

func waitClosed(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestPublishDuelEndedWireFormatAndMultibyte(t *testing.T) {
	clock := newWidgetClock(time.UnixMilli(1_700_000_000_000).UTC())
	transport := newWidgetTransport()
	logger := &widgetLogger{}
	publisher := NewPublisher(transport, clock, logger)

	publisher.PublishDuel("123", DuelEvent{
		ID:         "run-😀",
		Phase:      "ended",
		Challenger: "Ána😀",
		Opponent:   "相手",
		Mode:       "overlay",
		Winner:     "Ána😀",
		Loser:      "相手",
		EndsAt:     1_700_000_005_000,
	})
	publisher.Flush()

	calls := transport.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d want 1", len(calls))
	}
	if calls[0].channel != WidgetFeedChannel {
		t.Fatalf("channel = %q", calls[0].channel)
	}
	want := `{"channel":"123","type":"duel","data":{"id":"run-😀","phase":"ended","challenger":"Ána😀","opponent":"相手","mode":"overlay","winner":"Ána😀","loser":"相手","endsAt":1700000005000,"at":1700000000000,"test":false},"timestamp":1700000000000}`
	if calls[0].message != want {
		t.Fatalf("message =\n%s\nwant\n%s", calls[0].message, want)
	}
	if len(logger.snapshot()) != 0 {
		t.Fatalf("unexpected logs: %+v", logger.snapshot())
	}
}

func TestPublishDuelStartedHidesWinnerAndLoser(t *testing.T) {
	clock := newWidgetClock(time.UnixMilli(42).UTC())
	transport := newWidgetTransport()
	publisher := NewPublisher(transport, clock, nil)

	publisher.PublishDuel("9", DuelEvent{
		ID: "run-1", Phase: "started", Challenger: "a", Opponent: "b", Mode: "chat", Winner: "ignored", Loser: "ignored", EndsAt: 99,
	})
	publisher.Flush()

	calls := transport.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	want := `{"channel":"9","type":"duel","data":{"id":"run-1","phase":"started","challenger":"a","opponent":"b","mode":"chat","winner":null,"loser":null,"endsAt":99,"at":42,"test":false},"timestamp":42}`
	if calls[0].message != want {
		t.Fatalf("message =\n%s\nwant\n%s", calls[0].message, want)
	}
}

func TestRequestWidgetSessionRefresh(t *testing.T) {
	clock := newWidgetClock(time.UnixMilli(1234).UTC())
	transport := newWidgetTransport()
	publisher := NewPublisher(transport, clock, nil)

	publisher.RequestWidgetSessionRefresh("chan-é")
	publisher.Flush()

	calls := transport.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	want := `{"channel":"chan-é","type":"session.refresh","data":{},"timestamp":1234}`
	if calls[0].message != want {
		t.Fatalf("message =\n%s\nwant\n%s", calls[0].message, want)
	}
}

func TestFlushWaitsForPendingPublish(t *testing.T) {
	clock := newWidgetClock(time.UnixMilli(10).UTC())
	transport := newWidgetTransport()
	transport.block = true
	transport.release = make(chan struct{})
	publisher := NewPublisher(transport, clock, nil)

	publisher.PublishToWidgets("ch", "duel", map[string]any{"id": "x"})
	waitClosed(t, transport.started, "transport start")

	flushed := make(chan struct{})
	go func() {
		publisher.Flush()
		close(flushed)
	}()
	select {
	case <-flushed:
		t.Fatal("Flush returned while publish was pending")
	default:
	}
	close(transport.release)
	waitClosed(t, flushed, "Flush")
}

func TestPublishTimeoutIsCappedAndLogged(t *testing.T) {
	clock := newWidgetClock(time.UnixMilli(50).UTC())
	transport := newWidgetTransport()
	transport.block = true
	transport.release = make(chan struct{})
	logger := &widgetLogger{}
	publisher := NewPublisher(transport, clock, logger)

	publisher.PublishToWidgets("ch", "duel", map[string]any{"id": "x"})
	waitClosed(t, transport.started, "transport start")

	flushed := make(chan struct{})
	go func() {
		publisher.Flush()
		close(flushed)
	}()
	select {
	case <-flushed:
		t.Fatal("Flush returned before timeout")
	default:
	}
	clock.Advance(PublishTimeout)
	waitClosed(t, flushed, "timed out Flush")
	close(transport.release)

	entries := logger.snapshot()
	if len(entries) != 1 {
		t.Fatalf("logs = %+v", entries)
	}
	entry := entries[0]
	if entry.level != platform.LogLevelError || entry.message != "PubSubManager.publish" {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.fields["function"] != "PubSubManager.publish" || entry.fields["channel"] != "ch" {
		t.Fatalf("fields = %+v", entry.fields)
	}
	if entry.opt.Destination != platform.LogDestinationBoth {
		t.Fatalf("destination = %q", entry.opt.Destination)
	}
}

func TestPublishErrorIsSwallowedAndLogged(t *testing.T) {
	clock := newWidgetClock(time.UnixMilli(1).UTC())
	transport := newWidgetTransport()
	transport.err = errors.New("redis down")
	logger := &widgetLogger{}
	publisher := NewPublisher(transport, clock, logger)

	publisher.PublishToWidgets("ch", "duel", map[string]any{"id": "x"})
	publisher.Flush()

	entries := logger.snapshot()
	if len(entries) != 1 {
		t.Fatalf("logs = %+v", entries)
	}
	if entries[0].fields["error"] != "redis down" {
		t.Fatalf("error field = %+v", entries[0].fields)
	}
}

func TestFlushWithoutPendingIsImmediate(t *testing.T) {
	publisher := NewPublisher(newWidgetTransport(), newWidgetClock(time.UnixMilli(1).UTC()), nil)
	publisher.Flush()
	var nilPublisher *Publisher
	nilPublisher.Flush()
	nilPublisher.PublishToWidgets("ch", "duel", map[string]any{})
	nilPublisher.RequestWidgetSessionRefresh("ch")
}
