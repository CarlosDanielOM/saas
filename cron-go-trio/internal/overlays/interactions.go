// Package overlays projects EventSub notifications to public overlay state.
package overlays

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"strings"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/goals"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type projection func(bson.M) bson.M

func Interactions(ctx context.Context, env *core.Env, e domain.Event) error {
	if e.Source != "twitch-eventsub" || e.ChannelID == "" {
		return nil
	}
	kind := doc.String(e.Payload, "subscription.type")
	raw := doc.Map(e.Payload, "event")
	at := doc.String(e.Metadata, "messageTimestamp")
	if at == "" {
		at = doc.ISOTime(e.OccurredAt)
	}
	receipt := e.SourceEventID
	var key string
	var reduce projection
	switch kind {
	case "channel.goal.begin", "channel.goal.progress", "channel.goal.end":
		return goals.ApplyTwitchGoalEvent(ctx, env, e)
	case "channel.hype_train.begin", "channel.hype_train.progress", "channel.hype_train.end":
		train, err := parseTrain(raw, kind == "channel.hype_train.end", at)
		if err != nil {
			return err
		}
		key = "hypetrain"
		reduce = func(current bson.M) bson.M { return reduceTrain(current, train, at, receipt) }
	case "channel.ad_break.begin":
		ad, err := parseAd(raw)
		if err != nil {
			return err
		}
		key = "adbreak"
		reduce = func(current bson.M) bson.M { return reduceAd(current, ad, at, receipt) }
	default:
		next, err := ParseInteraction(kind, raw, at, receipt)
		if err != nil {
			return err
		}
		key = doc.String(next, "kind")
		reduce = func(current bson.M) bson.M { return reduceInteraction(current, next) }
	}
	db, err := env.Mongo.Database(ctx, "overlay-interactions")
	if err != nil {
		return err
	}
	return save(ctx, collection{db.Collection("overlay_interactions")}, e.ChannelID+":"+key, reduce)
}

type store interface {
	read(context.Context, string) (bson.M, error)
	write(ctx context.Context, id string, old, next bson.M) (bool, error)
}
type collection struct{ c *mongo.Collection }

func (s collection) read(ctx context.Context, id string) (bson.M, error) {
	var row bson.M
	err := s.c.FindOne(ctx, bson.M{"_id": id}).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return row, err
}

func (s collection) write(ctx context.Context, id string, old, next bson.M) (bool, error) {
	if old == nil {
		next["_id"] = id
		_, err := s.c.InsertOne(ctx, next)
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return err == nil, err
	}
	result, err := s.c.UpdateOne(ctx, bson.M{"_id": id, "revision": old["revision"]}, bson.M{"$set": next})
	if err != nil {
		return false, err
	}
	return result.ModifiedCount != 0, nil
}

// Re-reduce against the new snapshot after a duplicate insert or lost CAS.
// Never reuse a previous attempt's endedAt, high score or revision.
func save(ctx context.Context, s store, id string, reduce projection) error {
	for range 12 {
		old, err := s.read(ctx, id)
		if err != nil {
			return err
		}
		state := reduce(doc.Map(old, "state"))
		if state == nil {
			return nil
		}
		revision := state["revision"]
		if revision == nil {
			revision = doc.NumberValue(doc.Float(old, "revision") + 1)
		}
		ok, err := s.write(ctx, id, old, bson.M{"state": state, "revision": revision})
		if err != nil || ok {
			return err
		}
	}
	if strings.HasSuffix(id, ":poll") || strings.HasSuffix(id, ":prediction") {
		return errors.New("Concurrent interaction update; retry delivery")
	}
	return errors.New("Concurrent live state update; retry delivery")
}

var timestampPrefix = regexp.MustCompile("^[0-9]{4}-[0-9]{2}-[0-9]{2}T")

func validText(v any, limit int) bool {
	text, ok := v.(string)
	return ok && doc.TrimSpace(text) != "" && doc.RuneCount(text) <= limit
}

func validTime(v any) bool {
	text := doc.String(v)
	_, ok := doc.ParseISO(text)
	return ok && len(text) <= 40 && timestampPrefix.MatchString(text)
}

// ParseInteraction validates a poll or prediction and returns its public
// snapshot before ordering and revision assignment. It performs no I/O.
func ParseInteraction(kind string, raw bson.M, at, receipt string) (bson.M, error) {
	invalid := errors.New("invalid Twitch interaction")
	var name, field, deadline string
	limit := 5
	switch kind {
	case "channel.poll.begin", "channel.poll.progress", "channel.poll.end":
		name, field, deadline = "poll", "choices", "ends_at"
	case "channel.prediction.begin", "channel.prediction.progress", "channel.prediction.lock", "channel.prediction.end":
		name, field, deadline = "prediction", "outcomes", "locks_at"
		limit = 10
	default:
		return nil, invalid
	}
	if !validText(raw["id"], 100) || !validText(raw["title"], 200) || !validTime(raw["started_at"]) || !validTime(at) || !validText(receipt, 200) {
		return nil, invalid
	}
	next := bson.M{"kind": name, "id": raw["id"], "title": raw["title"], "startedAt": raw["started_at"], "deadline": nil, "endedAt": nil, "winnerId": nil, "occurredAt": at, "receipt": receipt, "revision": 0}
	switch {
	case strings.HasSuffix(kind, ".end"):
		status := doc.String(raw, "status")
		if !validTime(raw["ended_at"]) {
			return nil, invalid
		}
		if name == "poll" {
			if status != "completed" && status != "terminated" && status != "archived" {
				return nil, invalid
			}
		} else if status != "resolved" && status != "canceled" {
			return nil, invalid
		}
		next["phase"], next["endedAt"] = status, raw["ended_at"]
	case strings.HasSuffix(kind, ".lock"):
		if !validTime(raw["locked_at"]) {
			return nil, invalid
		}
		next["phase"] = "locked"
	default:
		if !validTime(raw[deadline]) {
			return nil, invalid
		}
		next["phase"], next["deadline"] = "active", raw[deadline]
	}
	data := doc.Array(raw, field)
	if len(data) < 2 || len(data) > limit {
		return nil, invalid
	}
	ids := map[string]bool{}
	choices := bson.A{}
	for _, v := range data {
		id, title := doc.String(v, "id"), doc.String(v, "title")
		if !validText(id, 100) || !validText(title, 200) || ids[id] {
			return nil, invalid
		}
		ids[id] = true
		item := bson.M{"id": id, "title": title, "votes": 0, "users": 0, "points": 0}
		read := func(k string) (float64, bool) {
			value := doc.Get(v, k)
			if value == nil && (k == "channel_points_votes" || strings.HasSuffix(kind, ".begin")) {
				return 0, true
			}
			return count(value, false)
		}
		if name == "poll" {
			votes, ok := read("votes")
			points, valid := read("channel_points_votes")
			if !ok || !valid || points > votes {
				return nil, invalid
			}
			item["votes"], item["channelPointsVotes"] = doc.NumberValue(votes), doc.NumberValue(points)
		} else {
			users, ok := read("users")
			points, valid := read("channel_points")
			if !ok || !valid {
				return nil, invalid
			}
			item["users"], item["points"] = doc.NumberValue(users), doc.NumberValue(points)
			if color, ok := doc.Get(v, "color").(string); ok {
				if color != "pink" {
					color = "blue"
				}
				item["color"] = color
			}
		}
		choices = append(choices, item)
	}
	if next["phase"] == "resolved" {
		winner := doc.String(raw, "winning_outcome_id")
		if !ids[winner] {
			return nil, invalid
		}
		next["winnerId"] = winner
	}
	next["choices"] = choices
	return next, nil
}

func rank(phase any) int {
	switch phase {
	case "active":
		return 0
	case "locked":
		return 1
	default:
		return 2
	}
}

func reduceInteraction(current, incoming bson.M) bson.M {
	next := maps.Clone(incoming)
	if current != nil {
		if current["receipt"] == next["receipt"] {
			return nil
		}
		if current["id"] != next["id"] {
			if !doc.Time(next, "startedAt").After(doc.Time(current, "startedAt")) {
				return nil
			}
		} else {
			old, n := rank(current["phase"]), rank(next["phase"])
			if n < old || n == old && doc.Time(next, "occurredAt").Before(doc.Time(current, "occurredAt")) {
				return nil
			}
			if old == 2 && n == 2 {
				next["endedAt"] = current["endedAt"]
			}
		}
	}
	next["revision"] = doc.NumberValue(doc.Float(current, "revision") + 1)
	return next
}
