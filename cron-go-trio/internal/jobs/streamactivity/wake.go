package streamactivity

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
)

// Captures publish "1" on activity.StreamWakeChannel after a new outbox row
// is journaled. A hint only ends the idle wait early: lost or absent hints,
// including a cache outage, leave the authoritative poll unchanged.
const hintTimeout = 500 * time.Millisecond

type waker struct {
	signal chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
}

// listen uses a dedicated connection so the shared client is never blocked.
// Without a configured cache there is nothing to listen to.
func listen(stop context.Context, env *core.Env) *waker {
	if env.Vars == nil || strings.EqualFold(env.Vars.Get("DOMAIN_EVENTS_WAKEUPS_ENABLED"), "false") {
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
			w.subscribe(ctx, &o)
			if env.Clock.Sleep(ctx, time.Second) != nil {
				return
			}
		}
	}()
	return w
}

func (w *waker) subscribe(ctx context.Context, opts *redis.Options) {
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
	sub := client.Subscribe(setup, activity.StreamWakeChannel)
	defer sub.Close()
	reply, err := sub.ReceiveTimeout(setup, hintTimeout)
	if err != nil {
		return
	}
	if ack, ok := reply.(*redis.Subscription); !ok || ack.Kind != "subscribe" || ack.Channel != activity.StreamWakeChannel {
		return
	}
	cancel()
	// Hints sent while unsubscribed are lost: look once now.
	w.post()
	stop := context.AfterFunc(ctx, func() { _ = sub.Close() })
	defer stop()
	for ctx.Err() == nil {
		msg, err := sub.Receive(ctx)
		if err != nil {
			return
		}
		if hint, ok := msg.(*redis.Message); ok && hint.Channel == activity.StreamWakeChannel && hint.Payload == "1" {
			w.post()
		}
	}
}

// post keeps at most one pending hint.
func (w *waker) post() {
	select {
	case w.signal <- struct{}{}:
	default:
	}
}

// begin runs at the start of every pass: the pass reads everything a hint
// sent before it could announce.
func (w *waker) begin() {
	if w == nil {
		return
	}
	select {
	case <-w.signal:
	default:
	}
}

// wait blocks until the deadline, a hint or shutdown and returns the loop's
// remaining delay.
func (w *waker) wait(stop context.Context, clock core.Clock, d time.Duration) time.Duration {
	if w == nil || d <= 0 {
		return d
	}
	select {
	case <-stop.Done():
	case <-clock.After(d):
	case <-w.signal:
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
