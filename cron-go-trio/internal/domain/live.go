package domain

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

var goalID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var digits = regexp.MustCompile(`^[0-9]{1,15}$`)

func liveCount(v any) bool     { return count(v) || digits.MatchString(str(v)) }
func optionalCount(v any) bool { return v == nil || v == "" || liveCount(v) }
func liveText(v any, limit int) bool {
	return strings.TrimSpace(str(v)) != "" && utf8.RuneCountInString(str(v)) <= limit
}
func liveEvent(original string, v bson.M, receipt string) error {
	switch {
	case strings.HasPrefix(original, "channel.poll.") || strings.HasPrefix(original, "channel.prediction."):
		if !interaction(original, v, receipt) {
			return invalid("invalid Twitch interaction")
		}
	case strings.HasPrefix(original, "channel.goal."):
		if !goalID.MatchString(str(v["id"])) || !oneOf(v["type"], "follow", "follower", "subscription", "subscription_count", "new_subscription", "new_subscription_count", "new_bit", "new_cheerer") ||
			!liveCount(v["current_amount"]) || !liveCount(v["target_amount"]) || !date(v["started_at"]) {
			return invalid("invalid Twitch goal")
		}
	case original == "channel.ad_break.begin":
		if !date(v["started_at"]) || !liveCount(v["duration_seconds"]) {
			return invalid("invalid ad break")
		}
	case strings.HasPrefix(original, "channel.hype_train."):
		ended := original == "channel.hype_train.end"
		if !liveText(v["id"], 100) || !liveCount(v["level"]) || !liveCount(v["total"]) || !date(v["started_at"]) || !optionalCount(v["all_time_high_level"]) {
			return invalid("invalid hype train")
		}
		if level := v["all_time_high_level"]; level != nil && level != "" && !optionalCount(v["all_time_high_total"]) {
			return invalid("invalid hype train record")
		}
		if !ended && (!optionalCount(v["progress"]) || !optionalCount(v["goal"])) {
			return invalid("invalid hype train progress")
		}
		field := "expires_at"
		if ended {
			field = "cooldown_ends_at"
		}
		if v[field] != "" && !nullableDate(v[field]) {
			return invalid("invalid hype train timestamp")
		}
		entries := array(v["top_contributions"])
		if entries == nil {
			entries = bson.A{v["top_contributions"]}
		}
		for _, x := range entries[:min(len(entries), 10)] {
			if !optionalCount(doc(x)["total"]) {
				return invalid("invalid hype train contribution")
			}
		}
	}
	return nil
}

func interaction(original string, v bson.M, receipt string) bool {
	if !liveText(v["id"], 100) || !liveText(v["title"], 200) || !liveText(receipt, 200) || !date(v["started_at"]) {
		return false
	}
	poll := strings.HasPrefix(original, "channel.poll.")
	begin := strings.HasSuffix(original, ".begin")
	end := strings.HasSuffix(original, ".end")
	field, deadline, limit := "outcomes", "locks_at", 10
	if poll {
		field, deadline, limit = "choices", "ends_at", 5
	}
	if end {
		if !date(v["ended_at"]) || poll && !oneOf(v["status"], "completed", "terminated", "archived") || !poll && !oneOf(v["status"], "resolved", "canceled") {
			return false
		}
	} else if strings.HasSuffix(original, ".lock") {
		if !date(v["locked_at"]) {
			return false
		}
	} else if !date(v[deadline]) {
		return false
	}
	choices := array(v[field])
	if len(choices) < 2 || len(choices) > limit {
		return false
	}
	ids := map[string]bool{}
	for _, x := range choices {
		c := doc(x)
		id := str(c["id"])
		if !liveText(id, 100) || !liveText(c["title"], 200) || ids[id] {
			return false
		}
		ids[id] = true
		valid := func(v any) bool { return v == nil && begin || count(v) }
		if poll {
			if !valid(c["votes"]) || c["channel_points_votes"] != nil && !count(c["channel_points_votes"]) {
				return false
			}
			votes, _ := number(c["votes"])
			points, _ := number(c["channel_points_votes"])
			if points > votes {
				return false
			}
		} else if !valid(c["users"]) || !valid(c["channel_points"]) {
			return false
		}
	}
	return !end || poll || v["status"] != "resolved" || ids[str(v["winning_outcome_id"])]
}
