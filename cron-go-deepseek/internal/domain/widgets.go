package domain

import (
	"context"
	"time"
)

// WidgetEventMaxAgeMs is the maximum age of an event accepted by the
// widget-actions-v1 consumer and the DBD widget event adapter (5 minutes).
const WidgetEventMaxAgeMs int64 = 5 * 60_000

// WidgetEventTarget is the widget event activation snapshot read for one
// widget channel. ActiveSince is the server-owned activation boundary in Unix
// milliseconds; nil means the widget has never been activated.
type WidgetEventTarget struct {
	ID              string
	Enabled         bool
	Active          bool
	ActiveSince     *int64
	AllowTestEvents bool
}

// WidgetActionsDeps is the bounded dependency surface for the
// widget-actions-v1 consumer. Widgets owns the channel documents, event rules
// and idempotency receipts; the domain package never imports the widgets
// feature package.
type WidgetActionsDeps interface {
	ActiveWidgetEventTargets(ctx context.Context, channelID string) ([]WidgetEventTarget, error)
	ApplyWidgetEvent(ctx context.Context, target WidgetEventTarget, event Envelope) error
}

// WidgetEventEffectsError mirrors the AggregateError raised by
// createWidgetEventHandler when one or more widget effects fail. Successful
// effects stay applied and deduplicate on retry.
type WidgetEventEffectsError struct {
	Errors []error
}

func (e *WidgetEventEffectsError) Error() string {
	return "Widget event effects failed"
}

func (e *WidgetEventEffectsError) Unwrap() []error {
	if e == nil {
		return nil
	}
	return e.Errors
}

// WidgetEventEligible mirrors widgetEventEligible(target, event, now) from
// widgets/events.ts. Activation boundaries, age limits and test-event opt-in
// are all evaluated in milliseconds.
func WidgetEventEligible(target WidgetEventTarget, event Envelope, now time.Time) bool {
	if !target.Enabled || !target.Active || target.ActiveSince == nil {
		return false
	}
	if event.OccurredAt.IsZero() || event.JournaledAt.IsZero() || now.IsZero() {
		return false
	}
	occurred := event.OccurredAt.UnixMilli()
	journaled := event.JournaledAt.UnixMilli()
	earliest := occurred
	if journaled < earliest {
		earliest = journaled
	}
	if earliest < *target.ActiveSince {
		return false
	}
	if now.UnixMilli()-earliest > WidgetEventMaxAgeMs {
		return false
	}
	if event.Source == "twitch-eventsub" {
		return true
	}
	return event.Source == "twitch-eventsub-test" && target.AllowTestEvents
}

type widgetActionsHandler struct {
	deps WidgetActionsDeps
}

// NewWidgetActionsHandler ports the widget-actions-v1 consumer handler from
// domain_event_consumers.ts -> widgets/events.ts (applyWidgetDomainEvent).
func NewWidgetActionsHandler(deps WidgetActionsDeps) Handler {
	return &widgetActionsHandler{deps: deps}
}

// Handle mirrors createWidgetEventHandler(WIDGET_EVENT_ADAPTERS): only
// channel schema-version-1 Twitch EventSub events of the adapter's registered
// type are eligible. One failing widget target must not starve the others, and
// any failure is returned for delivery retry.
func (h *widgetActionsHandler) Handle(ctx context.Context, event Envelope) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if event.Topic != TopicChannel || event.SchemaVersion != 1 || event.ChannelID == "" {
		return nil
	}
	if event.Source != "twitch-eventsub" && event.Source != "twitch-eventsub-test" {
		return nil
	}
	// dbdWidgetEventAdapter registers channel.bits.received only.
	if event.Type != "channel.bits.received" {
		return nil
	}
	if h == nil || h.deps == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	targets, err := h.deps.ActiveWidgetEventTargets(ctx, event.ChannelID)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return &WidgetEventEffectsError{Errors: []error{err}}
	}
	now := time.Now()
	var effects []error
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !WidgetEventEligible(target, event, now) {
			continue
		}
		applyErr := h.deps.ApplyWidgetEvent(ctx, target, event)
		if applyErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			effects = append(effects, applyErr)
		}
	}
	if len(effects) > 0 {
		return &WidgetEventEffectsError{Errors: effects}
	}
	return nil
}
