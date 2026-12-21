package domainevents

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
)

type signal chan struct{}

func (s signal) post() {
	select {
	case s <- struct{}{}:
	default:
	}
}
func (s signal) wait(ctx context.Context, clock core.Clock, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-s:
	case <-clock.After(d):
	}
}

// Let the results of several consumers share one archive write.
const completionDelay = 75 * time.Millisecond

// waitOr also returns shortly after a consumer finishes a drain. Consumers
// only report drains that did something, so an idle queue stays idle.
func (s signal) waitOr(ctx context.Context, clock core.Clock, d time.Duration, completed signal) {
	deadline := clock.Now().Add(d)
	select {
	case <-ctx.Done():
	case <-s:
	case <-clock.After(d):
	case <-completed:
		if left := deadline.Sub(clock.Now()); left > 0 {
			s.wait(ctx, clock, min(left, completionDelay))
		}
		select {
		case <-completed:
		default:
		}
	}
}

const wakeChannel = "domain-events:wakeup:v1"
const hintTimeout = 500 * time.Millisecond

// Wakeups use their own connection. Lost hints never block polling.
// Delivery claims still require the separate Valkey queue connection.
func listen(ctx context.Context, env *core.Env, wake signal) {
	for ctx.Err() == nil {
		subscribe(ctx, env.Vars, wake)
		if env.Clock.Sleep(ctx, time.Second) != nil {
			return
		}
	}
}

func subscribe(ctx context.Context, vars core.Vars, wake signal) {
	opts, err := core.RedisOptions(vars)
	if err != nil {
		return
	}
	opts.PoolSize = 1
	opts.DialTimeout = hintTimeout
	opts.ReadTimeout = hintTimeout
	opts.WriteTimeout = hintTimeout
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
	sub := client.Subscribe(setup, wakeChannel)
	defer sub.Close()
	reply, err := sub.ReceiveTimeout(setup, hintTimeout)
	if err != nil {
		return
	}
	ack, ok := reply.(*redis.Subscription)
	if !ok || ack.Kind != "subscribe" || ack.Channel != wakeChannel {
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
		if hint, ok := msg.(*redis.Message); ok && hint.Channel == wakeChannel {
			wake.post()
		}
	}
}
