package domainevents

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// WakeupChannel is the PUB/SUB hint channel. Hints are best-effort and never a
// durable queue.
const WakeupChannel = "domain-events:wakeup:v1"

const (
	defaultWakeupTimeout = 500 * time.Millisecond
	defaultWakeupRetry   = time.Second
	defaultWakeupIdle    = 30 * time.Second
)

// WakeupClient is the dedicated hint connection contract. Each instance is
// destroyed on failure so pending commands are flushed rather than raced.
type WakeupClient interface {
	OnError(handler func())
	Connect(ctx context.Context) error
	Publish(ctx context.Context, channel, message string) error
	Subscribe(ctx context.Context, channel string, listener func()) error
	Destroy()
}

// WakeupOptions configures the bounded wakeup controller. Tests inject
// CreateClient, Schedule and NewTimer to run fully offline.
type WakeupOptions struct {
	OnWake       func()
	CreateClient func() (WakeupClient, error)
	Timeout      time.Duration
	Retry        time.Duration
	Idle         time.Duration
	Enabled      func() bool
	Schedule     func(func())
	NewTimer     func(time.Duration, func()) func()
}

// DomainEventWakeups mirrors the TypeScript hints-only state machine: one
// connection, one in-flight command, one pending bit and one coalesced retry.
type DomainEventWakeups struct {
	mu        sync.Mutex
	options   WakeupOptions
	timeout   time.Duration
	retry     time.Duration
	idle      time.Duration
	stopped   bool
	listening bool
	ready     bool
	busy      bool
	pending   bool
	retryOn   bool
	scheduled bool
	client    WakeupClient

	deadlineStop func()
	idleStop     func()
	retryStop    func()
}

// NewWakeups returns a stopped controller ready for Start/Publish.
func NewWakeups(options WakeupOptions) *DomainEventWakeups {
	if options.Timeout <= 0 {
		options.Timeout = defaultWakeupTimeout
	}
	if options.Retry <= 0 {
		options.Retry = defaultWakeupRetry
	}
	if options.Idle <= 0 {
		options.Idle = defaultWakeupIdle
	}
	if options.Schedule == nil {
		options.Schedule = func(fn func()) { go fn() }
	}
	if options.NewTimer == nil {
		options.NewTimer = func(d time.Duration, fn func()) func() {
			timer := time.AfterFunc(d, fn)
			return func() { timer.Stop() }
		}
	}
	return &DomainEventWakeups{
		options: options,
		timeout: options.Timeout,
		retry:   options.Retry,
		idle:    options.Idle,
	}
}

func (w *DomainEventWakeups) enabled() bool {
	if w.options.Enabled == nil {
		return true
	}
	return w.options.Enabled()
}

// Start begins the subscriber role. Startup never performs Redis I/O on the
// caller stack.
func (w *DomainEventWakeups) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || !w.enabled() || w.options.OnWake == nil {
		return
	}
	w.listening = true
	w.scheduleLocked()
}

// Publish marks one pending hint bit; cold client creation is deferred and
// coalesced outside the producer acknowledgement path.
func (w *DomainEventWakeups) Publish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || !w.enabled() || w.retryOn || w.options.OnWake != nil {
		return
	}
	w.pending = true
	if w.idleStop != nil {
		w.idleStop()
		w.idleStop = nil
	}
	w.scheduleLocked()
}

func (w *DomainEventWakeups) scheduleLocked() {
	if w.scheduled || w.stopped || w.retryOn || w.busy {
		return
	}
	w.scheduled = true
	schedule := w.options.Schedule
	schedule(func() {
		w.mu.Lock()
		w.scheduled = false
		w.mu.Unlock()
		w.pump()
	})
}

func (w *DomainEventWakeups) createClient() (client WakeupClient, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("wakeup client creation failed: %v", recovered)
		}
	}()
	if w.options.CreateClient == nil {
		return nil, errors.New("wakeup client factory is not configured")
	}
	return w.options.CreateClient()
}

func (w *DomainEventWakeups) pump() {
	w.mu.Lock()
	if w.stopped || w.busy || w.retryOn {
		w.mu.Unlock()
		return
	}
	if w.client == nil {
		client, err := w.createClient()
		if err != nil || client == nil {
			w.mu.Unlock()
			w.failedNoClient()
			return
		}
		w.client = client
		w.ready = false
		client.OnError(func() { w.clientError(client) })
		w.startRunLocked(client, func(ctx context.Context) error {
			return client.Connect(ctx)
		}, func() {
			w.ready = true
			if w.listening {
				w.startRunLocked(client, func(ctx context.Context) error {
					return client.Subscribe(ctx, WakeupChannel, func() {
						w.hint(client)
					})
				}, func() {})
			} else {
				w.scheduleLocked()
			}
		})
		w.mu.Unlock()
		return
	}
	client := w.client
	if w.ready && w.pending {
		w.pending = false
		w.startRunLocked(client, func(ctx context.Context) error {
			return client.Publish(ctx, WakeupChannel, "1")
		}, func() {
			if w.pending {
				w.scheduleLocked()
			} else {
				w.idleStop = w.options.NewTimer(w.idle, func() { w.idleFire(client) })
			}
		})
	}
	w.mu.Unlock()
}

func (w *DomainEventWakeups) startRunLocked(client WakeupClient, op func(context.Context) error, done func()) {
	w.busy = true
	w.deadlineStop = w.options.NewTimer(w.timeout, func() { w.deadlineFire(client) })
	go func() {
		var err error
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = fmt.Errorf("wakeup operation failed: %v", recovered)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), w.timeout)
			defer cancel()
			err = op(ctx)
		}()
		w.completeRun(client, err, done)
	}()
}

func (w *DomainEventWakeups) completeRun(client WakeupClient, err error, done func()) {
	w.mu.Lock()
	if w.client != client {
		w.mu.Unlock()
		safeDestroy(client)
		return
	}
	if w.deadlineStop != nil {
		w.deadlineStop()
		w.deadlineStop = nil
	}
	w.busy = false
	if err != nil {
		old := w.resetLocked()
		w.scheduleRetryLocked()
		w.mu.Unlock()
		safeDestroy(old)
		return
	}
	done()
	w.mu.Unlock()
}

func (w *DomainEventWakeups) deadlineFire(client WakeupClient) {
	w.mu.Lock()
	if w.stopped || w.client != client {
		w.mu.Unlock()
		return
	}
	w.deadlineStop = nil
	old := w.resetLocked()
	w.scheduleRetryLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func (w *DomainEventWakeups) idleFire(client WakeupClient) {
	w.mu.Lock()
	if w.stopped || w.client != client {
		w.mu.Unlock()
		return
	}
	w.idleStop = nil
	old := w.resetLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func (w *DomainEventWakeups) hint(client WakeupClient) {
	w.mu.Lock()
	if w.client != client || w.stopped {
		w.mu.Unlock()
		return
	}
	onWake := w.options.OnWake
	w.mu.Unlock()
	if onWake != nil {
		onWake()
	}
}

func (w *DomainEventWakeups) clientError(client WakeupClient) {
	w.mu.Lock()
	if w.stopped || w.client != client {
		w.mu.Unlock()
		return
	}
	old := w.resetLocked()
	w.scheduleRetryLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func (w *DomainEventWakeups) resetLocked() WakeupClient {
	if w.deadlineStop != nil {
		w.deadlineStop()
		w.deadlineStop = nil
	}
	if w.idleStop != nil {
		w.idleStop()
		w.idleStop = nil
	}
	client := w.client
	w.client = nil
	w.ready = false
	w.busy = false
	w.pending = false
	return client
}

func (w *DomainEventWakeups) scheduleRetryLocked() {
	if w.stopped || w.retryOn {
		return
	}
	w.retryOn = true
	w.retryStop = w.options.NewTimer(w.retry, func() {
		w.mu.Lock()
		w.retryOn = false
		w.retryStop = nil
		if w.listening {
			w.scheduleLocked()
		}
		w.mu.Unlock()
	})
}

func (w *DomainEventWakeups) failedNoClient() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	old := w.resetLocked()
	w.scheduleRetryLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func safeDestroy(client WakeupClient) {
	if client == nil {
		return
	}
	defer func() { _ = recover() }()
	client.Destroy()
}

// Stop cancels timers, destroys the dedicated connection and ignores late
// callbacks.
func (w *DomainEventWakeups) Stop() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	if w.deadlineStop != nil {
		w.deadlineStop()
		w.deadlineStop = nil
	}
	if w.idleStop != nil {
		w.idleStop()
		w.idleStop = nil
	}
	if w.retryStop != nil {
		w.retryStop()
		w.retryStop = nil
	}
	w.retryOn = false
	w.listening = false
	w.scheduled = false
	old := w.client
	w.client = nil
	w.ready = false
	w.busy = false
	w.pending = false
	w.mu.Unlock()
	safeDestroy(old)
}
