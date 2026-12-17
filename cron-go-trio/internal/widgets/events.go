package widgets

import (
	"context"
	"errors"
	"math"
	"slices"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const bitsEvent = "channel.bits.received"

func Actions(ctx context.Context, env *core.Env, e domain.Event) error {
	if e.Topic != "channel" || e.SchemaVersion != 1 || e.ChannelID == "" || e.Type != bitsEvent || (e.Source != "twitch-eventsub" && e.Source != "twitch-eventsub-test") {
		return nil
	}
	if !channelID.MatchString(e.ChannelID) {
		return invalidChannel
	}
	db, err := env.Mongo.Database(ctx, "widget-event-targets")
	if err != nil {
		return err
	}
	return applyEvent(ctx, newStore(db, true), e, func() float64 { return float64(env.Clock.Now().UnixMilli()) }, random)
}

func eligible(settings bson.M, e domain.Event, now float64) bool {
	if !doc.Bool(settings, "enabled") || !doc.Bool(settings, "active") || e.OccurredAt.IsZero() || e.JournaledAt.IsZero() {
		return false
	}
	switch settings["activeSince"].(type) {
	case int, int32, int64, float64:
	default:
		return false
	}
	since := doc.Float(settings, "activeSince")
	at := float64(min(e.OccurredAt.UnixMilli(), e.JournaledAt.UnixMilli()))
	return !math.IsInf(since, 0) && at >= since && now-at <= 300000 && (e.Source == "twitch-eventsub" || e.Source == "twitch-eventsub-test" && doc.Bool(settings, "allowTestEvents"))
}

func active(id string) bson.M {
	return bson.M{"_id": id, "eventSettings.enabled": true, "eventSettings.active": true}
}

func applyEvent(ctx context.Context, s store, e domain.Event, clock func() float64, pick choose) error {
	target, err := s.read(ctx, active(e.ChannelID), bson.M{"eventSettings": 1})
	if err != nil || !eligible(doc.Map(target, "eventSettings"), e, clock()) {
		return err
	}
	for range 20 {
		filter := active(e.ChannelID)
		row, err := s.read(ctx, filter, bson.M{"eventSettings": 1, "state": 1, "revision": 1, "eventReceipts": 1})
		if err != nil {
			return err
		}
		now := clock()
		if !eligible(doc.Map(row, "eventSettings"), e, now) {
			return nil
		}
		paid, err := s.premium(ctx, e.ChannelID)
		if err != nil || !paid {
			return err
		}
		receipts := bson.A{}
		for _, r := range doc.Array(row, "eventReceipts") {
			if doc.String(r, "key") == e.EventKey {
				return nil
			}
			if now-doc.Float(r, "at") < 86400000 {
				receipts = append(receipts, r)
			}
		}
		state := doc.Map(row, "state")
		matched, err := applyRules(state, doc.Array(row, "eventSettings.rules"), e, pick)
		if err != nil || !matched {
			return err
		}
		filter["revision"] = row["revision"]
		receipts = append(receipts, bson.M{"key": e.EventKey, "at": now})
		saved, err := s.update(ctx, filter, revisionUpdate(bson.M{"state": state, "eventReceipts": receipts}))
		if err != nil || saved {
			return err
		}
	}
	return errors.New("Widget event state is busy; retry delivery")
}

func applyRules(state bson.M, rules []any, e domain.Event, pick choose) (bool, error) {
	bits := doc.Float(e.Payload, "event.bits")
	if e.Type != bitsEvent || bits < 1 || bits > 9007199254740991 || math.Trunc(bits) != bits {
		return false, nil
	}
	matched := false
	for _, rule := range rules {
		if !doc.Bool(rule, "enabled") || doc.String(rule, "event") != e.Type || bits < doc.Float(rule, "minBits") || (doc.Get(rule, "maxBits") != nil && bits > doc.Float(rule, "maxBits")) {
			continue
		}
		if !matched {
			if err := normalize(state); err != nil {
				return false, err
			}
		}
		matched = true
		action := doc.Map(rule, "action")
		kind := doc.String(action, "type")
		amount := int(doc.Int(action, "amount"))
		chosen := doc.Array(action, "perkIds")
		roles := []string{doc.String(action, "role")}
		if roles[0] == "both" || len(chosen) > 0 {
			roles = []string{"killer", "survivor"}
		} else if roles[0] == "current" {
			role, _, err := pack(state)
			if err != nil {
				return false, err
			}
			roles[0] = role
		}
		targets, wins := doc.Map(state, "config.targets"), doc.Map(state, "wins")
		for _, role := range roles {
			switch kind {
			case "add-perks", "remove-perks":
				changePerks(doc.Map(state, "config"), role, kind == "add-perks", amount, chosen, pick)
			case "add-win-target":
				targets[role] = min(20, int(doc.Int(targets, role))+amount)
			case "remove-wins":
				wins[role] = max(0, int(doc.Int(wins, role))-amount)
			case "reset-wins":
				wins[role] = 0
			case "set-win-target":
				targets[role] = amount
				wins[role] = min(int(doc.Int(wins, role)), amount)
			}
		}
	}
	return matched, nil
}

func sample(pool []string, n int, pick choose) []string {
	var result []string
	for len(result) < n && len(pool) > 0 {
		i := pick(len(pool))
		result = append(result, pool[i])
		pool = slices.Delete(pool, i, i+1)
	}
	return result
}

func changePerks(cfg bson.M, role string, add bool, amount int, chosen []any, pick choose) {
	on := enabledPerks(cfg, role)
	room := max(0, len(on)-4)
	var ids []string
	if len(chosen) > 0 {
		for _, v := range chosen {
			id := doc.String(v)
			if add && slices.Contains(perks[role], id) || !add && len(ids) < room && slices.Contains(on, id) {
				ids = append(ids, id)
			}
		}
	} else if add {
		off := idSet(doc.Array(cfg, "excludedIds"))
		var pool []string
		for _, id := range perks[role] {
			if off[id] {
				pool = append(pool, id)
			}
		}
		ids = sample(pool, amount, pick)
	} else {
		ids = sample(on, min(room, amount), pick)
	}
	settings := doc.Map(cfg, "perkTuning")
	excluded := doc.Array(cfg, "excludedIds")
	for _, id := range ids {
		item := tuning(cfg, id)
		copies := 1
		if add {
			if len(chosen) > 0 {
				was := 0
				if slices.Contains(on, id) {
					was = item.copies
				}
				copies = min(5, was+amount)
			}
			excluded = slices.DeleteFunc(excluded, func(v any) bool { return v == id })
		} else {
			excluded = append(excluded, id)
		}
		if copies == 1 && item.weight == 1 {
			delete(settings, id)
		} else {
			settings[id] = bson.M{"copies": copies, "weight": item.weight}
		}
	}
	cfg["excludedIds"] = excluded
}
