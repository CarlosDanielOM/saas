package domainevents

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	for i := 0; i < 100000; i++ {
		if condition() {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("condition was not reached")
}

type fakeScheduler struct {
	mu    sync.Mutex
	queue []func()
}

func (s *fakeScheduler) schedule(fn func()) {
	s.mu.Lock()
	s.queue = append(s.queue, fn)
	s.mu.Unlock()
}

func (s *fakeScheduler) runOne() bool {
	s.mu.Lock()
	if len(s.queue) == 0 {
		s.mu.Unlock()
		return false
	}
	fn := s.queue[0]
	s.queue = s.queue[1:]
	s.mu.Unlock()
	fn()
	return true
}

func (s *fakeScheduler) length() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue)
}

type fakeTimerHandle struct {
	duration time.Duration
	fn       func()
	stopped  bool
	fired    bool
}

type fakeTimers struct {
	mu     sync.Mutex
	timers []*fakeTimerHandle
}

func (f *fakeTimers) NewTimer(d time.Duration, fn func()) func() {
	handle := &fakeTimerHandle{duration: d, fn: fn}
	f.mu.Lock()
	f.timers = append(f.timers, handle)
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		handle.stopped = true
		f.mu.Unlock()
	}
}

func (f *fakeTimers) Fire(d time.Duration) bool {
	f.mu.Lock()
	var selected *fakeTimerHandle
	for _, handle := range f.timers {
		if !handle.stopped && !handle.fired && handle.duration == d {
			selected = handle
			handle.fired = true
			break
		}
	}
	f.mu.Unlock()
	if selected == nil {
		return false
	}
	selected.fn()
	return true
}

func (f *fakeTimers) Has(d time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, handle := range f.timers {
		if !handle.stopped && !handle.fired && handle.duration == d {
			return true
		}
	}
	return false
}

type fakeWakeupClient struct {
	mu            sync.Mutex
	onError       func()
	connectFn     func(context.Context) error
	publishFn     func(context.Context, string, string) error
	subscribeFn   func(context.Context, string, func()) error
	connects      int
	publishes     []string
	subscriptions []string
	listener      func()
	destroys      int
}

func (c *fakeWakeupClient) OnError(handler func()) {
	c.mu.Lock()
	c.onError = handler
	c.mu.Unlock()
}

func (c *fakeWakeupClient) Connect(ctx context.Context) error {
	c.mu.Lock()
	c.connects++
	fn := c.connectFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return nil
}

func (c *fakeWakeupClient) Publish(ctx context.Context, channel, message string) error {
	c.mu.Lock()
	c.publishes = append(c.publishes, channel+":"+message)
	fn := c.publishFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, channel, message)
	}
	return nil
}

func (c *fakeWakeupClient) Subscribe(ctx context.Context, channel string, listener func()) error {
	c.mu.Lock()
	c.subscriptions = append(c.subscriptions, channel)
	c.listener = listener
	fn := c.subscribeFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, channel, listener)
	}
	return nil
}

func (c *fakeWakeupClient) Destroy() {
	c.mu.Lock()
	c.destroys++
	c.mu.Unlock()
}

func (c *fakeWakeupClient) snapshot() (connects int, produces []string, subscriptions []string, destroys int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connects, append([]string(nil), c.publishes...), append([]string(nil), c.subscriptions...), c.destroys
}

func TestWakeupsColdPublishCoalescesAndReleasesIdleConnection(t *testing.T) {
	scheduler := &fakeScheduler{}
	timers := &fakeTimers{}
	var mu sync.Mutex
	var clients []*fakeWakeupClient
	create := func() (WakeupClient, error) {
		client := &fakeWakeupClient{}
		mu.Lock()
		clients = append(clients, client)
		mu.Unlock()
		return client, nil
	}
	wakeups := NewWakeups(WakeupOptions{
		CreateClient: create,
		Schedule:     scheduler.schedule,
		NewTimer:     timers.NewTimer,
	})
	for i := 0; i < 10_000; i++ {
		wakeups.Publish()
	}
	mu.Lock()
	clientCount := len(clients)
	mu.Unlock()
	if clientCount != 0 || scheduler.length() != 1 {
		t.Fatalf("cold publish clients=%d scheduled=%d", clientCount, scheduler.length())
	}
	if !scheduler.runOne() {
		t.Fatal("no scheduled cold publication")
	}
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(clients) == 1
	})
	waitUntil(t, func() bool { return scheduler.length() > 0 })
	if !scheduler.runOne() {
		t.Fatal("no scheduled publish after connect")
	}
	waitUntil(t, func() bool {
		mu.Lock()
		client := clients[0]
		mu.Unlock()
		_, publishes, _, _ := client.snapshot()
		return len(publishes) == 1
	})
	waitUntil(t, func() bool { return timers.Has(30 * time.Second) })
	mu.Lock()
	client := clients[0]
	mu.Unlock()
	_, publishes, _, _ := client.snapshot()
	if len(publishes) != 1 || publishes[0] != WakeupChannel+":1" {
		t.Fatalf("publishes = %v", publishes)
	}
	wakeups.Stop()
	_, _, _, destroys := client.snapshot()
	if destroys == 0 {
		t.Fatal("stop did not destroy idle connection")
	}
	// A stopped publisher accepts nothing.
	wakeups.Publish()
	if scheduler.length() != 0 {
		t.Fatal("stopped wakeups scheduled work")
	}
}

func TestWakeupsBurstDuringInFlightCoalescesToOneFollowup(t *testing.T) {
	scheduler := &fakeScheduler{}
	timers := &fakeTimers{}
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	client := &fakeWakeupClient{
		publishFn: func(context.Context, string, string) error {
			started <- struct{}{}
			<-release
			return nil
		},
	}
	wakeups := NewWakeups(WakeupOptions{
		CreateClient: func() (WakeupClient, error) { return client, nil },
		Schedule:     scheduler.schedule,
		NewTimer:     timers.NewTimer,
	})
	wakeups.Publish()
	scheduler.runOne()
	waitUntil(t, func() bool { return scheduler.length() > 0 })
	scheduler.runOne()
	<-started
	for i := 0; i < 10_000; i++ {
		wakeups.Publish()
	}
	if scheduler.length() != 0 {
		t.Fatalf("busy publisher scheduled %d follow-ups", scheduler.length())
	}
	release <- struct{}{}
	waitUntil(t, func() bool { return scheduler.length() > 0 })
	if scheduler.length() != 1 {
		t.Fatalf("coalesced follow-ups = %d", scheduler.length())
	}
	scheduler.runOne()
	<-started
	release <- struct{}{}
	waitUntil(t, func() bool {
		_, publishes, _, _ := client.snapshot()
		return len(publishes) == 2
	})
	waitUntil(t, func() bool { return timers.Has(30 * time.Second) })
	wakeups.Stop()
	_, publishes, _, _ := client.snapshot()
	if len(publishes) != 2 {
		t.Fatalf("publishes = %d, want 2", len(publishes))
	}
}

func TestWakeupsTimeoutDestroysDropsHintsAndReconnectsAfterRetry(t *testing.T) {
	scheduler := &fakeScheduler{}
	timers := &fakeTimers{}
	connectStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	var clients []*fakeWakeupClient
	create := func() (WakeupClient, error) {
		client := &fakeWakeupClient{
			connectFn: func(context.Context) error {
				connectStarted <- struct{}{}
				<-release
				return nil
			},
		}
		mu.Lock()
		clients = append(clients, client)
		mu.Unlock()
		return client, nil
	}
	wakeups := NewWakeups(WakeupOptions{
		CreateClient: create,
		Schedule:     scheduler.schedule,
		NewTimer:     timers.NewTimer,
	})
	wakeups.Publish()
	scheduler.runOne()
	<-connectStarted
	if !timers.Fire(500 * time.Millisecond) {
		t.Fatal("timeout timer did not fire")
	}
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		_, _, _, destroys := clients[0].snapshot()
		return destroys > 0
	})
	waitUntil(t, func() bool { return timers.Has(time.Second) })
	// Hints during the retry cooldown are dropped (no retained events).
	wakeups.Publish()
	if scheduler.length() != 0 {
		t.Fatal("hint scheduled during retry cooldown")
	}
	timers.Fire(time.Second)
	if scheduler.length() != 0 {
		t.Fatal("failed publisher retained work to replay after retry")
	}
	close(release)
	wakeups.Publish()
	waitUntil(t, func() bool { return scheduler.length() > 0 })
	scheduler.runOne()
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(clients) == 2
	})
	waitUntil(t, func() bool { return scheduler.length() > 0 })
	scheduler.runOne()
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		_, publishes, _, _ := clients[1].snapshot()
		return len(publishes) == 1
	})
	wakeups.Stop()
}

func TestWakeupsSubscriberHintsAndStop(t *testing.T) {
	scheduler := &fakeScheduler{}
	timers := &fakeTimers{}
	client := &fakeWakeupClient{}
	wakes := make(chan struct{}, 2)
	wakeups := NewWakeups(WakeupOptions{
		OnWake:       func() { wakes <- struct{}{} },
		CreateClient: func() (WakeupClient, error) { return client, nil },
		Schedule:     scheduler.schedule,
		NewTimer:     timers.NewTimer,
	})
	wakeups.Start()
	scheduler.runOne()
	waitUntil(t, func() bool {
		_, _, subscriptions, _ := client.snapshot()
		return len(subscriptions) == 1
	})
	_, _, subscriptions, _ := client.snapshot()
	if subscriptions[0] != WakeupChannel {
		t.Fatalf("subscription = %v", subscriptions)
	}
	client.mu.Lock()
	listener := client.listener
	client.mu.Unlock()
	listener()
	select {
	case <-wakes:
	default:
		t.Fatal("subscriber hint did not wake")
	}
	wakeups.Stop()
	_, _, _, destroys := client.snapshot()
	if destroys == 0 {
		t.Fatal("stop did not destroy subscriber client")
	}
	listener()
	select {
	case <-wakes:
		t.Fatal("late hint after stop woke callback")
	default:
	}
}

func TestWakeupsDisabledAndFactoryFailureBounded(t *testing.T) {
	scheduler := &fakeScheduler{}
	timers := &fakeTimers{}
	wakeups := NewWakeups(WakeupOptions{
		Enabled:      func() bool { return false },
		CreateClient: func() (WakeupClient, error) { t.Fatal("disabled wakeups created a client"); return nil, nil },
		Schedule:     scheduler.schedule,
		NewTimer:     timers.NewTimer,
	})
	wakeups.Start()
	wakeups.Publish()
	if scheduler.length() != 0 {
		t.Fatal("disabled wakeups scheduled work")
	}
	wakeups.Stop()

	broken := NewWakeups(WakeupOptions{
		CreateClient: func() (WakeupClient, error) { return nil, errors.New("invalid URL") },
		Schedule:     scheduler.schedule,
		NewTimer:     timers.NewTimer,
	})
	broken.Publish()
	scheduler.runOne()
	waitUntil(t, func() bool { return timers.Has(time.Second) })
	broken.Stop()
}

func TestPollSignalLatchCoalesceTimeoutAndStop(t *testing.T) {
	clock := newFakeClock(time.UnixMilli(0))
	signal := NewPollSignal()
	for i := 0; i < 10_000; i++ {
		signal.Wake()
	}
	signal.Wait(context.Background(), clock, time.Second)
	// The latch is cleared after one wait.
	done := make(chan struct{})
	go func() {
		signal.Wait(context.Background(), clock, time.Second)
		close(done)
	}()
	<-clock.registered
	select {
	case <-done:
		t.Fatal("retained hint queue woke a second wait")
	default:
	}
	clock.Advance(time.Second)
	<-done

	// A hint arriving while waiting wakes immediately.
	done = make(chan struct{})
	go func() {
		signal.Wait(context.Background(), clock, time.Second)
		close(done)
	}()
	<-clock.registered
	signal.Wake()
	<-done

	// Stop resolves a waiting latch and future waits immediately.
	done = make(chan struct{})
	go func() {
		signal.Wait(context.Background(), clock, time.Second)
		close(done)
	}()
	<-clock.registered
	signal.Stop()
	<-done
	signal.Wait(context.Background(), clock, time.Second)
	signal.Wake()
}
