package defense

import (
	"context"
	"errors"
	"math"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// DomainEventInput is the neutral follow-defense view of a domain event
// envelope. Handlers translate their envelope into this shape; the guard and
// payload mapping stay identical to follow_defense_events.ts.
type DomainEventInput struct {
	Source        string
	Topic         string
	Type          string
	ChannelID     string
	EventKey      string
	SchemaVersion int
	OccurredAt    time.Time
	JournaledAt   time.Time
	Metadata      map[string]any
	Payload       map[string]any
}

// DomainEventDependencies are the follow-defense effects a domain event needs.
type DomainEventDependencies interface {
	GetStreamer(ctx context.Context, channelID string) (bool, error)
	ProcessFollow(ctx context.Context, follow FollowPayload) error
	SetRaidMarker(ctx context.Context, marker RaidMarker) error
}

// ApplyFollowDefenseDomainEvent ports applyFollowDefenseDomainEvent. Filtered
// historical/test/unsupported events return nil without loading dependencies.
func ApplyFollowDefenseDomainEvent(ctx context.Context, event DomainEventInput, dependencies DomainEventDependencies) error {
	durable := false
	if event.Metadata != nil {
		if value, ok := event.Metadata["durableDefenseHandled"]; ok {
			durable, _ = value.(bool)
		}
	}
	if event.Source != "twitch-eventsub" || !durable ||
		event.Topic != "channel" || event.SchemaVersion != 1 ||
		(event.Type != "channel.follow.received" && event.Type != "channel.raid.received") {
		return nil
	}
	if event.ChannelID == "" || event.EventKey == "" || event.OccurredAt.IsZero() {
		return errors.New("Follow defense requires channel, event identity and occurrence time")
	}
	payload := asDocument(event.Payload)
	raw := asDocument(nil)
	if payload != nil {
		raw = asDocument(payload["event"])
	}
	isFollow := event.Type == "channel.follow.received"
	subjectKey := "from_broadcaster_user_id"
	if isFollow {
		subjectKey = "user_id"
	}
	var subjectValue any
	if raw != nil {
		subjectValue = raw[subjectKey]
	}
	subjectID := jsStringOrEmpty(subjectValue)
	if subjectID == "" {
		return errors.New("Follow defense requires a follower or raider identity")
	}
	if dependencies == nil {
		return errors.New("Follow defense domain event dependencies are not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	exists, err := dependencies.GetStreamer(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	rawValue := func(key string) string {
		if raw == nil {
			return ""
		}
		return jsStringOrEmpty(raw[key])
	}
	if isFollow {
		follow := FollowPayload{
			EventID:       event.EventKey,
			ChannelID:     event.ChannelID,
			ChannelLogin:  rawValue("broadcaster_user_login"),
			ChannelName:   rawValue("broadcaster_user_name"),
			FollowerID:    subjectID,
			FollowerLogin: rawValue("user_login"),
			FollowerName:  rawValue("user_name"),
			FollowedAt:    wire.FormatISO(event.OccurredAt),
			ReceivedAt:    event.JournaledAt.UnixMilli(),
		}
		return dependencies.ProcessFollow(ctx, follow)
	}
	var viewers any
	if raw != nil {
		viewers = raw["viewers"]
	}
	var viewerCount int64
	if platform.JSTruthy(viewers) {
		if parsed, ok := jsNumber(viewers); ok && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			viewerCount = int64(parsed)
		}
	}
	occurredAtMs := event.OccurredAt.UnixMilli()
	marker := RaidMarker{
		EventID:            event.EventKey,
		ChannelID:          event.ChannelID,
		ChannelLogin:       rawValue("to_broadcaster_user_login"),
		ChannelName:        rawValue("to_broadcaster_user_name"),
		RaiderChannelID:    subjectID,
		RaiderChannelLogin: rawValue("from_broadcaster_user_login"),
		RaiderChannelName:  rawValue("from_broadcaster_user_name"),
		RaidViewers:        viewerCount,
		CreatedAt:          occurredAtMs,
		ExpiresAt:          occurredAtMs + 300_000,
	}
	return dependencies.SetRaidMarker(ctx, marker)
}
