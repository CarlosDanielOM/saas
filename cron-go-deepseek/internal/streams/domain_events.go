package streams

import (
	"context"
	"errors"
	"fmt"
	"math"

	"dimacron/internal/doc"
)

const (
	canonicalBitsEventType = "channel.bits.use"
)

func isLegacyBitsEventType(eventType string) bool {
	return eventType == "channel.cheer" || eventType == "channel.bit.use"
}

// ShouldSkipLegacyBitsEvent mirrors shouldSkipLegacyBitsEvent: a legacy bits
// event is ignored when an enabled canonical channel.bits.use subscription
// existed at or before the event (an invalid/missing canonical created_at also
// skips it once the canonical row exists).
func (s *Service) ShouldSkipLegacyBitsEvent(ctx context.Context, event DomainEvent, originalEventType string) (bool, error) {
	if !isLegacyBitsEventType(originalEventType) {
		return false, nil
	}
	store := s.store()
	if store == nil {
		return false, nil
	}
	createdAt, valid, found, err := store.CanonicalBitsCreatedAt(ctx, event.ChannelID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if !valid {
		return true, nil
	}
	return createdAt.UnixMilli() <= event.OccurredAt.UnixMilli(), nil
}

// ApplyTimelineDomainEvent mirrors applyTimelineDomainEvent from
// stream_analytics_events.ts.
func (s *Service) ApplyTimelineDomainEvent(ctx context.Context, event DomainEvent) error {
	if event.Source != "twitch-eventsub" || event.ChannelID == "" {
		return nil
	}
	raw := doc.Map(event.Payload, "event")
	original := ""
	if event.Metadata != nil {
		original = jsStringOrEmpty(event.Metadata["originalEventType"])
	}
	kind := ""
	switch event.Type {
	case "channel.follow.received":
		kind = "follow"
	case "channel.subscription.received":
		kind = "sub"
	case "channel.subscription.gifted":
		kind = "gift"
	case "channel.bits.received":
		kind = "bits"
	case "channel.raid.received":
		kind = "raid"
	default:
		return nil
	}
	if kind == "bits" {
		skip, err := s.ShouldSkipLegacyBitsEvent(ctx, event, original)
		if err != nil {
			return err
		}
		if skip {
			return nil
		}
	}
	var value float64
	switch kind {
	case "bits":
		parsed, ok := toNumberJS(mapGet(raw, "bits"))
		if !ok || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return nil
		}
		value = parsed
	case "raid":
		parsed, ok := toNumberJS(mapGet(raw, "viewers"))
		if !ok || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return nil
		}
		value = parsed
	case "gift":
		value = resolveGiftQuantity(raw)
	case "sub":
		if resolveBool(raw, "is_gift") || original == "channel.subscription.message" {
			value = 0
		} else {
			value = 1
		}
	default:
		value = 1
	}
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return nil
	}
	var label string
	if kind == "raid" {
		label = firstTruthyString(raw, "from_broadcaster_user_name", "from_broadcaster_user_login")
		if label == "" {
			label = "Raid"
		}
	} else {
		label = firstTruthyString(raw, "user_name", "user_login")
		if label == "" {
			label = kind
		}
	}
	store := s.store()
	if store == nil {
		return errors.New("stream store unavailable")
	}
	return store.RecordTimelineMoment(ctx, TimelineMoment{
		ChannelID: event.ChannelID,
		EventID:   event.EventKey,
		Kind:      kind,
		At:        event.OccurredAt,
		Label:     label,
		Value:     value,
	})
}

func mapGet(raw map[string]any, key string) any {
	if raw == nil {
		return nil
	}
	return raw[key]
}

func firstTruthyString(raw map[string]any, keys ...string) string {
	for _, key := range keys {
		value := mapGet(raw, key)
		if jsTruthy(value) {
			return jsToString(value)
		}
	}
	return ""
}

func boolPointer(value bool) *bool { return &value }

// ApplyStreamAnalyticsDomainEvent mirrors applyStreamAnalyticsDomainEvent from
// stream_analytics_events.ts.
func (s *Service) ApplyStreamAnalyticsDomainEvent(ctx context.Context, event DomainEvent) error {
	if event.Source == "twitch-eventsub-test" {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Stream analytics requires a channel identity")
	}
	raw := doc.Map(event.Payload, "event")
	original := ""
	if event.Metadata != nil {
		original = jsStringOrEmpty(event.Metadata["originalEventType"])
	}
	occurredAt := event.OccurredAt
	store := s.store()
	switch event.Type {
	case "channel.bits.received":
		skip, err := s.ShouldSkipLegacyBitsEvent(ctx, event, original)
		if err != nil {
			return err
		}
		if skip {
			return nil
		}
		bits, ok := toNumberJS(mapGet(raw, "bits"))
		if ok && !math.IsNaN(bits) && !math.IsInf(bits, 0) && bits > 0 {
			return s.RecordStreamBitsEvent(ctx, BitsInput{
				ChannelID:  event.ChannelID,
				Bits:       jsRound(bits),
				OccurredAt: &occurredAt,
				EventKey:   event.EventKey,
			})
		}
		return nil
	case "channel.follow.received":
		return s.RecordStreamFollowEvent(ctx, FollowInput{
			ChannelID:  event.ChannelID,
			OccurredAt: &occurredAt,
			EventKey:   event.EventKey,
		})
	case "channel.subscription.received":
		tier := resolveTier(raw)
		isGift := resolveBool(raw, "is_gift")
		if err := s.RecordSubscriptionLedgerStart(ctx, LedgerStartInput{
			Platform:      "twitch",
			StreamerID:    event.ChannelID,
			StreamerLogin: resolveString(raw, "broadcaster_user_login"),
			StreamerName:  resolveString(raw, "broadcaster_user_name"),
			UserID:        resolveString(raw, "user_id"),
			UserLogin:     resolveString(raw, "user_login"),
			UserName:      resolveString(raw, "user_name"),
			Tier:          tier,
			IsGift:        isGift,
			SubbedAt:      &occurredAt,
			EventKey:      event.EventKey,
		}); err != nil {
			return err
		}
		if store != nil {
			_ = store.PublishWidgetSessionRefresh(ctx, event.ChannelID)
		}
		if !isGift {
			if err := s.RecordStreamSubEvent(ctx, SubInput{
				ChannelID:  event.ChannelID,
				Quantity:   1,
				Tier:       tier,
				OccurredAt: &occurredAt,
				EventKey:   event.EventKey,
			}); err != nil {
				return err
			}
		}
		return nil
	case "channel.subscription.gifted":
		return s.RecordStreamSubEvent(ctx, SubInput{
			ChannelID:  event.ChannelID,
			Quantity:   resolveGiftQuantity(raw),
			Tier:       resolveTier(raw),
			OccurredAt: &occurredAt,
			EventKey:   event.EventKey,
		})
	case "channel.subscription.ended":
		if err := s.RecordSubscriptionLedgerEnd(ctx, LedgerEndInput{
			Platform:   "twitch",
			StreamerID: event.ChannelID,
			UserID:     resolveString(raw, "user_id"),
			EndedAt:    &occurredAt,
			EventKey:   event.EventKey,
		}); err != nil {
			return err
		}
		if store != nil {
			_ = store.PublishWidgetSessionRefresh(ctx, event.ChannelID)
		}
		return nil
	case "stream.started":
		streamID := firstNonEmpty(event.StreamID, jsStringOrEmpty(mapGet(raw, "id")))
		if streamID == "" {
			streamID = fmt.Sprintf("stream-%s-%s", event.ChannelID, isoMillis(event.OccurredAt))
		}
		rawStarted := isoMillis(event.OccurredAt)
		if value := mapGet(raw, "started_at"); jsTruthy(value) {
			rawStarted = jsToString(value)
		}
		startedAt := parseDateOrNowAt(rawStarted, s.now())
		live, err := s.RecordStreamOnlineEvent(ctx, OnlineInput{
			ChannelID:    event.ChannelID,
			Channel:      resolveString(raw, "broadcaster_user_login"),
			StreamID:     streamID,
			StartedAt:    &startedAt,
			EventKey:     event.EventKey,
			ReopenClosed: boolPointer(false),
		})
		if err != nil {
			return err
		}
		if live {
			if growth := s.growth(); growth != nil {
				payloadID := ""
				if value, ok := mapGet(raw, "id").(string); ok {
					payloadID = value
				}
				stamp := ""
				if asyncTimestamp, ok := event.Metadata["messageTimestamp"].(string); ok && asyncTimestamp != "" {
					stamp = asyncTimestamp
				}
				staleRetry := false
				if value, ok := event.Metadata["staleRetry"].(bool); ok && value {
					staleRetry = true
				}
				growth.RecordOnlineObserved(ctx, event.ChannelID, OnlineEvent{
					EventKey:                 event.EventKey,
					Source:                   event.Source,
					Type:                     event.Type,
					StreamID:                 event.StreamID,
					PayloadID:                payloadID,
					JournaledAt:              event.JournaledAt,
					MetadataMessageTimestamp: stamp,
					StaleRetry:               staleRetry,
				})
			}
		}
		return nil
	case "stream.ended":
		return s.RecordStreamOfflineEvent(ctx, OfflineInput{
			ChannelID: event.ChannelID,
			EndedAt:   &occurredAt,
			EventKey:  event.EventKey,
		})
	default:
		return nil
	}
}
