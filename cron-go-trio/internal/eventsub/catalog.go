// Package eventsub synchronizes managed Twitch webhook subscriptions and their
// local configuration, including the legacy Bits migration.
package eventsub

import (
	"encoding/json"
	"maps"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const bits = "channel.bits.use"

var legacy = []string{"channel.cheer", "channel.bit.use"}

type template struct {
	kind, version string
	outgoing      bool
	config        bson.M
}

func message(text string) bson.M { return bson.M{"message": text} }

// Keep subscription order stable, including the opted-in outbound raid and
// interaction subscriptions, because it defines provider request order.
var catalog = []template{
	{"channel.chat.message", "1", false, nil},
	{"channel.chat.notification", "1", false, message("$(user) has a streak of $(twitch.streak) days!")},
	{"channel.follow", "2", false, message("$(user) has followed, Welcome to the stream!")},
	{"stream.online", "1", false, message("$(twitch.channel) is now live! Playing $(twitch.game)")},
	{"stream.offline", "1", false, message("$(twitch.channel) is now offline!")},
	{"channel.raid", "1", false, bson.M{"message": "$(raid.channel) is raiding with $(raid.viewers) viewers!", "clipEnabled": true}},
	{"channel.raid", "1", true, bson.M{"message": "", "minViewers": int32(0), "clipEnabled": false}},
	{"channel.poll.begin", "1", false, nil}, {"channel.poll.progress", "1", false, nil}, {"channel.poll.end", "1", false, nil},
	{"channel.prediction.begin", "1", false, nil}, {"channel.prediction.progress", "1", false, nil}, {"channel.prediction.lock", "1", false, nil}, {"channel.prediction.end", "1", false, nil},
	{"channel.hype_train.begin", "2", false, message("Hype train has started! It started at $(hypetrain.progress) and will end at $(hypetrain.end)")},
	{"channel.hype_train.progress", "2", false, message("Hype train has progressed to level $(hypetrain.level)!")},
	{"channel.hype_train.end", "2", false, message("Hype train has ended! It ended at level $(hypetrain.level) with $(hypetrain.progress)% progress!")},
	{"channel.goal.begin", "1", false, nil}, {"channel.goal.progress", "1", false, nil}, {"channel.goal.end", "1", false, nil},
	{"channel.shoutout.receive", "1", false, message("$(shoutout.channel) has sent a shoutout to $(twitch.channel)!")},
	{"channel.ad_break.begin", "1", false, bson.M{"message": "$(ad.time) seconds of ad break has begun!", "endMessage": "Ad break has ended!", "endEnabled": true}},
	{"user.update", "1", false, nil},
	{"channel.subscribe", "1", false, message("$(user) subscribed with $(sub.tier) for the first time!")},
	{"channel.subscription.gift", "1", false, message("$(user) gifted a $(sub.tier) subscription to $(gifted.user)!")},
	{"channel.subscription.message", "1", false, message("$(user) resubscribed with $(sub.tier) for $(sub.months) months on a row!")},
	{"channel.subscription.end", "1", false, nil},
	{"channel.update", "1", false, nil},
	{bits, "1", false, message("$(user) cheered $(cheer.amount) bits!")},
	{"automod.message.hold", "1", false, nil},
}

func (t template) condition(id string) bson.M {
	switch t.kind {
	case "channel.raid":
		if t.outgoing {
			return bson.M{"from_broadcaster_user_id": id}
		}
		return bson.M{"to_broadcaster_user_id": id}
	case "user.update":
		return bson.M{"user_id": id}
	case "channel.chat.message", "channel.chat.notification":
		return bson.M{"broadcaster_user_id": id, "user_id": twitch.BotAccountID}
	case "channel.follow", "channel.shoutout.receive":
		return bson.M{"broadcaster_user_id": id, "moderator_user_id": twitch.BotAccountID}
	default:
		return bson.M{"broadcaster_user_id": id}
	}
}

func channel(row bson.M) string {
	for _, k := range []string{"broadcaster_user_id", "to_broadcaster_user_id", "from_broadcaster_user_id", "user_id"} {
		if id := doc.String(row, "condition", k); id != "" {
			return id
		}
	}
	return ""
}

func key(kind, version string, condition bson.M) string {
	populated := bson.M{}
	for k, v := range condition {
		if v != nil && v != "" {
			populated[k] = v
		}
	}
	// JSON map keys are sorted. The unused raid direction is often an empty string.
	raw, _ := json.Marshal(populated)
	return kind + ":" + version + ":" + string(raw)
}
func rowKey(row bson.M) string {
	return key(doc.String(row, "type"), doc.String(row, "version"), doc.Map(row, "condition"))
}

func healthy(row bson.M, now time.Time) bool {
	if row["status"] == "enabled" {
		return true
	}
	created := doc.Time(row, "created_at")
	return row["status"] == "webhook_callback_verification_pending" && !created.IsZero() && now.Sub(created) <= 30*time.Minute
}

func prefer(a, b bson.M) bool {
	if a["status"] != b["status"] {
		return a["status"] == "enabled"
	}
	left, right := doc.Time(a, "created_at"), doc.Time(b, "created_at")
	if !left.IsZero() && !right.IsZero() && !left.Equal(right) {
		return left.Before(right)
	}
	return doc.String(a, "id") < doc.String(b, "id")
}

var bitsFields = []string{"enabled", "message", "endMessage", "endEnabled", "clipEnabled", "minViewers", "delay", "cheerTiers"}

func config(row bson.M) bson.M {
	out := bson.M{}
	for _, k := range append(bitsFields, "temporalBanMessage", "todayFollows") {
		if value, ok := row[k]; ok {
			out[k] = value
		}
	}
	return out
}

func score(row bson.M) int {
	n := 0
	if row["enabled"] == false {
		n += 10
	}
	if doc.Truthy(row["message"]) {
		n += 4
	}
	if doc.Truthy(row["endMessage"]) {
		n += 2
	}
	if row["endEnabled"] == true {
		n += 2
	}
	if row["clipEnabled"] == true {
		n += 2
	}
	if doc.Truthy(row["temporalBanMessage"]) {
		n++
	}
	if len(doc.Array(row, "cheerTiers")) > 0 {
		n += 3
	}
	if doc.Float(row, "delay") != 0 {
		n++
	}
	if m := doc.Float(row, "minViewers"); m != 0 && m != 2 {
		n++
	}
	if row["todayFollows"] == true {
		n++
	}
	return n
}

func custom(k string, v any) bool {
	switch k {
	case "enabled":
		return v == false
	case "message", "endMessage":
		return doc.Trimmed(v) != ""
	case "endEnabled", "clipEnabled":
		return v == true
	case "cheerTiers":
		return len(doc.Array(v)) > 0
	case "minViewers", "delay":
		switch v.(type) {
		case int, int32, int64, float64, float32:
			return doc.IsFinite(doc.Float(v)) && ((k == "delay" && doc.Float(v) != 0) || (k == "minViewers" && doc.Float(v) != 2))
		}
	}
	return false
}

func bitsConfig(canonical bson.M, old []bson.M) bson.M {
	out := bson.M{}
	for _, k := range bitsFields {
		value, present := canonical[k]
		if !custom(k, value) {
			present = value != nil
			for _, row := range old {
				if v, ok := row[k]; ok {
					if custom(k, v) {
						value, present = v, true
						break
					}
					if !present {
						value, present = v, true
					}
				}
			}
		}
		if present {
			out[k] = value
		}
	}
	return out
}

func payload(row bson.M, id, name string, cfg bson.M) bson.M {
	out := bson.M{"channelID": id, "channel": name}
	for _, k := range []string{"id", "status", "type", "version", "condition", "created_at", "transport"} {
		if v, ok := row[k]; ok {
			out[k] = v
		}
	}
	if _, ok := row["cost"]; ok {
		out["cost"] = doc.NumberValue(doc.Float(row, "cost"))
	}
	maps.Copy(out, cfg)
	return out
}

// UpsertFields adds insert-only subscription defaults for fields the caller
// has not set. Existing subscriptions retain their other settings.
func UpsertFields(set bson.M) bson.M {
	defaults := bson.M{"__v": int32(0), "enabled": true, "message": "", "watchStreakEnabled": true, "modiversaryMessage": "", "modiversaryEnabled": true,
		"endMessage": "", "endEnabled": false, "minViewers": int32(2), "temporalBanMessage": "", "clipEnabled": false, "delay": int32(0),
		"cheerTiers": bson.A{}, "todayFollows": false, "remote_missing_since": nil}
	for k := range set {
		delete(defaults, k)
	}
	return bson.M{"$set": set, "$setOnInsert": defaults}
}
