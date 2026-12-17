package main

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("goals", gameGoalsCase)
}

func gameGoalsIso(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}

func gameGoalsGoal(id, name, metric, mode string, target, createdAt, startsAt int64, extra bson.M) bson.M {
	doc := bson.M{
		"id":        id,
		"name":      name,
		"metric":    metric,
		"mode":      mode,
		"target":    float64(target),
		"createdAt": float64(createdAt),
		"startsAt":  float64(startsAt),
	}
	for key, value := range extra {
		doc[key] = value
	}
	return doc
}

func gameGoalsContribution(id, channel, goal string, occurredAt, amount int64) bson.M {
	return bson.M{
		"_id":        id,
		"channel":    channel,
		"goal":       goal,
		"occurredAt": float64(occurredAt),
		"amount":     float64(amount),
	}
}

func gameGoalsOutcome(g *gameCase, doc bson.M, key, label string) bson.M {
	outcomes := g.requireMap(doc["outcomes"], label+" outcomes")
	value, ok := outcomes[key]
	if !ok {
		g.fail("%s missing outcome %q in %v", label, key, outcomes)
	}
	return g.requireMap(value, label+" outcome "+key)
}

func gameGoalsCase(ctx context.Context, s *lab.Suite) error {
	return gameRunCase(ctx, s, func(g *gameCase) {
		// Dry-run prints exact baseline text without touching Mongo.
		g.runDryRun("goals: completion, fixed deadlines and rolling failures")
		g.requireNoCollections()

		nowTime := time.Now().UTC()
		now := nowTime.UnixMilli()
		channel := "991601"
		badChannel := "991603"
		goodChannel := "991604"

		currentMonth := time.Date(nowTime.Year(), nowTime.Month(), 1, 0, 0, 0, 0, time.UTC)
		prevMonth := time.Date(nowTime.Year(), nowTime.Month()-1, 1, 0, 0, 0, 0, time.UTC)
		oldMonth := time.Date(nowTime.Year(), nowTime.Month()-2, 1, 0, 0, 0, 0, time.UTC)
		currentKey := currentMonth.Format("2006-01")
		prevKey := prevMonth.Format("2006-01")
		oldKey := oldMonth.Format("2006-01")

		startTotal := now - 100000
		startFixed := now - 100000
		fixedEnds := now - 1000
		startRolling := now - 100000
		startCurrent := now - 100000

		goals := bson.A{
			gameGoalsGoal("g-total-ok", "Total ok ñ😀", "follows", "total", 3, startTotal, startTotal, nil),
			gameGoalsGoal("g-total-exclusions", "Total exclusions 😀", "subs", "total", 50, startTotal, startTotal, nil),
			gameGoalsGoal("g-fixed-past", "Fixed past", "follows", "fixed", 5, startFixed, startFixed, bson.M{
				"endsAt": float64(fixedEnds),
			}),
			gameGoalsGoal("g-rolling", "Rolling", "follows", "rolling", 5, startRolling, startRolling, bson.M{
				"windowSeconds": float64(60),
			}),
			gameGoalsGoal("g-current-follows", "Current follows", "follows", "current", 2, startCurrent, startCurrent, nil),
			gameGoalsGoal("g-running", "Interrupted running", "subs", "total", 1, startTotal, startTotal, nil),
			gameGoalsGoal("g-monthly-old", "Monthly catchup", "follows", "monthly", 10, oldMonth.UnixMilli()+2000, oldMonth.UnixMilli()+2000, bson.M{
				"timeZone": "UTC",
				"actions": bson.M{
					"completion": bson.M{"type": "message", "text": "must not deliver suppressed monthly"},
				},
			}),
			gameGoalsGoal("g-monthly-current", "Monthly current", "follows", "monthly", 2, currentMonth.UnixMilli(), currentMonth.UnixMilli(), bson.M{
				"timeZone": "UTC",
			}),
		}
		outcomes := bson.M{
			"g-rolling": bson.M{
				"phase": "completed", "sequence": int32(5), "at": float64(now - 1000), "actionStatus": "none",
			},
			"g-running": bson.M{
				"phase": "completed", "sequence": int32(2), "at": float64(now - 400000), "actionStatus": "running",
			},
			"twitch:gone-old": bson.M{
				"phase": "completed", "sequence": int32(1), "at": float64(now - 31*24*3600*1000), "actionStatus": "none",
			},
		}
		twitchRules := bson.A{
			bson.M{
				"type": "follow",
				"completion": bson.M{
					"type": "message", "text": "must not deliver notseen/historical", "armedAt": float64(now - 24*3600*1000),
				},
			},
			bson.M{
				"type": "new_bit",
				"failure": bson.M{
					"type": "message", "text": "must not deliver plan suppressed", "armedAt": float64(now - 24*3600*1000),
				},
			},
			bson.M{
				"type": "subscription",
				"completion": bson.M{
					"type": "message", "text": "must not deliver armed later", "armedAt": float64(now + 60000),
				},
			},
		}
		g.insertOne("channel_goals", bson.M{
			"_id":      channel,
			"revision": int32(1),
			"goals":    goals,
			"outcomes": outcomes,
			"monthlyCursors": bson.M{
				"g-monthly-old": oldKey,
			},
			"twitchActions": twitchRules,
		})

		g.insertOne("channel_goals", bson.M{
			"_id":            badChannel,
			"revision":       int32(1),
			"goals":          bson.A{gameGoalsGoal("g-bad", "Bad channel", "follows", "total", 1, startTotal, startTotal, nil)},
			"outcomes":       bson.M{},
			"monthlyCursors": bson.M{},
			"twitchActions":  bson.A{},
		})
		g.insertOne("channel_goals", bson.M{
			"_id":            goodChannel,
			"revision":       int32(1),
			"goals":          bson.A{gameGoalsGoal("g-good", "Good channel", "follows", "total", 1, startTotal, startTotal, nil)},
			"outcomes":       bson.M{},
			"monthlyCursors": bson.M{},
			"twitchActions":  bson.A{},
		})

		g.insertUser(channel, "free")
		g.insertUser(badChannel, "free")
		g.insertUser(goodChannel, "free")

		contributions := []any{
			gameGoalsContribution("c-total-1", channel, "g-total-ok", startTotal, 1), // inclusive start
			gameGoalsContribution("c-total-2", channel, "g-total-ok", now-500, 1),
			gameGoalsContribution("c-total-3", channel, "g-total-ok", now-400, 1),
			gameGoalsContribution("c-total-future", channel, "g-total-ok", now+60000, 100), // excluded future
			gameGoalsContribution("c-total-other", "999999", "g-total-ok", now-500, 100),
			gameGoalsContribution("c-excl-1", channel, "g-total-exclusions", now-500, 1),
			gameGoalsContribution("c-excl-2", channel, "g-total-exclusions", now-400, 1),
			gameGoalsContribution("c-excl-3", channel, "g-total-exclusions", now-300, 1),
			gameGoalsContribution("c-excl-future", channel, "g-total-exclusions", now+60000, 100),
			gameGoalsContribution("c-excl-other", "999999", "g-total-exclusions", now-500, 100),
			gameGoalsContribution("c-fixed-before", channel, "g-fixed-past", fixedEnds-1, 1),
			gameGoalsContribution("c-fixed-end", channel, "g-fixed-past", fixedEnds, 100), // exclusive end
			gameGoalsContribution("c-roll-expired", channel, "g-rolling", now-61000, 100),
			gameGoalsContribution("c-roll-recent", channel, "g-rolling", now-1000, 1),
			gameGoalsContribution("c-month-old", channel, "g-monthly-old", oldMonth.UnixMilli()+3*24*3600*1000, 10),
			gameGoalsContribution("c-month-current", channel, "g-monthly-current", currentMonth.UnixMilli(), 2),
			gameGoalsContribution("c-bad", badChannel, "g-bad", now-1000, 1),
			gameGoalsContribution("c-good", goodChannel, "g-good", now-1000, 1),
		}
		g.insertMany("goal_contributions", contributions...)
		// Seed the rolling recovery amount by updating the same receipt in place (no new event).
		contributionCount := g.count("goal_contributions", bson.M{})

		g.insertMany("follow_relationship_ledgers",
			bson.M{"platform": "twitch", "followed_id": channel, "follower_id": "f1", "status": "active"},
			bson.M{"platform": "twitch", "followed_id": channel, "follower_id": "f2", "status": "active"},
			bson.M{"platform": "twitch", "followed_id": channel, "follower_id": "f3", "status": "ended"},
			bson.M{"platform": "twitch", "followed_id": goodChannel, "follower_id": "f4", "status": "active"},
		)
		g.insertMany("stream_subscription_ledgers",
			bson.M{"platform": "twitch", "streamer_id": channel, "user_id": "s1", "status": "active"},
			bson.M{"platform": "twitch", "streamer_id": goodChannel, "user_id": "s2", "status": "active"},
		)

		twitchGoal := func(id, typ, phase string, current, target int64, startedAt string, extra bson.M) bson.M {
			doc := bson.M{
				"id":           id,
				"type":         typ,
				"description":  "Meta Twitch ñandú 😀",
				"current":      float64(current),
				"target":       float64(target),
				"startedAt":    startedAt,
				"phase":        phase,
				"achieved":     nil,
				"endedAt":      nil,
				"eventAt":      nil,
				"seenAt":       nil,
				"missingSince": nil,
				"seenBelow":    false,
				"aboveSeenAt":  nil,
				"reachedAt":    nil,
				"reachedBy":    "",
			}
			for key, value := range extra {
				doc[key] = value
			}
			return doc
		}
		g.insertOne("overlay_interactions", bson.M{
			"_id":      channel + ":twitchgoals",
			"revision": float64(1),
			"state": bson.M{
				"access":    "ok",
				"checkedAt": gameGoalsIso(now - 10*60*1000),
				"receipts":  bson.A{},
				"goals": bson.A{
					twitchGoal("tg-notseen", "follow", "active", 10, 10, gameGoalsIso(now-2*3600*1000), bson.M{
						"eventAt": gameGoalsIso(now - 30*60*1000), "seenAt": gameGoalsIso(now - 30*60*1000),
						"reachedAt": gameGoalsIso(now - 30*60*1000), "reachedBy": "helix", "achieved": true,
					}),
					twitchGoal("tg-hist", "follow", "active", 10, 10, gameGoalsIso(now-10*3600*1000), bson.M{
						"eventAt": gameGoalsIso(now - 7*3600*1000), "seenAt": gameGoalsIso(now - 7*3600*1000),
						"reachedAt": gameGoalsIso(now - 7*3600*1000), "reachedBy": "event", "achieved": true,
					}),
					twitchGoal("tg-plan", "new_bit", "ended", 0, 100, gameGoalsIso(now-3*3600*1000), bson.M{
						"eventAt": gameGoalsIso(now - 3600*1000), "seenAt": gameGoalsIso(now - 3600*1000),
						"endedAt": gameGoalsIso(now - 3600*1000), "achieved": false,
					}),
					twitchGoal("tg-armed", "subscription", "active", 1, 1, gameGoalsIso(now-3600*1000), bson.M{
						"eventAt": gameGoalsIso(now - 60000), "seenAt": gameGoalsIso(now - 60000),
						"reachedAt": gameGoalsIso(now - 60000), "reachedBy": "event", "achieved": true,
					}),
				},
			},
		})

		// Reject writes only for badChannel to prove per-channel failures are logged
		// and the pass continues to the healthy channels.
		g.setValidator("channel_goals", bson.M{"_id": bson.M{"$ne": badChannel}})
		g.clearTelemetry()
		g.runOnce(0)
		metrics := g.collectMetrics()
		g.requireMetric(metrics, "worker", "goals.batch_channels", "ok", 3)

		mainDoc := g.requireDoc("channel_goals", bson.M{"_id": channel})
		outcome := gameGoalsOutcome(g, mainDoc, "g-total-ok", "goals run1")
		if g.requireString(outcome, "phase", "outcome") != "completed" ||
			g.requireNumber(outcome, "sequence", "outcome") != 1 ||
			g.requireString(outcome, "actionStatus", "outcome") != "none" {
			g.fail("g-total-ok outcome=%v", outcome)
		}
		outcome = gameGoalsOutcome(g, mainDoc, "g-fixed-past", "goals run1")
		if g.requireString(outcome, "phase", "outcome") != "failed" ||
			g.requireNumber(outcome, "sequence", "outcome") != 1 ||
			g.requireString(outcome, "actionStatus", "outcome") != "none" {
			g.fail("g-fixed-past outcome=%v", outcome)
		}
		outcome = gameGoalsOutcome(g, mainDoc, "g-rolling", "goals run1")
		if g.requireString(outcome, "phase", "outcome") != "failed" ||
			g.requireNumber(outcome, "sequence", "outcome") != 6 {
			g.fail("g-rolling expiry outcome=%v want failed seq6", outcome)
		}
		outcome = gameGoalsOutcome(g, mainDoc, "g-current-follows", "goals run1")
		if g.requireString(outcome, "phase", "outcome") != "completed" ||
			g.requireString(outcome, "actionStatus", "outcome") != "none" {
			g.fail("g-current-follows outcome=%v", outcome)
		}
		outcome = gameGoalsOutcome(g, mainDoc, "g-running", "goals run1")
		if g.requireString(outcome, "phase", "outcome") != "completed" ||
			g.requireNumber(outcome, "sequence", "outcome") != 2 ||
			g.requireString(outcome, "actionStatus", "outcome") != "running" ||
			g.requireNumber(outcome, "at", "outcome") != float64(now-400000) {
			g.fail("g-running outcome changed=%v", outcome)
		}
		mainOutcomes := g.requireMap(mainDoc["outcomes"], "goals run1 outcomes")
		if _, exists := mainOutcomes["g-total-exclusions"]; exists {
			g.fail("future/other-channel contributions leaked into g-total-exclusions: %v", mainOutcomes["g-total-exclusions"])
		}
		if _, exists := mainOutcomes["twitch:gone-old"]; exists {
			g.fail("stale twitch outcome was not pruned")
		}
		if _, exists := mainOutcomes["twitch:tg-armed"]; exists {
			g.fail("twitch outcome ran before its action was armed: %v", mainOutcomes["twitch:tg-armed"])
		}

		monthlyOld := gameGoalsOutcome(g, mainDoc, "g-monthly-old:"+oldKey, "goals run1")
		if g.requireString(monthlyOld, "phase", "monthly old") != "completed" ||
			g.requireString(monthlyOld, "actionStatus", "monthly old") != "none" ||
			g.requireString(monthlyOld, "actionSuppressed", "monthly old") != "historical_catchup" {
			g.fail("monthly old suppressed catch-up=%v", monthlyOld)
		}
		cursors := g.requireMap(mainDoc["monthlyCursors"], "monthly cursors run1")
		if got := g.requireString(cursors, "g-monthly-old", "monthly cursors"); got != prevKey {
			g.fail("g-monthly-old cursor=%q want %q", got, prevKey)
		}
		monthlyCurrent := gameGoalsOutcome(g, mainDoc, "g-monthly-current:"+currentKey, "goals run1")
		if g.requireString(monthlyCurrent, "phase", "monthly current") != "completed" ||
			g.requireString(monthlyCurrent, "actionStatus", "monthly current") != "none" {
			g.fail("monthly current outcome=%v", monthlyCurrent)
		}

		notSeen := gameGoalsOutcome(g, mainDoc, "twitch:tg-notseen", "goals run1")
		if g.requireString(notSeen, "phase", "twitch notseen") != "completed" ||
			g.requireString(notSeen, "actionStatus", "twitch notseen") != "none" ||
			g.requireString(notSeen, "actionSuppressed", "twitch notseen") != "not_seen" {
			g.fail("twitch notseen outcome=%v", notSeen)
		}
		historical := gameGoalsOutcome(g, mainDoc, "twitch:tg-hist", "goals run1")
		if g.requireString(historical, "phase", "twitch historical") != "completed" ||
			g.requireString(historical, "actionStatus", "twitch historical") != "none" ||
			g.requireString(historical, "actionSuppressed", "twitch historical") != "historical_catchup" {
			g.fail("twitch historical outcome=%v", historical)
		}
		plan := gameGoalsOutcome(g, mainDoc, "twitch:tg-plan", "goals run1")
		if g.requireString(plan, "phase", "twitch plan") != "failed" ||
			g.requireString(plan, "actionStatus", "twitch plan") != "none" ||
			g.requireString(plan, "actionSuppressed", "twitch plan") != "plan" {
			g.fail("twitch plan outcome=%v", plan)
		}

		goodDoc := g.requireDoc("channel_goals", bson.M{"_id": goodChannel})
		outcome = gameGoalsOutcome(g, goodDoc, "g-good", "good channel run1")
		if g.requireString(outcome, "phase", "good outcome") != "completed" {
			g.fail("good channel outcome=%v", outcome)
		}
		badDoc := g.requireDoc("channel_goals", bson.M{"_id": badChannel})
		badOutcomes := g.requireMap(badDoc["outcomes"], "bad channel outcomes run1")
		if len(badOutcomes) != 0 {
			g.fail("failed channel unexpectedly wrote outcomes: %v", badOutcomes)
		}
		if got := g.count("goal_contributions", bson.M{}); got != int64(len(contributions)) || got != contributionCount {
			g.fail("goals worker changed contribution rows: before=%d after=%d want=%d", contributionCount, got, len(contributions))
		}

		// No new event: the same rolling contribution now falls inside the window and
		// recovers from failed to completed; clearing the validator lets the failed
		// channel settle while the healthy one stays idempotent.
		g.updateOne("goal_contributions", bson.M{"_id": "c-roll-recent"}, bson.M{
			"$set": bson.M{"amount": float64(5), "occurredAt": float64(now - 500)},
		})
		g.setValidator("channel_goals", bson.M{})
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "goals.batch_channels", "ok", 3)

		mainDoc = g.requireDoc("channel_goals", bson.M{"_id": channel})
		outcome = gameGoalsOutcome(g, mainDoc, "g-rolling", "goals run2")
		if g.requireString(outcome, "phase", "outcome") != "completed" ||
			g.requireNumber(outcome, "sequence", "outcome") != 7 ||
			g.requireString(outcome, "actionStatus", "outcome") != "none" {
			g.fail("g-rolling recovery outcome=%v want completed seq7", outcome)
		}
		monthlyPrev := gameGoalsOutcome(g, mainDoc, "g-monthly-old:"+prevKey, "goals run2")
		if g.requireString(monthlyPrev, "phase", "monthly prev") != "failed" ||
			g.requireString(monthlyPrev, "actionStatus", "monthly prev") != "none" {
			g.fail("monthly prev failed catch-up=%v", monthlyPrev)
		}
		cursors = g.requireMap(mainDoc["monthlyCursors"], "monthly cursors run2")
		if got := g.requireString(cursors, "g-monthly-old", "monthly cursors"); got != currentKey {
			g.fail("g-monthly-old cursor=%q want %q", got, currentKey)
		}
		mainOutcomes = g.requireMap(mainDoc["outcomes"], "goals run2 outcomes")
		if _, exists := mainOutcomes["g-total-exclusions"]; exists {
			g.fail("g-total-exclusions appeared after recovery: %v", mainOutcomes["g-total-exclusions"])
		}
		if _, exists := mainOutcomes["twitch:tg-armed"]; exists {
			g.fail("tg-armed outcome appeared too early: %v", mainOutcomes["twitch:tg-armed"])
		}

		goodDoc = g.requireDoc("channel_goals", bson.M{"_id": goodChannel})
		outcome = gameGoalsOutcome(g, goodDoc, "g-good", "good channel run2")
		if g.requireString(outcome, "phase", "good outcome") != "completed" ||
			g.requireNumber(outcome, "sequence", "good outcome") != 1 {
			g.fail("good channel was rewritten on replay: %v", outcome)
		}
		badDoc = g.requireDoc("channel_goals", bson.M{"_id": badChannel})
		outcome = gameGoalsOutcome(g, badDoc, "g-bad", "bad channel recovered")
		if g.requireString(outcome, "phase", "bad outcome") != "completed" ||
			g.requireNumber(outcome, "sequence", "bad outcome") != 1 {
			g.fail("bad channel did not settle after recovery: %v", outcome)
		}
	})
}
