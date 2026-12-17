package domain

import (
	"context"
	"errors"

	"dimacron/internal/doc"
)

// FollowDefenseFollowPayload is the typed follow effect for follow-defense-v1.
// FollowedAt is the RFC3339 millisecond UTC timestamp matching
// Date.prototype.toISOString; ReceivedAt is journaledAt in Unix milliseconds.
type FollowDefenseFollowPayload struct {
	EventID       string
	ChannelID     string
	ChannelLogin  string
	ChannelName   string
	FollowerID    string
	FollowerLogin string
	FollowerName  string
	FollowedAt    string
	ReceivedAt    int64
}

// FollowDefenseRaidMarker is the typed raid marker effect for follow-defense-v1.
type FollowDefenseRaidMarker struct {
	EventID            string
	ChannelID          string
	ChannelLogin       string
	ChannelName        string
	RaiderChannelID    string
	RaiderChannelLogin string
	RaiderChannelName  string
	RaidViewers        int64
	CreatedAt          int64
	ExpiresAt          int64
}

// FollowDefenseDeps is the bounded dependency surface for follow-defense-v1.
// Implementations perform real streamer ownership checks and durable defense
// effects; the domain package never imports platform or feature packages.
type FollowDefenseDeps interface {
	GetStreamer(ctx context.Context, channelID string) (bool, error)
	ProcessFollow(ctx context.Context, follow FollowDefenseFollowPayload) error
	SetRaidMarker(ctx context.Context, marker FollowDefenseRaidMarker) error
}

type followDefenseHandler struct {
	deps FollowDefenseDeps
}

// NewFollowDefenseHandler ports the follow-defense-v1 consumer handler from
// domain_events/follow_defense_events.ts.
func NewFollowDefenseHandler(deps FollowDefenseDeps) Handler {
	return &followDefenseHandler{deps: deps}
}

// Handle accepts only channel schema-version-1 production Twitch EventSub
// follows/raids carrying metadata.durableDefenseHandled === true. Guarded
// events return nil without loading streamer or defense dependencies.
func (h *followDefenseHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "twitch-eventsub" || !doc.Bool(event.Metadata, "durableDefenseHandled") ||
		event.Topic != TopicChannel || event.SchemaVersion != 1 ||
		(event.Type != "channel.follow.received" && event.Type != "channel.raid.received") {
		return nil
	}
	if event.ChannelID == "" || event.EventKey == "" || event.OccurredAt.IsZero() {
		return errors.New("Follow defense requires channel, event identity and occurrence time")
	}
	raw := doc.Map(event.Payload, "event")
	isFollow := event.Type == "channel.follow.received"
	subjectKey := "from_broadcaster_user_id"
	if isFollow {
		subjectKey = "user_id"
	}
	var subjectValue any
	if raw != nil {
		subjectValue = raw[subjectKey]
	}
	subjectID := followDefenseStringOrEmpty(subjectValue)
	if subjectID == "" {
		return errors.New("Follow defense requires a follower or raider identity")
	}
	if h == nil || h.deps == nil {
		return errors.New("Follow defense domain event dependencies are not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	exists, err := h.deps.GetStreamer(ctx, event.ChannelID)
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
		return followDefenseStringOrEmpty(raw[key])
	}
	if isFollow {
		return h.deps.ProcessFollow(ctx, FollowDefenseFollowPayload{
			EventID:       event.EventKey,
			ChannelID:     event.ChannelID,
			ChannelLogin:  rawValue("broadcaster_user_login"),
			ChannelName:   rawValue("broadcaster_user_name"),
			FollowerID:    subjectID,
			FollowerLogin: rawValue("user_login"),
			FollowerName:  rawValue("user_name"),
			FollowedAt:    event.OccurredAt.UTC().Format("2006-01-02T15:04:05.000Z"),
			ReceivedAt:    event.JournaledAt.UnixMilli(),
		})
	}
	var viewersValue any
	if raw != nil {
		viewersValue = raw["viewers"]
	}
	occurredAtMs := event.OccurredAt.UnixMilli()
	return h.deps.SetRaidMarker(ctx, FollowDefenseRaidMarker{
		EventID:            event.EventKey,
		ChannelID:          event.ChannelID,
		ChannelLogin:       rawValue("to_broadcaster_user_login"),
		ChannelName:        rawValue("to_broadcaster_user_name"),
		RaiderChannelID:    subjectID,
		RaiderChannelLogin: rawValue("from_broadcaster_user_login"),
		RaiderChannelName:  rawValue("from_broadcaster_user_name"),
		RaidViewers:        followDefenseViewerCount(viewersValue),
		CreatedAt:          occurredAtMs,
		ExpiresAt:          occurredAtMs + 300_000,
	})
}
