package domain

import (
	"context"
	"errors"
)

// StreamAnalyticsDeps is the bounded dependency surface for the
// stream-analytics-v1 consumer. The stream feature package owns session,
// metric, ledger, durable post-stream queue, growth and widget effects; the
// domain package never imports it.
type StreamAnalyticsDeps interface {
	ApplyStreamAnalyticsDomainEvent(ctx context.Context, event StreamEvent) error
}

type streamAnalyticsHandler struct {
	deps StreamAnalyticsDeps
}

// NewStreamAnalyticsHandler ports the stream-analytics-v1 consumer handler
// from stream_analytics_events.ts (applyStreamAnalyticsDomainEvent).
func NewStreamAnalyticsHandler(deps StreamAnalyticsDeps) Handler {
	return &streamAnalyticsHandler{deps: deps}
}

// Handle applies the baseline guards and delegates stream analytics effects.
// Test-source deliveries and unhandled event types return nil; a channel
// event without a channel identity fails with the baseline message.
func (h *streamAnalyticsHandler) Handle(ctx context.Context, event Envelope) error {
	ctx = streamHandlerContext(ctx)
	if !streamEventIsChannelV1(event) {
		return nil
	}
	if event.Source == "twitch-eventsub-test" {
		return nil
	}
	if !streamSourceIsTwitchEventSub(event.Source) {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Stream analytics requires a channel identity")
	}
	switch event.Type {
	case "channel.bits.received",
		"channel.follow.received",
		"channel.subscription.received",
		"channel.subscription.gifted",
		"channel.subscription.ended",
		"stream.started",
		"stream.ended":
	default:
		return nil
	}
	if h == nil || h.deps == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.deps.ApplyStreamAnalyticsDomainEvent(ctx, StreamEventFromEnvelope(event))
}
