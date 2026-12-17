package analytics

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/widgetfeed"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	timelineRetention = 90 * 24 * time.Hour
	canonicalBitsType = "channel.bits.use"
)

var timelineKinds = map[string]string{"channel.follow.received": "follow", "channel.subscription.received": "sub",
	"channel.subscription.gifted": "gift", "channel.bits.received": "bits", "channel.raid.received": "raid"}

// Timeline is the stream-timeline-v1 consumer.
func Timeline(ctx context.Context, env *core.Env, event domain.Event) error {
	return New(env).ApplyTimelineEvent(ctx, event)
}

// Analytics is the stream-analytics-v1 consumer.
func Analytics(ctx context.Context, env *core.Env, event domain.Event) error {
	return New(env).ApplyStreamAnalyticsEvent(ctx, event)
}

func payloadRecord(event domain.Event, key string) bson.M {
	if m, ok := event.Payload[key].(bson.M); ok {
		return m
	}
	return bson.M{}
}

// resolveGiftQuantity is the rounded positive `total`, else 1.
func resolveGiftQuantity(raw bson.M) float64 {
	total := numberField(raw, "total")
	if finite(total) && total > 0 {
		return activity.JSRound(total)
	}
	return 1
}

// resolveTier is tier ?? sub_tier ?? subscription_tier, kept only as a string.
func resolveTier(raw bson.M) *string {
	for _, key := range []string{"tier", "sub_tier", "subscription_tier"} {
		v, ok := raw[key]
		if !ok || v == nil {
			continue
		}
		if s, isString := v.(string); isString {
			return &s
		}
		return nil
	}
	return nil
}

func isLegacyBitsType(t string) bool { return t == "channel.cheer" || t == "channel.bit.use" }

// skipLegacyBits drops a legacy Bits delivery once the channel's canonical
// subscription existed when it happened.
func (s *Service) skipLegacyBits(ctx context.Context, event domain.Event, original string) (bool, error) {
	if !isLegacyBitsType(original) {
		return false, nil
	}
	db, err := s.env.Mongo.Database(ctx, "stream-analytics")
	if err != nil {
		return false, err
	}
	var canonical bson.M
	err = db.Collection(activity.CollEventsubs).FindOne(ctx, bson.D{{Key: "channelID", Value: event.ChannelID}, {Key: "type", Value: canonicalBitsType},
		{Key: "enabled", Value: true}}, options.FindOne().SetSort(bson.D{{Key: "created_at", Value: 1}}).
		SetProjection(bson.D{{Key: "created_at", Value: 1}})).Decode(&canonical)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var created time.Time
	switch v := canonical["created_at"].(type) {
	case bson.DateTime:
		created = v.Time()
	default:
		t, ok := activity.ParseDate(activity.Or(v, ""))
		if !ok {
			return true, nil
		}
		created = t
	}
	return !created.After(event.OccurredAt), nil
}

// MomentInput is recordTimelineMoment's input.
type MomentInput struct {
	ChannelID, EventID, Kind, Label string
	At                              time.Time
	Value                           *float64
}

// RecordTimelineMoment stores one marker and its activity receipt in the
// session covering the moment.
func (s *Service) RecordTimelineMoment(ctx context.Context, in MomentInput) error {
	db, err := s.env.Mongo.Database(ctx, "stream-analytics")
	if err != nil {
		return err
	}
	at := activity.Millis(in.At)
	session, err := activity.FindSessionAt(ctx, db, in.ChannelID, at, 0)
	if err != nil || session == nil {
		return err
	}
	label := activity.Bounded(in.Label, 120)
	if label == "" {
		label = in.Kind
	}
	insert := bson.D{{Key: "kind", Value: in.Kind}, {Key: "label", Value: label}}
	if in.Value != nil {
		insert = append(insert, bson.E{Key: "value", Value: activity.Num(*in.Value)})
	}
	insert = append(insert, bson.E{Key: "occurredAt", Value: at}, bson.E{Key: "expiresAt", Value: at.Add(timelineRetention)})
	_, err = db.Collection(activity.CollMarkers).UpdateOne(ctx, bson.D{{Key: "channelID", Value: in.ChannelID}, {Key: "session_id", Value: session.ID},
		{Key: "key", Value: "event:" + in.EventID}}, bson.D{{Key: "$setOnInsert", Value: insert}}, options.UpdateOne().SetUpsert(true))
	if err != nil && !activity.DuplicateKey(err) {
		return err
	}
	return activity.CaptureStreamActivity(ctx, s.env, activity.CaptureInput{ChannelID: in.ChannelID, EventID: in.EventID, Session: session,
		Kind: in.Kind, OccurredAt: at, Label: in.Label, Value: in.Value})
}

// ApplyTimelineEvent is applyTimelineDomainEvent.
func (s *Service) ApplyTimelineEvent(ctx context.Context, event domain.Event) error {
	if event.Source != "twitch-eventsub" || event.ChannelID == "" {
		return nil
	}
	raw := payloadRecord(event, "event")
	original := activity.Or(event.Metadata["originalEventType"], "")
	kind, ok := timelineKinds[event.Type]
	if !ok {
		return nil
	}
	if kind == "bits" {
		if skip, err := s.skipLegacyBits(ctx, event, original); err != nil || skip {
			return err
		}
	}
	var value float64
	switch {
	case kind == "bits":
		value = numberField(raw, "bits")
	case kind == "raid":
		value = numberField(raw, "viewers")
	case kind == "gift":
		value = resolveGiftQuantity(raw)
	case kind == "sub" && (activity.Truthy(raw["is_gift"]) || original == "channel.subscription.message"):
		value = 0
	default:
		value = 1
	}
	if !finite(value) || value < 0 {
		return nil
	}
	var label string
	if kind == "raid" {
		label = firstTruthy(raw["from_broadcaster_user_name"], raw["from_broadcaster_user_login"], "Raid")
	} else {
		label = firstTruthy(raw["user_name"], raw["user_login"], kind)
	}
	return s.RecordTimelineMoment(ctx, MomentInput{ChannelID: event.ChannelID, EventID: event.EventKey, Kind: kind, At: event.OccurredAt, Label: label, Value: &value})
}

func firstTruthy(values ...any) string {
	for _, v := range values {
		if activity.Truthy(v) {
			return activity.JSString(v)
		}
	}
	return activity.JSString(values[len(values)-1])
}

// ApplyStreamAnalyticsEvent is applyStreamAnalyticsDomainEvent.
func (s *Service) ApplyStreamAnalyticsEvent(ctx context.Context, event domain.Event) error {
	if event.Source == "twitch-eventsub-test" {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Stream analytics requires a channel identity")
	}
	raw := payloadRecord(event, "event")
	original := activity.Or(event.Metadata["originalEventType"], "")
	field := func(key string) string { return activity.Or(raw[key], "") }
	switch event.Type {
	case "channel.bits.received":
		if skip, err := s.skipLegacyBits(ctx, event, original); err != nil || skip {
			return err
		}
		bits := numberField(raw, "bits")
		if finite(bits) && bits > 0 {
			return s.RecordStreamBits(ctx, event.ChannelID, activity.JSRound(bits), event.OccurredAt, event.EventKey)
		}
	case "channel.follow.received":
		return s.RecordStreamFollow(ctx, event.ChannelID, event.OccurredAt, event.EventKey)
	case "channel.subscription.received":
		if err := s.RecordSubscriptionLedgerStart(ctx, LedgerStart{StreamerID: event.ChannelID, StreamerLogin: field("broadcaster_user_login"),
			StreamerName: field("broadcaster_user_name"), UserID: field("user_id"), UserLogin: field("user_login"), UserName: field("user_name"),
			Tier: resolveTier(raw), IsGift: activity.Truthy(raw["is_gift"]), SubbedAt: event.OccurredAt, EventKey: event.EventKey}); err != nil {
			return err
		}
		// Custom widgets' "subscriber-total" reads this ledger: refresh OBS once it is written.
		s.requestWidgetSessionRefresh(ctx, event.ChannelID)
		if !activity.Truthy(raw["is_gift"]) {
			return s.RecordStreamSub(ctx, event.ChannelID, 1, resolveTier(raw), event.OccurredAt, event.EventKey)
		}
	case "channel.subscription.gifted":
		return s.RecordStreamSub(ctx, event.ChannelID, resolveGiftQuantity(raw), resolveTier(raw), event.OccurredAt, event.EventKey)
	case "channel.subscription.ended":
		if err := s.RecordSubscriptionLedgerEnd(ctx, LedgerEnd{StreamerID: event.ChannelID, UserID: field("user_id"), EndedAt: event.OccurredAt,
			EventKey: event.EventKey}); err != nil {
			return err
		}
		s.requestWidgetSessionRefresh(ctx, event.ChannelID)
	case "stream.started":
		streamID := event.StreamID
		if streamID == "" {
			streamID = firstTruthy(raw["id"], "stream-"+event.ChannelID+"-"+activity.ISO(event.OccurredAt))
		}
		started := activity.ISO(event.OccurredAt)
		if activity.Truthy(raw["started_at"]) {
			started = activity.JSString(raw["started_at"])
		}
		reopen := false
		live, err := s.RecordStreamOnline(ctx, OnlineInput{ChannelID: event.ChannelID, Channel: field("broadcaster_user_login"), StreamID: streamID,
			StartedAt: s.toDate(started), EventKey: event.EventKey, ReopenClosed: &reopen})
		if err != nil {
			return err
		}
		// Fresh deliveries only: replays, repairs and late retries are filtered out by growth.
		if live {
			s.deps.Growth.RecordOnlineObserved(event.ChannelID, event)
		}
	case "stream.ended":
		return s.RecordStreamOffline(ctx, OfflineInput{ChannelID: event.ChannelID, EndedAt: event.OccurredAt, EventKey: event.EventKey})
	}
	return nil
}

// Keep the refresh between the ledger write and any non-gift stream count.
func (s *Service) requestWidgetSessionRefresh(ctx context.Context, channel string) {
	if err := widgetfeed.Refresh(ctx, s.deps.Publish, channel, s.env.Clock.Now().UnixMilli()); err != nil {
		s.logError("PubSubManager.publish", core.Fields{"name": widgetfeed.Channel})
	}
}
