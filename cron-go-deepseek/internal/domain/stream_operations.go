package domain

import (
	"context"
	"errors"
)

// StreamOperationsDeps is the bounded dependency surface for the
// stream-operations-v1 consumer. The stream feature package owns operational
// cache/role/history/TTS effects and durable step receipts; the domain package
// never imports it.
type StreamOperationsDeps interface {
	ApplyStreamOperationsDomainEvent(ctx context.Context, event StreamEvent) error
}

type streamOperationsHandler struct {
	deps StreamOperationsDeps
}

// NewStreamOperationsHandler ports the stream-operations-v1 consumer handler
// from stream_operations_events.ts (applyStreamOperationsDomainEvent).
func NewStreamOperationsHandler(deps StreamOperationsDeps) Handler {
	return &streamOperationsHandler{deps: deps}
}

// Handle applies the baseline guards and delegates lifecycle operations.
// Test-source events and non-lifecycle types return nil; a lifecycle event
// without a channel identity fails with the baseline message.
func (h *streamOperationsHandler) Handle(ctx context.Context, event Envelope) error {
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
	if event.Type != "stream.started" && event.Type != "stream.ended" {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Stream operations require a channel identity")
	}
	if h == nil || h.deps == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.deps.ApplyStreamOperationsDomainEvent(ctx, StreamEventFromEnvelope(event))
}
