package main

import (
	"context"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("goals", gameGoals) }

const (
	gameGoalsStore = "channel_goals"
	gameTotals     = "goal_contributions"
	gameOwner      = "991711"
)

func gameContribution(id string, at float64, amount int) bson.M {
	return bson.M{"_id": bson.NewObjectID().Hex(), "channel": gameOwner, "goal": id, "occurredAt": at, "amount": amount}
}

func gameGoals(ctx context.Context, s *lab.Suite) error {
	g := &gameLab{ctx: ctx, Suite: s}
	now := float64(time.Now().UnixMilli())
	g.account(gameOwner, "premium")
	fixed := func(id string) bson.M {
		return bson.M{"id": id, "mode": "fixed", "metric": "bits", "target": 4, "startsAt": now - 10000, "endsAt": now - 5000}
	}
	g.insert(gameGoalsStore, bson.M{"_id": gameOwner, "revision": 17, "goals": bson.A{fixed("hit"), fixed("miss"),
		bson.M{"id": "following", "mode": "current", "metric": "follows", "startsAt": now - 1, "target": 1},
		bson.M{"id": "tooMany", "mode": "current", "metric": "follows", "startsAt": now - 1, "target": 2},
		bson.M{"id": "later", "mode": "total", "metric": "bits", "startsAt": now + 60000, "target": 1}}})
	g.insert("follow_relationship_ledgers", bson.M{"platform": "twitch", "followed_id": gameOwner, "follower_id": "1", "status": "active"}, bson.M{"platform": "twitch", "followed_id": gameOwner, "follower_id": "2", "status": "inactive"})
	g.insert(gameTotals, gameContribution("hit", now-10000, 1), gameContribution("hit", now-5001, 3), gameContribution("miss", now-10001, 4), gameContribution("miss", now-5000, 4))
	g.once()
	g.expect(gameGoalsStore, gameOwner, bson.M{"revision": 17, "outcomes.hit.phase": "completed", "outcomes.hit.at": gameTimestamp{now, float64(time.Now().UnixMilli())}, "outcomes.miss.phase": "failed", "outcomes.miss.sequence": 1, "outcomes.miss.actionStatus": "none", "outcomes.following.phase": "completed", "outcomes.tooMany": gameAbsent{}, "outcomes.later": gameAbsent{}})
	g.index(gameTotals, false, "channel", "goal", "occurredAt")
	g.index(gameTotals, true, "expiresAt")
	if g.err != nil {
		return g.err
	}
	if err := s.Reset(ctx); err != nil {
		return err
	}
	g.account(gameOwner, "free")
	// May midnight in New York. March starts on UTC-5, April and May on UTC-4.
	now = float64(time.Date(2026, 5, 1, 4, 0, 0, 0, time.UTC).UnixMilli())
	march := float64(time.Date(2026, 3, 1, 5, 0, 0, 0, time.UTC).UnixMilli())
	april := float64(time.Date(2026, 4, 1, 4, 0, 0, 0, time.UTC).UnixMilli())
	action := func(text string) bson.M { return bson.M{"type": "message", "text": text} }
	rolling := func(id string) bson.M {
		return bson.M{"id": id, "mode": "rolling", "metric": "follows", "startsAt": march, "windowSeconds": 3600, "target": 2}
	}
	previous := func(at float64, status string) bson.M {
		return bson.M{"phase": "completed", "sequence": 3, "at": at, "actionStatus": status}
	}
	month := bson.M{"id": "mes", "mode": "monthly", "metric": "follows", "timeZone": "America/New_York", "startsAt": march, "createdAt": march, "target": 3, "actions": bson.M{"failure": action("falló 🌙")}}
	g.insert(gameGoalsStore, bson.M{"_id": gameOwner, "revision": 22, "goals": bson.A{month, rolling("drop"), rolling("running"), rolling("late"), rolling("future")},
		"outcomes": bson.M{"drop": previous(now-5000, "finished"), "running": previous(now-300000, "running"), "late": previous(now-300001, "running")}})
	g.insert(gameTotals, gameContribution("mes", march-1, 4), gameContribution("mes", april-1, 2), gameContribution("mes", april, 1), gameContribution("mes", now, 3),
		gameContribution("drop", now-3600000, 2), gameContribution("future", now+1, 2))
	g.pass(now)
	g.expect(gameGoalsStore, gameOwner, bson.M{"revision": 22, "monthlyCursors.mes": "2026-04", "outcomes.mes:2026-03.phase": "failed", "outcomes.mes:2026-03.actionSuppressed": "historical_catchup",
		"outcomes.mes:2026-03.actionStatus": "none", "outcomes.mes:2026-04": gameAbsent{}, "outcomes.mes:2026-05.phase": "completed",
		"outcomes.drop.sequence": 4, "outcomes.drop.phase": "failed", "outcomes.running.sequence": 3, "outcomes.running.actionStatus": "running", "outcomes.late.phase": "failed", "outcomes.late.sequence": 4, "outcomes.future": gameAbsent{}})
	g.insert(gameTotals, gameContribution("drop", now, 2))
	g.pass(now+1, gameChat(gameOwner, "falló 🌙", func() {
		g.expect(gameGoalsStore, gameOwner, bson.M{"monthlyCursors.mes": "2026-05", "outcomes.mes:2026-04.actionStatus": "running"})
	}))
	g.pass(now + 2)
	g.expect(gameGoalsStore, gameOwner, bson.M{"revision": 22, "monthlyCursors.mes": "2026-05", "outcomes.mes:2026-04.actionStatus": "finished", "outcomes.mes:2026-05.at": now,
		"outcomes.drop.phase": "completed", "outcomes.drop.sequence": 5, "outcomes.drop.at": now + 1, "outcomes.future.phase": "completed", "outcomes.running.sequence": 4})
	gameTwitchGoals(g, now+3)
	if g.err != nil {
		return g.err
	}
	return gameGoalsWarm(ctx, s)
}

func gameTwitchGoals(g *gameLab, now float64) {
	const hour = 3600000
	iso := func(at float64) string { return time.UnixMilli(int64(at)).UTC().Format("2006-01-02T15:04:05.000Z") }
	goal := func(id, kind, by string, age float64) bson.M {
		return bson.M{"id": id, "type": kind, "phase": "active", "current": 2, "target": 2, "startedAt": iso(now - 48*hour), "reachedAt": iso(now - age), "reachedBy": by}
	}
	ended := func(id string, above any) bson.M {
		return bson.M{"id": id, "type": "follow", "phase": "ended", "current": 1, "target": 2, "startedAt": iso(now - 48*hour), "endedAt": iso(now - 1), "achieved": false, "aboveSeenAt": above}
	}
	goals := bson.A{goal("old", "follow", "event", 6*hour+1), goal("unseen", "follow", "baseline", 1), goal("paid", "new_bit", "event", 1),
		goal("before", "follow", "event", 24*hour+1), goal("exact", "follow", "event", 6*hour), ended("seen", iso(now-2)), ended("lost", nil)}
	g.insert("overlay_interactions", bson.M{"_id": gameOwner + ":twitchgoals", "state": bson.M{"goals": goals, "receipts": bson.A{}, "access": "ok"}})
	success := bson.M{"type": "message", "text": "literal $(user) #(ignored)", "armedAt": now - 24*hour}
	failure := bson.M{"type": "ast", "text": "final #(reply)", "armedAt": now - 1}
	g.insert("commands", bson.M{"channelID": gameOwner, "cmd": "reply", "message": "到着", "enabled": true, "cooldown": 0})
	g.patch(gameGoalsStore, gameOwner, bson.M{"goals": bson.A{}, "revision": 23, "twitchActions": bson.A{bson.M{"type": "follow", "completion": success, "failure": failure}, bson.M{"type": "new_bit", "completion": success}},
		"outcomes.twitch:gone": bson.M{"at": now - 31*24*hour, "sequence": 1}, "outcomes.twitch:recent": bson.M{"at": now - 29*24*hour, "sequence": 1}})
	reject := gameChat(gameOwner, "literal $(user) #(ignored)", func() {
		g.expect(gameGoalsStore, gameOwner, bson.M{"outcomes.twitch:exact.actionStatus": "running", "outcomes.twitch:exact.at": now})
	})
	reject.status = 403
	reject.response = bson.M{"error": "Forbidden", "message": "denied"}
	g.pass(now, reject, gameChat(gameOwner, "final", nil), gameChat(gameOwner, "到着", nil))
	g.pass(now + 1)
	g.expect(gameGoalsStore, gameOwner, bson.M{"revision": 23, "outcomes.twitch:gone": gameAbsent{}, "outcomes.twitch:recent.sequence": 1, "outcomes.twitch:before": gameAbsent{}, "outcomes.twitch:seen": gameAbsent{},
		"outcomes.twitch:old.actionSuppressed": "historical_catchup", "outcomes.twitch:old.actionStatus": "none", "outcomes.twitch:unseen.actionSuppressed": "not_seen",
		"outcomes.twitch:paid.actionSuppressed": "plan", "outcomes.twitch:paid.actionStatus": "none", "outcomes.twitch:exact.actionStatus": "error", "outcomes.twitch:exact.sequence": 1,
		"outcomes.twitch:lost.actionStatus": "finished", "outcomes.twitch:lost.phase": "failed"})
	// Editing the channel during delivery fences later claims from the stale snapshot.
	g.patch(gameGoalsStore, gameOwner, bson.M{"twitchActions": bson.A{}, "goals": bson.A{
		bson.M{"id": "one", "mode": "fixed", "metric": "follows", "target": 1, "startsAt": now - 1000, "endsAt": now, "actions": bson.M{"failure": bson.M{"type": "message", "text": "edit"}}},
		bson.M{"id": "two", "mode": "fixed", "metric": "follows", "target": 1, "startsAt": now - 1000, "endsAt": now}}})
	g.pass(now+2, gameChat(gameOwner, "edit", func() { g.patch(gameGoalsStore, gameOwner, bson.M{"revision": 24, "outcomes.one.sequence": 2}) }))
	g.expect(gameGoalsStore, gameOwner, bson.M{"revision": 24, "outcomes.one.sequence": 2, "outcomes.one.actionStatus": "running", "outcomes.two": gameAbsent{}})
	g.pass(now + 3)
	g.expect(gameGoalsStore, gameOwner, bson.M{"outcomes.two.phase": "failed", "outcomes.two.at": now + 3})
}
