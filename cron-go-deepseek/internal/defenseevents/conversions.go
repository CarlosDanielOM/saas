package defenseevents

import (
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/defense"
	"dimacron/internal/domain"
	"dimacron/internal/raids"
)

func raidHistoryDocument(event domain.RaidHistoryEvent) bson.M {
	document := bson.M{
		"source":     event.Source,
		"type":       event.Type,
		"channelID":  event.ChannelID,
		"eventKey":   event.EventKey,
		"occurredAt": event.OccurredAt,
		"payload":    event.Payload,
	}
	if !event.ExpiresAt.IsZero() {
		document["expiresAt"] = event.ExpiresAt
	}
	return document
}

func followPayloadFromDomain(follow domain.FollowDefenseFollowPayload) defense.FollowPayload {
	return defense.FollowPayload{
		EventID:       follow.EventID,
		ChannelID:     follow.ChannelID,
		ChannelLogin:  follow.ChannelLogin,
		ChannelName:   follow.ChannelName,
		FollowerID:    follow.FollowerID,
		FollowerLogin: follow.FollowerLogin,
		FollowerName:  follow.FollowerName,
		FollowedAt:    follow.FollowedAt,
		ReceivedAt:    follow.ReceivedAt,
	}
}

func raidMarkerFromDomain(marker domain.FollowDefenseRaidMarker) raids.RaidMarker {
	return raids.RaidMarker{
		EventID:            marker.EventID,
		ChannelID:          marker.ChannelID,
		ChannelLogin:       marker.ChannelLogin,
		ChannelName:        marker.ChannelName,
		RaiderChannelID:    marker.RaiderChannelID,
		RaiderChannelLogin: marker.RaiderChannelLogin,
		RaiderChannelName:  marker.RaiderChannelName,
		RaidViewers:        marker.RaidViewers,
		CreatedAt:          marker.CreatedAt,
		ExpiresAt:          marker.ExpiresAt,
	}
}
