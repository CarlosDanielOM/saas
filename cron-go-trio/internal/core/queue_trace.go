package core

import (
	"context"
	"errors"
	"regexp"
	"time"
)

var (
	channelPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)
	tracePattern   = regexp.MustCompile(`^[a-f0-9]{32}$`)
	spanPattern    = regexp.MustCompile(`^[a-f0-9]{16}$`)
)

type traceKey struct{}

func (parent trace) child() trace {
	return trace{id: parent.id, span: randomHex(8), parent: parent.span, sampled: parent.sampled, channel: parent.channel}
}

func childTrace(ctx context.Context) trace {
	if parent, ok := ctx.Value(traceKey{}).(trace); ok {
		return parent.child()
	}
	return trace{}
}

func restoredTrace(saved Fields) trace {
	id, _ := saved["traceId"].(string)
	span, _ := saved["spanId"].(string)
	if !tracePattern.MatchString(id) || !spanPattern.MatchString(span) {
		return newTrace()
	}
	return trace{id: id, span: span, sampled: saved["sampled"] == true}
}

func observeChannel(e *Env, kind, name string, value float64, outcome, channel string, at time.Time) {
	if t, ok := e.Metrics.(*telemetry); ok {
		if t.active.Load() {
			t.observeChannelAt(kind, name, value, outcome, channel, at.UnixMilli())
		}
		return
	}
	e.Metrics.Observe(kind, name, value, outcome)
}

// ErrQueueDeferred reports a normal scheduled check without closing the queue timer.
var ErrQueueDeferred = errors.New("queue work deferred")

// BeginQueue restores only the trace identity and sampling decision. Channel
// ownership always comes from the event. Call finish once after the handler.
func BeginQueue(ctx context.Context, e *Env, name, channel string, queued time.Time, saved Fields) (context.Context, func(error)) {
	if !channelPattern.MatchString(channel) {
		channel = ""
	}
	start := e.Clock.Now()
	age := func(now time.Time) float64 { return float64(max(0, now.UnixMilli()-queued.UnixMilli())) }
	observeChannel(e, "queue_wait", name, age(start), "ok", channel, start)
	run := restoredTrace(saved).child()
	run.channel = channel
	return context.WithValue(ctx, traceKey{}, run), func(err error) {
		end := e.Clock.Now()
		outcome := "ok"
		if err == ErrQueueDeferred {
			outcome = "deferred"
		} else if err != nil {
			outcome = "error"
		}
		recordSpan(e, "queue_run", name, outcome, start, max(0, end.Sub(start)), run)
		if err == nil {
			observeChannel(e, "queue_total", name, age(end), "ok", channel, end)
		}
	}
}
