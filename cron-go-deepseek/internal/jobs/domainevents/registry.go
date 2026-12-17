package domainevents

import (
	"dimacron/internal/domain"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ConsumerDefinition is the static registry entry for one domain event
// consumer. Handlers are resolved through buildHandlers in wiring.go.
type ConsumerDefinition struct {
	Consumer       string
	Topics         []domain.Topic
	SchemaVersions []int
	AdminReplay    bool
	MaxEventAgeMs  *int64
	EventFilter    bson.M
}

// Policy returns the shared schema/age/replay policy for this consumer.
func (c ConsumerDefinition) Policy() domain.DeliveryPolicy {
	return domain.DeliveryPolicy{
		Consumer:       c.Consumer,
		SchemaVersions: append([]int(nil), c.SchemaVersions...),
		AdminReplay:    c.AdminReplay,
		MaxEventAgeMs:  c.MaxEventAgeMs,
	}
}

func twitchSources() bson.M {
	return bson.M{"$in": bson.A{"twitch-eventsub", "twitch-eventsub-test"}}
}

func stringArray(values []string) bson.A {
	out := make(bson.A, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

// DomainEventConsumers returns the fifteen consumers in the exact registry
// order. Each call builds fresh filter maps for safe caller mutation in tests.
func DomainEventConsumers() []ConsumerDefinition {
	liveTypes := stringArray(domain.LiveEventDomainTypes)
	interactionTypes := append([]string{
		"channel.poll.began",
		"channel.poll.updated",
		"channel.poll.ended",
		"channel.prediction.began",
		"channel.prediction.updated",
		"channel.prediction.locked",
		"channel.prediction.ended",
	}, domain.LiveEventDomainTypes...)
	return []ConsumerDefinition{
		{
			Consumer:       "raid-history-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": "twitch-eventsub",
				"type":   bson.M{"$in": bson.A{"channel.raid.received", "channel.raid.sent"}},
			},
		},
		{
			Consumer:       "stream-timeline-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": "twitch-eventsub",
				"type": bson.M{"$in": bson.A{
					"channel.follow.received",
					"channel.subscription.received",
					"channel.subscription.gifted",
					"channel.bits.received",
					"channel.raid.received",
				}},
			},
		},
		{
			Consumer:       "channel-goals-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": "twitch-eventsub",
				"type": bson.M{"$in": bson.A{
					"channel.follow.received",
					"channel.subscription.received",
					"channel.subscription.gifted",
					"channel.bits.received",
				}},
			},
		},
		{
			Consumer:       "goal-custom-contributions-v1",
			Topics:         []domain.Topic{domain.TopicDomain},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": "goals-custom",
				"type":   "goal.item.added",
			},
		},
		{
			Consumer:       "widget-actions-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    false,
			MaxEventAgeMs:  domain.MaxAge(5 * 60 * 1000),
			EventFilter: bson.M{
				"source":    twitchSources(),
				"channelID": bson.M{"$exists": true},
				"type":      bson.M{"$nin": liveTypes},
			},
		},
		{
			Consumer:       "overlay-interactions-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    false,
			MaxEventAgeMs:  domain.MaxAge(86_400_000),
			EventFilter: bson.M{
				"source": "twitch-eventsub",
				"type":   bson.M{"$in": stringArray(interactionTypes)},
			},
		},
		{
			Consumer:       "follow-defense-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    false,
			MaxEventAgeMs:  domain.MaxAge(300_000),
			EventFilter: bson.M{
				"source":                         "twitch-eventsub",
				"metadata.durableDefenseHandled": true,
				"type":                           bson.M{"$in": bson.A{"channel.follow.received", "channel.raid.received"}},
			},
		},
		{
			Consumer:       "stream-analytics-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": twitchSources(),
				"type":   bson.M{"$nin": liveTypes},
			},
		},
		{
			Consumer:       "stream-operations-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": twitchSources(),
				"type":   bson.M{"$in": bson.A{"stream.started", "stream.ended"}},
			},
		},
		{
			Consumer:       "chat-announcements-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    false,
			MaxEventAgeMs:  domain.MaxAge(300_000),
			EventFilter: bson.M{
				"source":                      twitchSources(),
				"metadata.durableChatHandled": true,
				"$or": bson.A{
					bson.M{"type": bson.M{"$in": bson.A{
						"channel.bits.received",
						"channel.follow.received",
						"channel.subscription.received",
						"channel.subscription.gifted",
						"channel.subscription.ended",
						"stream.started",
						"stream.ended",
					}}},
					bson.M{
						"type":                      "channel.chat.notification",
						"payload.event.notice_type": bson.M{"$in": bson.A{"watch_streak", "modiversary"}},
					},
				},
			},
		},
		{
			Consumer:       "account-health-notifications-v1",
			Topics:         []domain.Topic{domain.TopicChannel},
			SchemaVersions: []int{1},
			AdminReplay:    false,
			MaxEventAgeMs:  domain.MaxAge(300_000),
			EventFilter: bson.M{
				"source":                      twitchSources(),
				"metadata.durableChatHandled": true,
				"type":                        "stream.started",
			},
		},
		{
			Consumer:       "polar-plan-v1",
			Topics:         []domain.Topic{domain.TopicDomain},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": "polar-webhook",
				"type":   bson.M{"$in": stringArray(domain.PolarPlanEventTypes)},
			},
		},
		{
			Consumer:       "polar-credits-v1",
			Topics:         []domain.Topic{domain.TopicDomain},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": "polar-webhook",
				"type":   "billing.customer.state.changed",
			},
		},
		{
			Consumer:       "polar-rewards-v1",
			Topics:         []domain.Topic{domain.TopicDomain},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source": "polar-webhook",
				"type":   "billing.order.paid",
			},
		},
		{
			Consumer:       "polar-gifts-v1",
			Topics:         []domain.Topic{domain.TopicDomain},
			SchemaVersions: []int{1},
			AdminReplay:    true,
			EventFilter: bson.M{
				"source":            "polar-webhook",
				"type":              "billing.order.paid",
				"payload.productId": bson.M{"$in": stringArray(domain.GiftPackProductIDs)},
			},
		},
	}
}

// FindConsumerDefinition locates one registry entry by exact consumer ID.
func FindConsumerDefinition(consumer string) (ConsumerDefinition, bool) {
	for _, definition := range DomainEventConsumers() {
		if definition.Consumer == consumer {
			return definition, true
		}
	}
	return ConsumerDefinition{}, false
}

// ConsumerIDs returns the registry IDs in canonical order.
func ConsumerIDs() []string {
	definitions := DomainEventConsumers()
	ids := make([]string, len(definitions))
	for i, definition := range definitions {
		ids[i] = definition.Consumer
	}
	return ids
}
