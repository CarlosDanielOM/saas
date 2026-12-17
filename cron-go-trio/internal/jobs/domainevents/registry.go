package domainevents

import (
	"time"

	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var definitions = registry()

func registry() []domain.Definition {
	const twitch = "twitch-eventsub"
	const polar = "polar-webhook"
	const short = 5 * time.Minute
	in := func(types ...string) bson.M { return bson.M{"$in": types} }
	both := in(twitch, "twitch-eventsub-test")
	live := []string{"channel.hype_train.began", "channel.hype_train.updated", "channel.hype_train.ended", "channel.ad_break.began", "channel.goal.began", "channel.goal.updated", "channel.goal.ended"}
	interactions := []string{"channel.poll.began", "channel.poll.updated", "channel.poll.ended", "channel.prediction.began", "channel.prediction.updated", "channel.prediction.locked", "channel.prediction.ended"}
	metrics := []string{"channel.follow.received", "channel.subscription.received", "channel.subscription.gifted", "channel.bits.received"}
	plan := in("billing.order.paid", "billing.subscription.updated", "billing.customer.state.changed",
		"provider.polar.subscription.created", "provider.polar.subscription.active", "provider.polar.subscription.canceled", "provider.polar.subscription.uncanceled", "provider.polar.subscription.past_due", "provider.polar.subscription.revoked",
		"provider.polar.benefit_grant.created", "provider.polar.benefit_grant.updated", "provider.polar.benefit_grant.cycled", "provider.polar.benefit_grant.revoked")
	gifts := in("6e0c530d-affc-44be-a51b-e11453ef1fa7", "815d0efe-1d23-4fca-8762-ae3a9253b0bc", "7d0d5f0e-102a-4255-abf3-6f379e2da4ce")
	return []domain.Definition{
		{ID: "raid-history-v1", Topic: "channel", AdminReplay: true, Filter: bson.M{"source": twitch, "type": in("channel.raid.received", "channel.raid.sent")}},
		{ID: "stream-timeline-v1", Topic: "channel", AdminReplay: true, Filter: bson.M{"source": twitch, "type": in(append(metrics, "channel.raid.received")...)}},
		{ID: "channel-goals-v1", Topic: "channel", AdminReplay: true, Filter: bson.M{"source": twitch, "type": in(metrics...)}},
		{ID: "goal-custom-contributions-v1", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": "goals-custom", "type": "goal.item.added"}},
		{ID: "widget-actions-v1", Topic: "channel", MaxAge: short, Filter: bson.M{"source": both, "channelID": bson.M{"$exists": true}, "type": bson.M{"$nin": live}}},
		{ID: "overlay-interactions-v1", Topic: "channel", MaxAge: 24 * time.Hour, Filter: bson.M{"source": twitch, "type": in(append(interactions, live...)...)}},
		{ID: "follow-defense-v1", Topic: "channel", MaxAge: short, Filter: bson.M{"source": twitch, "metadata.durableDefenseHandled": true, "type": in("channel.follow.received", "channel.raid.received")}},
		{ID: "stream-analytics-v1", Topic: "channel", AdminReplay: true, Filter: bson.M{"source": both, "type": bson.M{"$nin": live}}},
		{ID: "stream-operations-v1", Topic: "channel", AdminReplay: true, Filter: bson.M{"source": both, "type": in("stream.started", "stream.ended")}},
		{ID: "chat-announcements-v1", Topic: "channel", MaxAge: short, Filter: bson.M{"source": both, "metadata.durableChatHandled": true, "$or": bson.A{
			bson.M{"type": in(append(metrics, "channel.subscription.ended", "stream.started", "stream.ended")...)},
			bson.M{"type": "channel.chat.notification", "payload.event.notice_type": in("watch_streak", "modiversary")}}}},
		{ID: "account-health-notifications-v1", Topic: "channel", MaxAge: short, Filter: bson.M{"source": both, "metadata.durableChatHandled": true, "type": "stream.started"}},
		{ID: "polar-plan-v1", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": polar, "type": plan}},
		{ID: "polar-credits-v1", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": polar, "type": "billing.customer.state.changed"}},
		{ID: "polar-rewards-v1", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": polar, "type": "billing.order.paid"}},
		{ID: "polar-gifts-v1", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": polar, "type": "billing.order.paid", "payload.productId": gifts}},
	}
}

func lookup(id string) *domain.Definition {
	for i := range definitions {
		if definitions[i].ID == id {
			return &definitions[i]
		}
	}
	return nil
}

// Bind runs at package initialization, before any worker starts.
func Bind(id string, h domain.Handler) {
	d := lookup(id)
	if d == nil || d.Handler != nil || h == nil {
		panic("invalid or duplicate domain consumer binding: " + id)
	}
	d.Handler = h
}
