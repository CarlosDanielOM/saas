package goals

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/widgetfeed"
	"github.com/redis/go-redis/v9"
)

// Projectors publish session.refresh after writing a contribution, and goal
// edits publish it too. Hints only shorten the wait. Lost or absent hints,
// including a cache outage, leave the authoritative poll unchanged.
const (
	hintTimeout = 500 * time.Millisecond
	duty        = 5 // hinted passes keep the worker busy at most a fifth of the time
)

type waker struct {
	signal  chan struct{}
	mu      sync.Mutex
	pending string
	many    bool
	done    chan struct{}
	cancel  context.CancelFunc
	began   time.Time // start of the pass that just ended
}

// listen uses a dedicated connection so the shared client is never blocked.
// Without a configured cache there is nothing to listen to.
func listen(stop context.Context, env *core.Env, watched func(string) bool) *waker {
	if env.Vars == nil {
		return nil
	}
	opts, err := core.RedisOptions(env.Vars)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(stop)
	w := &waker{signal: make(chan struct{}, 1), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(w.done)
		for ctx.Err() == nil {
			o := *opts // subscribe adjusts its own copy
			w.subscribe(ctx, &o, watched)
			if env.Clock.Sleep(ctx, time.Second) != nil {
				return
			}
		}
	}()
	return w
}

func (w *waker) subscribe(ctx context.Context, opts *redis.Options, watched func(string) bool) {
	opts.PoolSize = 1
	opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout = hintTimeout, hintTimeout, hintTimeout
	var dialed atomic.Bool
	opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		// Reconnect only via listen, after the cooldown.
		if !dialed.CompareAndSwap(false, true) {
			return nil, errors.New("hint connection closed")
		}
		return (&net.Dialer{Timeout: hintTimeout}).DialContext(ctx, network, addr)
	}
	client := redis.NewClient(opts)
	defer client.Close()
	setup, cancel := context.WithTimeout(ctx, hintTimeout)
	defer cancel()
	sub := client.Subscribe(setup, widgetfeed.Channel)
	defer sub.Close()
	reply, err := sub.ReceiveTimeout(setup, hintTimeout)
	if err != nil {
		return
	}
	if ack, ok := reply.(*redis.Subscription); !ok || ack.Kind != "subscribe" || ack.Channel != widgetfeed.Channel {
		return
	}
	cancel()
	stop := context.AfterFunc(ctx, func() { _ = sub.Close() })
	defer stop()
	for ctx.Err() == nil {
		msg, err := sub.Receive(ctx)
		if err != nil {
			return
		}
		if hint, ok := msg.(*redis.Message); ok && hint.Channel == widgetfeed.Channel {
			if id := refreshID(hint.Payload); id != "" && watched(id) {
				w.post(id)
			}
		}
	}
}

// A single channel can use a targeted read. A burst across channels
// triggers a full check, keeping the pending queue constant in size.
func (w *waker) post(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.many = w.many || (w.pending != "" && w.pending != id)
	w.pending = id
	select {
	case w.signal <- struct{}{}:
	default:
	}
}

// begin runs on every pass, including consecutive catch-up passes with
// no intervening wait. Only the last pass contributes to the hint budget.
func (w *waker) begin(clock core.Clock) string {
	if w == nil {
		return ""
	}
	w.began = clock.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.signal:
	default:
	}
	id := w.pending
	if w.many {
		id = ""
	}
	w.pending, w.many = "", false
	return id
}

// The shared feed also carries chat and alerts. Decode only refreshes.
func refreshID(payload string) string {
	if !strings.Contains(payload, `"session.refresh"`) {
		return ""
	}
	var hint struct{ Channel, Type string }
	if json.Unmarshal([]byte(payload), &hint) != nil || hint.Type != "session.refresh" {
		return ""
	}
	return hint.Channel
}

// hold is how long a hint arriving at now waits. Throttle bursts in proportion
// to actual database work, without a fixed delay on light workloads.
func hold(began, now time.Time, ran time.Duration) time.Duration {
	if began.IsZero() {
		return 0
	}
	return duty*ran - now.Sub(began)
}

// wait blocks until the deadline, a hint or shutdown and returns the loop's
// remaining delay. Deadlines and catch-up passes never wait for hints.
func (w *waker) wait(stop context.Context, clock core.Clock, d time.Duration) time.Duration {
	if w == nil || d <= 0 {
		return d
	}
	ran := clock.Now().Sub(w.began)
	timer := clock.After(d)
	select {
	case <-stop.Done():
	case <-timer:
	case <-w.signal:
		if gap := hold(w.began, clock.Now(), ran); gap > 0 {
			select {
			case <-stop.Done():
			case <-timer:
			case <-clock.After(gap):
			}
		}
	}
	return 0
}

func (w *waker) close(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.cancel()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
