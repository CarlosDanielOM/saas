package overlays

import (
	"errors"
	"maps"
	"math"
	"regexp"
	"slices"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var numeric = regexp.MustCompile("^[0-9]{1,15}$")

func count(value any, allowString bool) (float64, bool) {
	switch x := value.(type) {
	case string:
		if !allowString || !numeric.MatchString(x) {
			return 0, false
		}
	case int, int32, int64, float64, float32:
	default:
		return 0, false
	}
	n := doc.Number(value)
	return n, n >= 0 && n <= 9007199254740991 && math.Trunc(n) == n
}

func flag(v any) bool { return v == true || v == "true" }

func parseAd(raw bson.M) (bson.M, error) {
	duration, ok := count(raw["duration_seconds"], true)
	if !ok || !validTime(raw["started_at"]) {
		return nil, errors.New("invalid ad break")
	}
	return bson.M{"startedAt": raw["started_at"], "duration": int(min(duration, 600)), "automatic": flag(raw["is_automatic"])}, nil
}

func user(raw any, prefix string) bson.M {
	id, login, name := doc.String(raw, prefix+"_id"), doc.String(raw, prefix+"_login"), doc.String(raw, prefix+"_name")
	if id == "" || login == "" || doc.RuneCount(id) > 64 || doc.RuneCount(login) > 64 {
		return nil
	}
	if name == "" {
		name = login
	}
	return bson.M{"id": id, "login": login, "name": doc.LimitRunes(name, 64)}
}

func list(v any) []any {
	if v == nil {
		return nil
	}
	rows := doc.Array(v)
	if rows == nil {
		return []any{v}
	}
	return rows[:min(10, len(rows))]
}

func parseTrain(raw bson.M, ended bool, at string) (bson.M, error) {
	invalid := errors.New("invalid Twitch hype train")
	level, ok := count(raw["level"], true)
	total, valid := count(raw["total"], true)
	if !ok || !valid || !validText(raw["id"], 100) || !validTime(raw["started_at"]) {
		return nil, invalid
	}
	var err error
	optionalCount := func(v any) any {
		if v == nil || v == "" {
			return nil
		}
		n, ok := count(v, true)
		if !ok {
			err = invalid
		}
		return doc.NumberValue(n)
	}
	optionalTime := func(v any) any {
		if v == nil || v == "" {
			return nil
		}
		if !validTime(v) {
			err = invalid
		}
		return v
	}
	contributions := bson.A{}
	for _, v := range list(raw["top_contributions"]) {
		who := user(v, "user")
		amount := optionalCount(doc.Get(v, "total"))
		if who == nil || amount == nil {
			continue
		}
		kind := doc.String(v, "type")
		if kind != "bits" && kind != "subscription" {
			kind = "other"
		}
		contributions = append(contributions, bson.M{"user": who, "type": kind, "total": amount})
	}
	participants := bson.A{}
	for _, v := range list(raw["shared_train_participants"]) {
		if who := user(v, "broadcaster_user"); who != nil {
			participants = append(participants, who)
		}
	}
	kind := doc.String(raw, "type")
	if kind != "golden_kappa" && kind != "treasure" {
		kind = "regular"
	}
	train := bson.M{"id": raw["id"], "level": doc.NumberValue(max(1, level)), "total": doc.NumberValue(total),
		"phase": "active", "progress": nil, "goal": nil, "topContributions": contributions, "allTimeHigh": nil,
		"type": kind, "shared": flag(raw["is_shared_train"]), "sharedParticipants": participants, "startedAt": raw["started_at"],
		"expiresAt": nil, "endedAt": nil, "cooldownEndsAt": nil}
	if high := optionalCount(raw["all_time_high_level"]); high != nil {
		sum := optionalCount(raw["all_time_high_total"])
		if sum == nil {
			sum = 0
		}
		train["allTimeHigh"] = bson.M{"level": high, "total": sum}
	}
	if ended {
		train["phase"] = "ended"
		train["endedAt"] = optionalTime(raw["ended_at"])
		if train["endedAt"] == nil {
			if !validTime(at) {
				return nil, invalid
			}
			train["endedAt"] = at
		}
		train["cooldownEndsAt"] = optionalTime(raw["cooldown_ends_at"])
	} else {
		train["progress"], train["goal"] = optionalCount(raw["progress"]), optionalCount(raw["goal"])
		train["expiresAt"] = optionalTime(raw["expires_at"])
	}
	if err != nil {
		return nil, err
	}
	return train, nil
}

func receipts(current bson.M, receipt string) bson.A {
	old := doc.Array(current, "receipts")
	if slices.Contains(old, any(receipt)) {
		return nil
	}
	return append(bson.A{receipt}, old[:min(19, len(old))]...)
}

func reduceAd(current, ad bson.M, at, receipt string) bson.M {
	seen := receipts(current, receipt)
	if seen == nil || current != nil && !doc.Time(ad, "startedAt").After(doc.Time(current, "ad.startedAt")) {
		return nil
	}
	return bson.M{"ad": ad, "occurredAt": at, "receipts": seen}
}

func reduceTrain(current, train bson.M, at, receipt string) bson.M {
	seen := receipts(current, receipt)
	if seen == nil {
		return nil
	}
	next := maps.Clone(train)
	old, cleared := doc.Map(current, "train"), doc.Map(current, "cleared")
	if cleared != nil {
		if cleared["id"] == next["id"] && next["phase"] == "active" && !doc.Time(at).After(doc.Time(cleared, "at")) {
			return nil
		}
		if old == nil && cleared["id"] != next["id"] && !doc.Time(next, "startedAt").After(doc.Time(cleared, "startedAt")) {
			return nil
		}
	}
	if old != nil && old["id"] != next["id"] {
		if !doc.Time(next, "startedAt").After(doc.Time(old, "startedAt")) {
			return nil
		}
	} else if old != nil {
		if old["phase"] == "ended" {
			return nil
		}
		total, previous := doc.Float(next, "total"), doc.Float(old, "total")
		if next["phase"] == "active" {
			if total < previous || total == previous && !doc.Time(at).After(doc.Time(current, "occurredAt")) {
				return nil
			}
		} else {
			next["total"] = doc.NumberValue(max(total, previous))
		}
		next["level"] = doc.NumberValue(max(doc.Float(old, "level"), doc.Float(next, "level")))
		if next["allTimeHigh"] == nil {
			next["allTimeHigh"] = old["allTimeHigh"]
		}
	}
	return bson.M{"train": next, "occurredAt": at, "receipts": seen, "cleared": nil}
}
