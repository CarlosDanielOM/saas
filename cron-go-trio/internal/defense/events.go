package defense

import (
	"context"
	"errors"
	"maps"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/raids"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func payload(e domain.Event) (M, error) {
	if e.Source != "twitch-eventsub" || e.Metadata["durableDefenseHandled"] != true || e.Topic != "channel" || e.SchemaVersion != 1 ||
		(e.Type != "channel.follow.received" && e.Type != "channel.raid.received") {
		return nil, nil
	}
	if e.ChannelID == "" || e.EventKey == "" || e.OccurredAt.IsZero() {
		return nil, errors.New("Follow defense requires channel, event identity and occurrence time")
	}
	raw := doc.Map(e.Payload, "event")
	isFollow := e.Type == "channel.follow.received"
	field := "from_broadcaster_user_id"
	if isFollow {
		field = "user_id"
	}
	if !doc.Truthy(raw[field]) {
		return nil, errors.New("Follow defense requires a follower or raider identity")
	}
	subject := str(raw[field])
	if subject == "" {
		subject = doc.FormatNumber(num(raw[field]))
	}
	if isFollow {
		return M{"eventID": e.EventKey, "channelID": e.ChannelID, "channelLogin": str(raw["broadcaster_user_login"]),
			"channelName": str(raw["broadcaster_user_name"]), "followerID": subject, "followerLogin": str(raw["user_login"]),
			"followerName": str(raw["user_name"]), "followedAt": doc.ISOTime(e.OccurredAt), "receivedAt": e.JournaledAt.UnixMilli()}, nil
	}
	at := e.OccurredAt.UnixMilli()
	return M{"eventID": e.EventKey, "channelID": e.ChannelID, "channelLogin": str(raw["to_broadcaster_user_login"]),
		"channelName": str(raw["to_broadcaster_user_name"]), "raiderChannelID": subject, "raiderChannelLogin": str(raw["from_broadcaster_user_login"]),
		"raiderChannelName": str(raw["from_broadcaster_user_name"]), "raidViewers": num(raw["viewers"]), "createdAt": at, "expiresAt": at + 300000}, nil
}

func Defense(ctx context.Context, env *core.Env, e domain.Event) error {
	p, err := payload(e)
	if err != nil || p == nil {
		return err
	}
	s, err := open(ctx, env, "follow-defense-v1")
	if err != nil {
		return err
	}
	streamer, err := one(s.db.Collection("users").FindOne(ctx, M{"accounts": M{"$elemMatch": M{"type": "twitch", "id": e.ChannelID}}}, options.FindOne().SetProjection(M{"_id": 1})))
	if err != nil || streamer == nil {
		return err
	}
	if e.Type == "channel.raid.received" {
		return raids.ApplyRaidSessionMarker(ctx, env, p)
	}
	return replay(ctx, p, s.ms, func(ctx context.Context, f M) (M, error) { return raids.RecordRaidFollow(ctx, env, f) }, s.applyOnce)
}

// Raid history remains useful after the moderation deadline. A completed
// receipt only deduplicates moderation, never the session membership update.
func replay(ctx context.Context, f M, now func() int64, record func(context.Context, M) (M, error), apply func(context.Context, M, M) error) error {
	at := date(f["followedAt"])
	if at.IsZero() || str(f["eventID"]) == "" {
		return errors.New("Invalid durable follow identity or occurrence time")
	}
	if at.UnixMilli() > now() {
		return nil
	}
	session, err := record(ctx, f)
	if err != nil {
		return err
	}
	deadline := at.UnixMilli() + maxAge
	if deadline <= now() {
		return nil
	}
	live := maps.Clone(f)
	live["moderationExpiresAt"] = deadline
	return apply(ctx, live, session)
}

func (s *service) applyOnce(ctx context.Context, f, session M) error {
	if err := s.connectCache(ctx); err != nil {
		return err
	}
	k := key(str(f["channelID"]), "completed:"+str(f["eventID"]))
	receipt, err := get(ctx, s.cache, k)
	if err != nil || receipt != "" {
		return err
	}
	if err = s.handleFollow(ctx, f, session, true); err != nil {
		return err
	}
	return s.cache.Set(ctx, k, "1", ttl(s.env)).Err()
}
