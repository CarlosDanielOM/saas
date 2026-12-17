package domain

import (
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

var twitchTypes = map[string]string{
	"channel.bits.use": "channel.bits.received", "channel.cheer": "channel.bits.received", "channel.bit.use": "channel.bits.received",
	"channel.follow": "channel.follow.received", "channel.raid": "channel.raid.received", "channel.chat.notification": "channel.chat.notification",
	"channel.subscribe": "channel.subscription.received", "channel.subscription.message": "channel.subscription.received",
	"channel.subscription.gift": "channel.subscription.gifted", "channel.subscription.end": "channel.subscription.ended",
	"stream.online": "stream.started", "stream.offline": "stream.ended",
	"channel.poll.begin": "channel.poll.began", "channel.poll.progress": "channel.poll.updated", "channel.poll.end": "channel.poll.ended",
	"channel.prediction.begin": "channel.prediction.began", "channel.prediction.progress": "channel.prediction.updated",
	"channel.prediction.lock": "channel.prediction.locked", "channel.prediction.end": "channel.prediction.ended",
	"channel.hype_train.begin": "channel.hype_train.began", "channel.hype_train.progress": "channel.hype_train.updated", "channel.hype_train.end": "channel.hype_train.ended",
	"channel.ad_break.begin": "channel.ad_break.began",
	"channel.goal.begin":     "channel.goal.began", "channel.goal.progress": "channel.goal.updated", "channel.goal.end": "channel.goal.ended",
}

// Only the complete pre-subject journal shape may omit the Twitch identity.
func legacy(e Event, original string) bool {
	m := e.Metadata
	if e.Subject != nil || e.OwnerUserID != "" || original == "channel.raid" || has(m, "durableChatHandled") || has(m, "durableDefenseHandled") || e.ID.IsZero() {
		return false
	}
	for _, k := range []string{"subscriptionID", "subscriptionVersion", "messageTimestamp"} {
		if _, ok := m[k].(string); !ok {
			return false
		}
	}
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(e.SourceEventID); i++ {
		c := e.SourceEventID[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.!~*'()", rune(c)) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return e.EventKey == e.Source+":"+b.String()+":"+e.Type
}

func validateTwitch(e Event, original string) error {
	m, s := e.Metadata, e.Subject
	sub, v := doc(e.Payload["subscription"]), doc(e.Payload["event"])
	cond := doc(sub["condition"])
	const from, to, bc = "from_broadcaster_user_id", "to_broadcaster_user_id", "broadcaster_user_id"
	raid := original == "channel.raid"
	outgoing := raid && str(cond[from]) != "" && str(cond[to]) == ""
	expected := twitchTypes[original]
	if outgoing {
		expected = "channel.raid.sent"
	}
	if e.Topic != "channel" || expected != e.Type || v == nil || sub["type"] != original {
		return invalid("Twitch source/type/topic/originalEventType mismatch")
	}
	if !legacy(e, original) && (s["provider"] != "twitch" || s["kind"] != "streaming-account" || s["id"] != e.ChannelID) {
		return invalid("Twitch subject/channelID mismatch")
	}
	version := "1"
	if original == "channel.follow" || strings.HasPrefix(original, "channel.hype_train.") {
		version = "2"
	}
	if !optional(sub, text, "id") || has(sub, "version") && sub["version"] != version || !optional(sub, count, "cost") || !optional(sub, date, "created_at") || has(sub, "condition") && cond == nil {
		return invalid("Twitch subscription")
	}
	for _, k := range []string{from, to, bc} {
		value, ok := cond[k]
		if !ok {
			continue
		}
		if raid && k != bc && value == "" {
			opposite := from
			if k == from {
				opposite = to
			}
			if str(cond[opposite]) != "" && v[opposite] == str(cond[opposite]) {
				continue
			}
		}
		want := e.ChannelID
		if k == from {
			want = str(v[from])
		}
		if want == "" || value != want {
			return invalid("subscription.condition." + k + " mismatch")
		}
	}
	if has(m, "subscriptionID") && m["subscriptionID"] != str(sub["id"]) || has(m, "subscriptionVersion") && m["subscriptionVersion"] != str(sub["version"]) {
		return invalid("Twitch subscription metadata")
	}
	channelField := bc
	if raid {
		if str(cond[from]) != "" && str(cond[to]) != "" || !text(v[from]) || !count(v["viewers"]) {
			return invalid("Twitch raid direction or fields")
		}
		channelField = to
		if outgoing {
			channelField = from
		}
	}
	if v[channelField] != e.ChannelID || has(v, bc) && v[bc] != e.ChannelID {
		return invalid("Twitch payload/channelID mismatch")
	}
	switch original {
	case "channel.chat.notification":
		if !notification(v) {
			return invalid("chat notification")
		}
	case "channel.follow", "channel.subscribe", "channel.subscription.message", "channel.subscription.end":
		if !text(v["user_id"]) {
			return invalid("event.user_id")
		}
	case "stream.online":
		if !text(v["id"]) || v["id"] != e.StreamID {
			return invalid("Twitch streamID/event.id mismatch")
		}
	}
	if e.Type == "channel.bits.received" && !positive(v["bits"]) {
		return invalid("event.bits")
	}
	if !optional(v, count, "total", "cumulative_months", "duration_months", "months") || has(v, "total") && !strings.HasPrefix(original, "channel.hype_train.") && !positive(v["total"]) ||
		!optional(v, func(x any) bool { return x == nil || count(x) }, "cumulative_total", "streak_months") || !optional(v, boolean, "is_anonymous", "is_gift") ||
		!optional(v, func(x any) bool { return oneOf(x, "1000", "2000", "3000", "Prime") }, "tier", "sub_tier", "subscription_tier") {
		return invalid("Twitch count, flag or tier")
	}
	if !optional(v, func(x any) bool { _, ok := x.(string); return x == nil || ok }, "user_id", "user_login", "user_name", "broadcaster_user_login", "broadcaster_user_name", "to_broadcaster_user_login", "to_broadcaster_user_name", "from_broadcaster_user_login", "from_broadcaster_user_name") {
		return invalid("Twitch user fields")
	}
	if !optional(v, date, "followed_at", "started_at", "subscribed_at", "ended_at") || has(m, "messageTimestamp") && m["messageTimestamp"] != "" && !date(m["messageTimestamp"]) {
		return invalid("Twitch timestamp")
	}
	occurred := str(m["messageTimestamp"])
	if original == "channel.follow" && has(v, "followed_at") {
		occurred = str(v["followed_at"])
	}
	if original == "stream.online" && has(v, "started_at") {
		occurred = str(v["started_at"])
	}
	if occurred != "" {
		t, err := time.Parse(time.RFC3339Nano, occurred)
		if err != nil || t.UnixMilli() != e.OccurredAt.UnixMilli() {
			return invalid("Twitch occurredAt/payload timestamp mismatch")
		}
	}
	if !optional(m, count, "messageRetry") || !optional(m, boolean, "staleRetry", "durableChatHandled", "durableDefenseHandled") {
		return invalid("Twitch metadata")
	}
	if m["durableDefenseHandled"] == true && (e.Source != "twitch-eventsub" || outgoing || !raid && original != "channel.follow") {
		return invalid("invalid durableDefenseHandled scope")
	}
	return liveEvent(original, v, e.SourceEventID)
}

func notification(v bson.M) bool {
	if !texts(v, "notice_type", "message_id") || !boolean(v["chatter_is_anonymous"]) {
		return false
	}
	for _, k := range []string{"chatter_user_id", "chatter_user_login", "chatter_user_name", "system_message"} {
		if _, ok := v[k].(string); !ok {
			return false
		}
	}
	if v["chatter_is_anonymous"] == false && !text(v["chatter_user_id"]) {
		return false
	}
	msg := doc(v["message"])
	if _, ok := msg["text"].(string); !ok || array(msg["fragments"]) == nil {
		return false
	}
	switch v["notice_type"] {
	case "watch_streak":
		w := doc(v["watch_streak"])
		return positive(w["streak_count"]) && count(w["channel_points_awarded"])
	case "modiversary":
		return positive(doc(v["modiversary"])["months"])
	}
	return true
}
