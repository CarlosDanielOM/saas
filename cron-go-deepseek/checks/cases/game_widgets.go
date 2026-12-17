package main

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("widgets", gameWidgetsCase)
}

func gameWidgetsDocument(channel string, revision int32, state bson.M, dueAt any) bson.M {
	return bson.M{
		"_id":           channel,
		"revision":      revision,
		"state":         state,
		"tokenHash":     nil,
		"dueAt":         dueAt,
		"receipts":      bson.A{},
		"eventReceipts": bson.A{},
	}
}

func gameWidgetsCase(ctx context.Context, s *lab.Suite) error {
	return gameRunCase(ctx, s, func(g *gameCase) {
		g.runDryRun("widgets: durable draws and Twitch poll AST; indexed deadlines")
		g.requireNoCollections()

		now := time.Now().UnixMilli()
		inside := []string{"killer:perk:Agitation", "killer:perk:K33P03", "killer:perk:K38P01"}
		insideSet := map[string]bool{inside[0]: true, inside[1]: true, inside[2]: true}

		// Mini roulette slice: a persisted perk-result with a wheel:bad draw opens
		// the configured inner wheel; joker/normal config values must survive too.
		miniChannel := "991611"
		miniPack := "DBD: Elige una carta (ñandú 😀)"
		miniState := bson.M{
			"packId":  "dbd-killer-perks",
			"visible": true,
			"phase":   "perk-result",
			"nextAt":  now - 1000,
			"config": bson.M{
				"language":             "es",
				"jokerChance":          int32(100),
				"jokerPointsPerVote":   int32(40),
				"channelPointsVoting":  false,
				"channelPointsPerVote": int32(300),
				"subWheels": bson.A{
					bson.M{
						"id":      "bad",
						"role":    "killer",
						"name":    "Rueda ñ😀",
						"perkIds": bson.A{inside[0], inside[1], inside[2]},
						"copies":  int32(1),
						"weight":  int32(1),
					},
				},
			},
			"wins": bson.M{"killer": int32(0), "survivor": int32(0)},
			"loadouts": bson.M{
				"killer":   bson.M{"perkIds": bson.A{}},
				"survivor": bson.M{"perkIds": bson.A{}},
			},
			"run": bson.M{
				"operation":          "perks",
				"id":                 "run-widget-ñ😀",
				"perkIds":            bson.A{},
				"cards":              bson.A{0, 1, 2, 3, 4},
				"votes":              bson.A{0, 0, 0, 0, 0},
				"channelPointsVotes": bson.A{0, 0, 0, 0, 0},
				"pollTitle":          miniPack,
				"choiceIds":          bson.A{},
				"draw": bson.M{
					"id":        "draw-outer-ñ",
					"kind":      "perk",
					"design":    "wheel",
					"itemId":    "wheel:bad",
					"poolIds":   bson.A{},
					"slot":      int32(0),
					"startedAt": now - 1000,
					"endsAt":    now + 3000,
				},
			},
		}
		g.insertUser(miniChannel, "pro")
		g.insertOne("widget_channels", gameWidgetsDocument(miniChannel, int32(3), miniState, now-1000))

		// Character result completes without any Twitch poll launch.
		charChannel := "991612"
		charTitle := "DBD: Elige una carta (personaje ñ😀)"
		charState := bson.M{
			"packId":  "dbd-killer-characters",
			"visible": true,
			"phase":   "character-result",
			"nextAt":  now - 1000,
			"run": bson.M{
				"operation": "characters",
				"id":        "run-chars-ñ😀",
				"perkIds":   bson.A{},
				"cards":     bson.A{0, 1, 2, 3, 4},
				"votes":     bson.A{0, 0, 0, 0, 0},
				"pollTitle": charTitle,
				"choiceIds": bson.A{},
			},
		}
		g.insertUser(charChannel, "pro")
		g.insertOne("widget_channels", gameWidgetsDocument(charChannel, int32(1), charState, now-1000))

		// Poll reveal completes locally from the persisted reveal state (no provider).
		revealChannel := "991615"
		revealTitle := "DBD: Elige una carta (revelada ñ😀)"
		revealState := bson.M{
			"packId":  "dbd-killer-challenge",
			"visible": true,
			"phase":   "reveal",
			"nextAt":  now - 1000,
			"run": bson.M{
				"operation": "poll",
				"id":        "run-reveal-ñ😀",
				"perkIds":   bson.A{},
				"cards":     bson.A{0, 1, 2, 3, 4},
				"votes":     bson.A{2, 0, 0, 0, 0},
				"sequence":  bson.M{"character": false, "poll": true, "perks": true, "perkCount": int32(4)},
				"pollTitle": revealTitle,
				"choiceIds": bson.A{},
			},
		}
		g.insertUser(revealChannel, "pro")
		g.insertOne("widget_channels", gameWidgetsDocument(revealChannel, int32(2), revealState, now-1000))

		// A non-premium due channel is deferred 60 s without settling or provider calls.
		deferChannel := "991613"
		deferState := bson.M{
			"packId":  "dbd-killer-characters",
			"visible": true,
			"phase":   "character-result",
			"nextAt":  now - 1000,
			"run": bson.M{
				"operation": "characters",
				"id":        "run-defer-ñ",
				"perkIds":   bson.A{},
				"cards":     bson.A{0, 1, 2, 3, 4},
				"votes":     bson.A{0, 0, 0, 0, 0},
				"pollTitle": "DBD: Elige una carta (diferida)",
				"choiceIds": bson.A{},
			},
		}
		g.insertOne("widget_channels", gameWidgetsDocument(deferChannel, int32(5), deferState, now-1000))

		g.clearTelemetry()
		g.runOnce(0)
		metrics := g.collectMetrics()
		g.requireMetric(metrics, "worker", "widgets.batch_channels", "ok", 4)

		miniDoc := g.requireDoc("widget_channels", bson.M{"_id": miniChannel})
		if got := g.requireNumber(miniDoc, "revision", "mini widget"); got != 4 {
			g.fail("mini widget revision=%v want 4", got)
		}
		miniAfter := g.requireMap(miniDoc["state"], "mini state")
		if got := g.requireString(miniAfter, "phase", "mini state"); got != "perk-spin" {
			g.fail("mini phase=%q want perk-spin", got)
		}
		miniRun := g.requireMap(miniAfter["run"], "mini run")
		if got := g.requireString(miniRun, "pollTitle", "mini run"); got != miniPack {
			g.fail("mini pollTitle=%q want %q", got, miniPack)
		}
		miniDraw := g.requireMap(miniRun["draw"], "mini draw")
		if got := g.requireString(miniDraw, "kind", "mini draw"); got != "perk" {
			g.fail("mini draw kind=%q want perk", got)
		}
		if got := g.requireString(miniDraw, "wheelId", "mini draw"); got != "bad" {
			g.fail("mini draw wheelId=%q want bad", got)
		}
		pool := g.requireArray(miniDraw["poolIds"], "mini draw poolIds")
		if len(pool) != len(inside) {
			g.fail("mini draw poolIds=%v want %v", pool, inside)
		}
		for _, raw := range pool {
			id, ok := raw.(string)
			if !ok || !insideSet[id] {
				g.fail("mini draw poolId %#v escaped inner wheel %v", raw, inside)
			}
		}
		if got := g.requireNumber(miniDraw, "endsAt", "mini draw"); got <= float64(now) {
			g.fail("mini draw endsAt=%v want future", got)
		}
		nextAtRaw, ok := miniAfter["nextAt"]
		if !ok || nextAtRaw == nil {
			g.fail("mini nextAt=%#v want numeric", nextAtRaw)
		}
		nextAt := gameNumber(nextAtRaw)
		if nextAt != g.requireNumber(miniDraw, "endsAt", "mini draw") {
			g.fail("mini nextAt=%v want endsAt=%v", nextAt, miniDraw["endsAt"])
		}
		minConfig := g.requireMap(miniAfter["config"], "mini config")
		if got := g.requireNumber(minConfig, "jokerChance", "mini config"); got != 100 {
			g.fail("mini jokerChance=%v want 100", got)
		}
		if got := g.requireNumber(minConfig, "jokerPointsPerVote", "mini config"); got != 40 {
			g.fail("mini jokerPointsPerVote=%v want 40", got)
		}
		if got := g.requireNumber(minConfig, "channelPointsPerVote", "mini config"); got != 300 {
			g.fail("mini channelPointsPerVote=%v want 300", got)
		}
		if got := g.requireString(minConfig, "language", "mini config"); got != "es" {
			g.fail("mini language=%q want es", got)
		}
		wheels := g.requireArray(minConfig["subWheels"], "mini config subWheels")
		if len(wheels) != 1 {
			g.fail("mini subWheels=%v want 1", wheels)
		}
		wheel := g.requireMap(wheels[0], "mini subwheel")
		if got := g.requireString(wheel, "name", "mini subwheel"); got != "Rueda ñ😀" {
			g.fail("mini subwheel name=%q", got)
		}

		charDoc := g.requireDoc("widget_channels", bson.M{"_id": charChannel})
		if got := g.requireNumber(charDoc, "revision", "character widget"); got != 2 {
			g.fail("character widget revision=%v want 2", got)
		}
		charAfter := g.requireMap(charDoc["state"], "character state")
		if got := g.requireString(charAfter, "phase", "character state"); got != "complete" {
			g.fail("character phase=%q want complete", got)
		}
		if value, exists := charAfter["nextAt"]; !exists || value != nil {
			g.fail("character nextAt=%#v want null", value)
		}
		charRun := g.requireMap(charAfter["run"], "character run")
		if got := g.requireString(charRun, "pollTitle", "character run"); got != charTitle {
			g.fail("character pollTitle=%q want %q", got, charTitle)
		}
		if value, exists := charDoc["dueAt"]; !exists || value != nil {
			g.fail("character dueAt=%#v want null", value)
		}

		revealDoc := g.requireDoc("widget_channels", bson.M{"_id": revealChannel})
		if got := g.requireNumber(revealDoc, "revision", "reveal widget"); got != 3 {
			g.fail("reveal widget revision=%v want 3", got)
		}
		revealAfter := g.requireMap(revealDoc["state"], "reveal state")
		if got := g.requireString(revealAfter, "phase", "reveal state"); got != "complete" {
			g.fail("reveal phase=%q want complete", got)
		}
		revealRun := g.requireMap(revealAfter["run"], "reveal run")
		if got := g.requireString(revealRun, "pollTitle", "reveal run"); got != revealTitle {
			g.fail("reveal pollTitle=%q want %q", got, revealTitle)
		}

		deferDoc := g.requireDoc("widget_channels", bson.M{"_id": deferChannel})
		if got := g.requireNumber(deferDoc, "revision", "deferred widget"); got != 5 {
			g.fail("deferred widget revision=%v want unchanged 5", got)
		}
		deferDue := g.requireNumber(deferDoc, "dueAt", "deferred widget")
		if deferDue < float64(now+30000) || deferDue > float64(now+90000) {
			g.fail("deferred dueAt=%v want ~now+60000", deferDue)
		}
		deferAfter := g.requireMap(deferDoc["state"], "deferred state")
		if got := g.requireString(deferAfter, "phase", "deferred state"); got != "character-result" {
			g.fail("deferred phase=%q want character-result", got)
		}
		deferRun := g.requireMap(deferAfter["run"], "deferred run")
		if got := g.requireString(deferRun, "id", "deferred run"); got != "run-defer-ñ" {
			g.fail("deferred run id=%q", got)
		}

		// One idle pass changes nothing; the mini draw is future-due and defer is future-due.
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "widgets.batch_channels", "idle", 0)
		if got := g.requireNumber(g.requireDoc("widget_channels", bson.M{"_id": miniChannel}), "revision", "idle mini"); got != 4 {
			g.fail("idle pass changed mini revision to %v", got)
		}
		if got := g.requireNumber(g.requireDoc("widget_channels", bson.M{"_id": charChannel}), "revision", "idle chars"); got != 2 {
			g.fail("idle pass changed chars revision to %v", got)
		}

		// Failing pass target, seeded now and settled after the write validator clears.
		failChannel := "991614"
		failState := bson.M{
			"packId":  "dbd-killer-characters",
			"visible": true,
			"phase":   "character-result",
			"nextAt":  now - 1000,
			"run": bson.M{
				"operation": "characters",
				"id":        "run-fail-ñ😀",
				"perkIds":   bson.A{},
				"cards":     bson.A{0, 1, 2, 3, 4},
				"votes":     bson.A{0, 0, 0, 0, 0},
				"pollTitle": "DBD: Elige una carta (fallo)",
				"choiceIds": bson.A{},
			},
		}
		g.insertUser(failChannel, "pro")
		g.insertOne("widget_channels", gameWidgetsDocument(failChannel, int32(0), failState, now-1000))

		// Block writes: the due failure channel makes the pass exit 1 and keeps its state.
		g.setValidator("widget_channels", bson.M{"_id": bson.M{"$exists": false}})
		g.runOnce(1)
		failedDoc := g.requireDoc("widget_channels", bson.M{"_id": failChannel})
		if got := g.requireNumber(failedDoc, "revision", "failed widget"); got != 0 {
			g.fail("failed widget revision=%v want 0", got)
		}
		if value, exists := failedDoc["dueAt"]; !exists || value == nil {
			g.fail("failed widget dueAt=%#v want still due", value)
		}
		failedState := g.requireMap(failedDoc["state"], "failed widget state")
		if got := g.requireString(failedState, "phase", "failed widget state"); got != "character-result" {
			g.fail("failed widget phase=%q want character-result", got)
		}

		g.setValidator("widget_channels", bson.M{})
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "widgets.batch_channels", "ok", 1)
		recoveredDoc := g.requireDoc("widget_channels", bson.M{"_id": failChannel})
		if got := g.requireNumber(recoveredDoc, "revision", "recovered widget"); got != 1 {
			g.fail("recovered widget revision=%v want 1", got)
		}
		recoveredState := g.requireMap(recoveredDoc["state"], "recovered widget state")
		if got := g.requireString(recoveredState, "phase", "recovered widget state"); got != "complete" {
			g.fail("recovered widget phase=%q want complete", got)
		}
		if value, exists := recoveredDoc["dueAt"]; !exists || value != nil {
			g.fail("recovered widget dueAt=%#v want null", value)
		}

		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "widgets.batch_channels", "idle", 0)
		if got := g.requireNumber(g.requireDoc("widget_channels", bson.M{"_id": failChannel}), "revision", "replay widget"); got != 1 {
			g.fail("widget replay changed revision to %v", got)
		}
	})
}
