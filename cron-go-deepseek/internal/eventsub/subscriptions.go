package eventsub

const (
	// CanonicalBitsEventType is the current bits EventSub topic.
	CanonicalBitsEventType = "channel.bits.use"
	// BotAccountID is the bot/moderator Twitch identity preserved in
	// subscription conditions.
	BotAccountID = "698614112"
	// Legacy bits topics migrated to CanonicalBitsEventType.
	legacyCheerEventType = "channel.cheer"
	legacyBitUseType     = "channel.bit.use"
	// watchStreakMessageEnglish is WATCH_STREAK_MESSAGES.en.
	watchStreakMessageEnglish = "$(user) has a streak of $(twitch.streak) days!"
)

// LegacyBitsEventTypes is the exact ordered legacy bits topic list.
var LegacyBitsEventTypes = []string{legacyCheerEventType, legacyBitUseType}

// SubscriptionType mirrors SubscriptionType in utils/eventsub.ts.
type SubscriptionType struct {
	Type          string
	Version       string
	Condition     map[string]any
	Config        map[string]any
	AutoSubscribe bool
}

func botCondition(extra ...any) map[string]any {
	condition := map[string]any{"broadcaster_user_id": BotAccountID}
	for i := 0; i+1 < len(extra); i += 2 {
		key, _ := extra[i].(string)
		condition[key] = extra[i+1]
	}
	return condition
}

func channelSubscription(typ, version string, condition map[string]any, config map[string]any) SubscriptionType {
	return SubscriptionType{Type: typ, Version: version, Condition: condition, Config: config, AutoSubscribe: true}
}

// SubscriptionTypes is the exact ordered automatic EventSub registry.
var SubscriptionTypes = buildSubscriptionTypes()

func buildSubscriptionTypes() []SubscriptionType {
	interactionTopics := []string{
		"channel.poll.begin",
		"channel.poll.progress",
		"channel.poll.end",
		"channel.prediction.begin",
		"channel.prediction.progress",
		"channel.prediction.lock",
		"channel.prediction.end",
	}
	subscriptions := []SubscriptionType{
		channelSubscription("channel.chat.message", "1", botCondition("user_id", BotAccountID), nil),
		channelSubscription("channel.chat.notification", "1", botCondition("user_id", BotAccountID), map[string]any{
			"message": watchStreakMessageEnglish,
		}),
		channelSubscription("channel.follow", "2", botCondition("moderator_user_id", BotAccountID), map[string]any{
			"message": "$(user) has followed, Welcome to the stream!",
		}),
		channelSubscription("stream.online", "1", botCondition(), map[string]any{
			"message": "$(twitch.channel) is now live! Playing $(twitch.game)",
		}),
		channelSubscription("stream.offline", "1", botCondition(), map[string]any{
			"message": "$(twitch.channel) is now offline!",
		}),
		channelSubscription("channel.raid", "1", map[string]any{"to_broadcaster_user_id": BotAccountID}, map[string]any{
			"message":     "$(raid.channel) is raiding with $(raid.viewers) viewers!",
			"clipEnabled": true,
		}),
		{
			Type:          "channel.raid",
			Version:       "1",
			Condition:     map[string]any{"from_broadcaster_user_id": BotAccountID},
			Config:        map[string]any{"message": "", "minViewers": int32(0), "clipEnabled": false},
			AutoSubscribe: false,
		},
	}
	for _, topic := range interactionTopics {
		subscriptions = append(subscriptions, channelSubscription(topic, "1", botCondition(), nil))
	}
	subscriptions = append(subscriptions,
		channelSubscription("channel.hype_train.begin", "2", botCondition(), map[string]any{
			"message": "Hype train has started! It started at $(hypetrain.progress) and will end at $(hypetrain.end)",
		}),
		channelSubscription("channel.hype_train.progress", "2", botCondition(), map[string]any{
			"message": "Hype train has progressed to level $(hypetrain.level)!",
		}),
		channelSubscription("channel.hype_train.end", "2", botCondition(), map[string]any{
			"message": "Hype train has ended! It ended at level $(hypetrain.level) with $(hypetrain.progress)% progress!",
		}),
		channelSubscription("channel.goal.begin", "1", botCondition(), nil),
		channelSubscription("channel.goal.progress", "1", botCondition(), nil),
		channelSubscription("channel.goal.end", "1", botCondition(), nil),
		channelSubscription("channel.shoutout.receive", "1", botCondition("moderator_user_id", BotAccountID), map[string]any{
			"message": "$(shoutout.channel) has sent a shoutout to $(twitch.channel)!",
		}),
		channelSubscription("channel.ad_break.begin", "1", botCondition(), map[string]any{
			"message":    "$(ad.time) seconds of ad break has begun!",
			"endMessage": "Ad break has ended!",
			"endEnabled": true,
		}),
		channelSubscription("user.update", "1", map[string]any{"user_id": BotAccountID}, nil),
		channelSubscription("channel.subscribe", "1", botCondition(), map[string]any{
			"message": "$(user) subscribed with $(sub.tier) for the first time!",
		}),
		channelSubscription("channel.subscription.gift", "1", botCondition(), map[string]any{
			"message": "$(user) gifted a $(sub.tier) subscription to $(gifted.user)!",
		}),
		channelSubscription("channel.subscription.message", "1", botCondition(), map[string]any{
			"message": "$(user) resubscribed with $(sub.tier) for $(sub.months) months on a row!",
		}),
		channelSubscription("channel.subscription.end", "1", botCondition(), nil),
		channelSubscription("channel.update", "1", botCondition(), nil),
		channelSubscription(CanonicalBitsEventType, "1", botCondition(), map[string]any{
			"message": "$(user) cheered $(cheer.amount) bits!",
		}),
		channelSubscription("automod.message.hold", "1", botCondition(), nil),
	)
	return subscriptions
}

// IsLegacyBitsEventType reports whether typ is channel.cheer or
// channel.bit.use.
func IsLegacyBitsEventType(typ string) bool {
	for _, legacy := range LegacyBitsEventTypes {
		if typ == legacy {
			return true
		}
	}
	return false
}

// IsBitsEventType reports whether typ is the canonical or a legacy bits topic.
func IsBitsEventType(typ string) bool {
	return typ == CanonicalBitsEventType || IsLegacyBitsEventType(typ)
}

// CanonicalizeEventsubType maps legacy bits topics to the canonical topic.
func CanonicalizeEventsubType(typ string) string {
	if IsLegacyBitsEventType(typ) {
		return CanonicalBitsEventType
	}
	return typ
}

// GetEquivalentEventsubTypes returns the canonical topic and all legacy aliases
// for bits, otherwise just the canonical type.
func GetEquivalentEventsubTypes(typ string) []string {
	canonical := CanonicalizeEventsubType(typ)
	if canonical == CanonicalBitsEventType {
		out := make([]string, 0, len(LegacyBitsEventTypes)+1)
		out = append(out, CanonicalBitsEventType)
		out = append(out, LegacyBitsEventTypes...)
		return out
	}
	return []string{canonical}
}
