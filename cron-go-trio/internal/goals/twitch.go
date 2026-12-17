package goals

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var (
	twitchID       = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
	countText      = regexp.MustCompile("^[0-9]{1,15}$")
	datePrefix     = regexp.MustCompile("^[0-9]{4}-[0-9]{2}-[0-9]{2}T")
	errObservation = errors.New("invalid Twitch goal observation")
)

type observation struct {
	id, kind, description, startedAt, endedAt string
	current, target                           int64
	ending, achieved                          bool
}

func count(v any) (int64, error) {
	if str, ok := v.(string); ok && countText.MatchString(str) {
		return strconv.ParseInt(str, 10, 64)
	}
	return integer(v, 0, maxSafe)
}
func validTime(str string) bool {
	_, ok := doc.ParseISO(str)
	return ok && len(str) <= 40 && datePrefix.MatchString(str)
}
func parseObservation(e domain.Event) (observation, error) {
	raw := doc.Map(e.Payload, "event")
	o := observation{id: doc.String(raw, "id"), kind: doc.String(raw, "type"), startedAt: doc.String(raw, "started_at"),
		description: doc.LimitRunes(doc.Trimmed(raw, "description"), 40)}
	if !twitchID.MatchString(o.id) || !validTime(o.startedAt) {
		return o, errObservation
	}
	switch o.kind {
	case "follower":
		o.kind = "follow"
	case "follow", "subscription", "subscription_count", "new_subscription", "new_subscription_count", "new_bit", "new_cheerer":
	default:
		return o, errObservation
	}
	switch doc.String(e.Payload, "subscription.type") {
	case "channel.goal.end":
		o.ending = true
		o.achieved = raw["is_achieved"] == true || raw["is_achieved"] == "true"
		if raw["ended_at"] != nil && raw["ended_at"] != "" {
			o.endedAt = doc.String(raw, "ended_at")
			if !validTime(o.endedAt) {
				return o, errObservation
			}
		}
	case "channel.goal.begin", "channel.goal.progress":
	default:
		return o, errObservation
	}
	var err error
	if o.current, err = count(raw["current_amount"]); err != nil {
		return o, err
	}
	if o.target, err = count(raw["target_amount"]); err != nil {
		return o, err
	}
	o.target = max(o.target, 1)
	return o, nil
}

func reached(g bson.M, at string) {
	if doc.String(g, "reachedAt") != "" || doc.Int(g, "current") < doc.Int(g, "target") && !doc.Bool(g, "achieved") {
		return
	}
	g["reachedAt"], g["reachedBy"] = at, "baseline"
	above := doc.Time(g, "aboveSeenAt")
	crossed := doc.Time(at)
	if !above.IsZero() && above.Before(crossed) {
		g["reachedAt"] = g["aboveSeenAt"]
	}
	if doc.Bool(g, "seenBelow") && (above.IsZero() || crossed.Sub(above) <= 10*time.Minute) {
		g["reachedBy"] = "event"
	}
}

func reduce(stored bson.M, o observation, at, receipt string, now time.Time) bson.M {
	if slices.Contains(doc.Array(stored, "receipts"), any(receipt)) {
		return nil
	}
	next := doc.Map(doc.Clone(stored))
	if next == nil {
		next = bson.M{"access": nil, "checkedAt": nil}
	}
	goals := doc.Array(next, "goals")
	var g bson.M
	for i, row := range goals {
		if doc.String(row, "id") == o.id {
			g = doc.Map(row)
			goals[i] = g
			break
		}
	}
	if g == nil {
		g = bson.M{"id": o.id, "type": o.kind, "startedAt": o.startedAt, "phase": "active", "achieved": nil, "endedAt": nil, "eventAt": nil, "seenAt": nil,
			"missingSince": nil, "seenBelow": false, "aboveSeenAt": nil, "reachedAt": nil, "reachedBy": nil}
		goals = append(goals, g)
	}
	timestamp, previous := doc.Time(at), doc.Time(g, "eventAt")
	if g["phase"] == "ended" || !o.ending && !previous.IsZero() && timestamp.Before(previous) {
		return nil
	}
	g["current"], g["target"], g["description"] = number(o.current), number(o.target), o.description
	if previous.IsZero() || timestamp.After(previous) {
		g["eventAt"] = at
	}
	crossing := at
	if o.ending {
		if o.endedAt == "" {
			o.endedAt = at
		}
		g["phase"], g["achieved"], g["endedAt"], g["missingSince"] = "ended", o.achieved, o.endedAt, nil
		if o.achieved {
			crossing = o.endedAt
		}
	} else if g["phase"] == "missing" && timestamp.After(doc.Time(g, "missingSince")) {
		g["phase"], g["missingSince"] = "active", nil
	}
	reached(g, crossing)
	if o.ending && doc.String(g, "reachedAt") == "" && doc.String(g, "aboveSeenAt") != "" {
		g["reachedAt"], g["reachedBy"] = g["aboveSeenAt"], "baseline"
	}
	if o.current < o.target && !(o.ending && o.achieved) {
		g["seenBelow"] = true
	}
	kept := make(bson.A, 0, len(goals))
	for _, row := range goals {
		since := doc.Time(row, "missingSince")
		if doc.String(row, "phase") == "ended" {
			since = doc.Time(row, "endedAt")
			if doc.Get(row, "endedAt") == nil {
				since = doc.Time(row, "eventAt")
			}
		}
		if doc.String(row, "phase") == "active" || now.Sub(since) < 24*time.Hour {
			kept = append(kept, row)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return doc.Time(kept[i], "startedAt").After(doc.Time(kept[j], "startedAt")) })
	receipts := append(bson.A{receipt}, doc.Array(stored, "receipts")...)
	next["goals"], next["receipts"] = kept[:min(20, len(kept))], receipts[:min(20, len(receipts))]
	return next
}

type visibleGoal struct {
	id, description, status string
	current, target         int64
}

func visible(stored bson.M, now time.Time) []visibleGoal {
	var list []visibleGoal
	for _, row := range doc.Array(stored, "goals") {
		item := visibleGoal{doc.String(row, "id"), doc.String(row, "description"), doc.String(row, "phase"), doc.Int(row, "current"), doc.Int(row, "target")}
		switch item.status {
		case "ended":
			if now.Sub(doc.Time(row, "endedAt")) >= 2*time.Hour {
				continue
			}
		case "active":
			if item.current >= item.target {
				item.status = "reached"
			}
		default:
			continue
		}
		list = append(list, item)
	}
	// Both stored and reduced lists are already newest-first.
	sort.SliceStable(list, func(i, j int) bool { return list[i].status != "ended" && list[j].status == "ended" })
	return list
}

type liveState struct {
	Revision int
	State    bson.M
}

func (s *store) readLive(ctx context.Context, channel string) (*liveState, error) {
	var current liveState
	err := s.live.FindOne(ctx, bson.M{"_id": channel + ":twitchgoals"}).Decode(&current)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &current, err
}

// ApplyTwitchGoalEvent is the channel.goal.* branch of overlay-interactions-v1.
func ApplyTwitchGoalEvent(ctx context.Context, env *core.Env, event domain.Event) error {
	if event.Source != "twitch-eventsub" || event.ChannelID == "" {
		return nil
	}
	o, err := parseObservation(event)
	if err != nil {
		return err
	}
	db, err := env.Mongo.Database(ctx, "overlay-interactions")
	if err != nil {
		return err
	}
	at := doc.String(event.Metadata, "messageTimestamp")
	if at == "" {
		at = doc.ISOTime(event.OccurredAt)
	}
	return open(db, env).saveLive(ctx, event.ChannelID, o, at, event.SourceEventID)
}

func (s *store) saveLive(ctx context.Context, channel string, o observation, at, receipt string) error {
	id := channel + ":twitchgoals"
	for attempt := 0; attempt < 12; attempt++ {
		old, err := s.readLive(ctx, channel)
		if err != nil {
			return err
		}
		var before bson.M
		if old != nil {
			before = old.State
		}
		now := doc.JSTime(s.env.Clock.Now())
		after := reduce(before, o, at, receipt, now)
		if after == nil {
			return nil
		}
		if old == nil {
			_, err = s.live.InsertOne(ctx, bson.M{"_id": id, "revision": 1, "state": after})
			if mongo.IsDuplicateKeyError(err) {
				continue
			}
			if err != nil {
				return err
			}
		} else {
			result, err := s.live.UpdateOne(ctx, bson.M{"_id": id, "revision": old.Revision}, bson.M{"$set": bson.M{"state": after, "revision": old.Revision + 1}})
			if err != nil {
				return err
			}
			if result.ModifiedCount == 0 {
				continue
			}
		}
		if !slices.Equal(visible(before, now), visible(after, now)) {
			s.refresh(ctx, channel)
		}
		return nil
	}
	return errors.New("concurrent live state update, retry delivery")
}
