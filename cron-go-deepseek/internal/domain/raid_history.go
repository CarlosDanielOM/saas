package domain

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// RaidHistoryEvent is the handler-to-effect view of a raid-history-v1 domain
// event. The handler owns the journal envelope guards and conversion; the
// feature package owns persistence, validation and the summary wakeup.
type RaidHistoryEvent struct {
	Source     string
	Type       string
	ChannelID  string
	EventKey   string
	Payload    bson.M
	OccurredAt time.Time
	ExpiresAt  time.Time
}

// RaidHistoryDeps is the single effect the raid-history-v1 consumer needs.
// Implementations live outside this package and apply the shared raid
// analytics projection rule.
type RaidHistoryDeps interface {
	ApplyRaidHistoryEvent(ctx context.Context, event RaidHistoryEvent) error
}

type raidHistoryHandler struct {
	deps RaidHistoryDeps
}

// NewRaidHistoryHandler ports the raid-history-v1 consumer handler from
// domain_event_consumers.ts -> utils/raid_analytics.ts.
func NewRaidHistoryHandler(deps RaidHistoryDeps) Handler {
	return &raidHistoryHandler{deps: deps}
}

// Handle preserves the consumer's channel schema-version-1, production
// twitch-eventsub and raid received/sent guards. Missing channel identities
// return nil like applyRaidAnalyticsEvent; payload validation and age/fencing
// remain in the shared raid analytics projection.
func (h *raidHistoryHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "twitch-eventsub" || event.Topic != TopicChannel || event.SchemaVersion != 1 ||
		(event.Type != "channel.raid.received" && event.Type != "channel.raid.sent") ||
		event.ChannelID == "" {
		return nil
	}
	if h == nil || h.deps == nil {
		return errors.New("Raid history domain event dependencies are not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return h.deps.ApplyRaidHistoryEvent(ctx, RaidHistoryEvent{
		Source:     event.Source,
		Type:       event.Type,
		ChannelID:  event.ChannelID,
		EventKey:   event.EventKey,
		Payload:    event.Payload,
		OccurredAt: event.OccurredAt,
		ExpiresAt:  event.ExpiresAt,
	})
}
