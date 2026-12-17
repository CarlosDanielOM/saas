package domain

import "context"

// StreamTimelineDeps is the bounded dependency surface for the
// stream-timeline-v1 consumer. The stream feature package owns persistence of
// timeline moments and legacy-bits canonical subscription checks; the domain
// package never imports it.
type StreamTimelineDeps interface {
	ApplyTimelineDomainEvent(ctx context.Context, event StreamEvent) error
}

type streamTimelineHandler struct {
	deps StreamTimelineDeps
}

// NewStreamTimelineHandler ports the stream-timeline-v1 consumer handler from
// stream_analytics_events.ts (applyTimelineDomainEvent).
func NewStreamTimelineHandler(deps StreamTimelineDeps) Handler {
	return &streamTimelineHandler{deps: deps}
}

// Handle applies the baseline guards and delegates timeline projection:
// channel schema-version-1 events from the production Twitch EventSub source
// for follow, subscription received/gifted, bits received and raid received.
// Unrelated events and test-source events are ignored with a nil result.
func (h *streamTimelineHandler) Handle(ctx context.Context, event Envelope) error {
	ctx = streamHandlerContext(ctx)
	if !streamEventIsChannelV1(event) {
		return nil
	}
	if !streamSourceIsTwitchEventSub(event.Source) || event.ChannelID == "" {
		return nil
	}
	switch event.Type {
	case "channel.follow.received",
		"channel.subscription.received",
		"channel.subscription.gifted",
		"channel.bits.received",
		"channel.raid.received":
	default:
		return nil
	}
	if h == nil || h.deps == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.deps.ApplyTimelineDomainEvent(ctx, StreamEventFromEnvelope(event))
}
