package main

import (
	"context"
	"encoding/json"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("roulette-actions", gameRouletteActionsCase)
}

func gameRouletteSeedOwner(g *gameCase, channel, name string) {
	if err := g.s.Redis.HSet(g.ctx, "accounts:twitch:"+channel+":data", map[string]any{
		"id":        channel,
		"name":      name,
		"plan_tier": "pro",
	}).Err(); err != nil {
		g.fail("seed twitch account %s: %v", channel, err)
	}
}

func gameRouletteEmptyState() bson.M {
	return bson.M{
		"roulettes": bson.A{},
		"activeId":  nil,
		"visible":   false,
		"draw":      nil,
		"history":   bson.A{},
		"hideAt":    nil,
	}
}

func gameRouletteActionChannelDoc(id string, revision int32, state bson.M, actions bson.A, actionDueAt any) bson.M {
	return bson.M{
		"_id":         id,
		"revision":    revision,
		"state":       state,
		"tokenHash":   nil,
		"dueAt":       nil,
		"receipts":    bson.A{},
		"actions":     actions,
		"actionDueAt": actionDueAt,
	}
}

func gameRouletteStringVariable(g *gameCase, channel, name string) (string, bool) {
	doc, found := g.find("astvariables", bson.M{
		"channelID": channel,
		"scopeType": "global",
		"scopeName": "global",
		"userId":    "",
	})
	if !found {
		return "", false
	}
	variables := g.requireMap(doc["variables"], "astvariables variables")
	value, ok := variables[name]
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	if !ok {
		g.fail("astvariable %s.%s is not a string: %#v", channel, name, value)
	}
	return text, true
}

func gameRouletteTrace(g *gameCase, channel string) []string {
	text, found := gameRouletteStringVariable(g, channel, "trace")
	if !found {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		g.fail("decode trace variable %q: %v", text, err)
	}
	return out
}

func gameRouletteActionsCase(ctx context.Context, s *lab.Suite) error {
	return gameRunCase(ctx, s, func(g *gameCase) {
		g.runDryRun("roulette-actions: durable, single-claim winner AST execution")
		g.requireNoCollections()

		now := time.Now().UnixMilli()
		channelA := "992001"
		channelB := "992002"
		futureDue := now + 60000
		gameRouletteSeedOwner(g, channelA, "Owner A ñ😀")
		gameRouletteSeedOwner(g, channelB, "Owner ñ😀")

		sourceA := `%(*captured "${%(roulette_id)}|${%(roulette_draw_id)}|${%(roulette_item_id)}|${%(roulette_item)}|${$(user)}")`
		actionsA := bson.A{
			bson.M{
				"drawId":     "draw-a-ñ😀",
				"rouletteId": "roulette-a-ñ😀",
				"itemId":     "item-a-ñ😀",
				"label":      "Premio ñandú 😀",
				"source":     sourceA,
				"dueAt":      float64(now - 1000),
				"status":     "pending",
				"actor": bson.M{
					"userId":          "u-ñ😀",
					"userLogin":       "login-ñ",
					"userDisplayName": "Nombre 😀",
					"argument":        "arg 😀",
				},
			},
			bson.M{
				"drawId":     "draw-future-😀",
				"rouletteId": "roulette-a-ñ😀",
				"itemId":     "item-future",
				"label":      "Futuro",
				"source":     "future",
				"dueAt":      float64(futureDue),
				"status":     "pending",
			},
		}
		g.insertOne("roulette_channels", gameRouletteActionChannelDoc(channelA, int32(4), gameRouletteEmptyState(), actionsA, float64(now-1000)))

		stateB := bson.M{
			"roulettes": bson.A{
				bson.M{
					"id":              "roulette-b-ñ😀",
					"alias":           "ruleta-b",
					"name":            "Ruleta ñ😀",
					"design":          "wheel",
					"cardSize":        "large",
					"colors":          bson.A{"#cbbaff"},
					"durationSeconds": int32(4),
					"settings": bson.M{
						"insertion":         "append",
						"duplicate":         "separate",
						"shuffleBeforeDraw": false,
						"showOnStart":       true,
						"hideAfterSeconds":  nil,
						"winnerAction":      "remove-item",
					},
					"items": bson.A{
						bson.M{
							"id":         "item-ñ😀",
							"label":      "Premio ñandú 😀",
							"multiplier": int32(1),
							"weight":     int32(1),
							"copies":     bson.A{"copy-1"},
							"action":     "",
						},
					},
					"order": bson.A{"copy-1"},
				},
			},
			"activeId": "roulette-b-ñ😀",
			"visible":  true,
			"draw": bson.M{
				"id":          "draw-b-ñ😀",
				"rouletteId":  "roulette-b-ñ😀",
				"startedAt":   now - 6000,
				"endsAt":      now - 1000,
				"completedAt": nil,
				"winner": bson.M{
					"key": "copy-1", "itemId": "item-ñ😀", "label": "Premio ñandú 😀",
					"weight": int32(1), "copy": int32(1), "multiplier": int32(1),
				},
				"slots":            bson.A{bson.M{"key": "copy-1"}},
				"design":           "wheel",
				"cardSize":         "large",
				"colors":           bson.A{"#cbbaff"},
				"winnerAction":     "remove-item",
				"hideAfterSeconds": nil,
			},
			"history": bson.A{},
			"hideAt":  nil,
		}
		sourceB := `%(*removed "${%(roulette_draw_id)}|${%(roulette_item_id)}|${%(roulette_item)}|${$(user)}")`
		actionsB := bson.A{
			bson.M{
				"drawId":     "draw-b-ñ😀",
				"rouletteId": "roulette-b-ñ😀",
				"itemId":     "item-ñ😀",
				"label":      "Premio ñandú 😀",
				"source":     sourceB,
				"dueAt":      float64(now - 1000),
				"status":     "pending",
			},
		}
		g.insertOne("roulette_channels", gameRouletteActionChannelDoc(channelB, int32(2), stateB, actionsB, float64(now-1000)))

		g.clearTelemetry()
		g.runOnce(0)
		metrics := g.collectMetrics()
		g.requireMetric(metrics, "worker", "roulette-actions.batch_channels", "ok", 2)

		docA := g.requireDoc("roulette_channels", bson.M{"_id": channelA})
		if got := g.requireNumber(docA, "revision", "action channel A"); got != 6 {
			g.fail("channel A revision=%v want 6 (claim+finish)", got)
		}
		if got := g.requireNumber(docA, "actionDueAt", "action channel A"); int64(got) != futureDue {
			g.fail("channel A actionDueAt=%v want %d", got, futureDue)
		}
		actionsAfterA := g.requireArray(docA["actions"], "channel A actions")
		if len(actionsAfterA) != 2 {
			g.fail("channel A actions=%v want 2", actionsAfterA)
		}
		doneA := g.requireMap(actionsAfterA[0], "channel A done action")
		if got := g.requireString(doneA, "status", "channel A done action"); got != "done" {
			g.fail("channel A status=%q want done", got)
		}
		if got := g.requireString(doneA, "source", "channel A done action"); got != sourceA {
			g.fail("channel A source changed: %q", got)
		}
		if got := g.requireString(doneA, "label", "channel A done action"); got != "Premio ñandú 😀" {
			g.fail("channel A label=%q", got)
		}
		actorA := g.requireMap(doneA["actor"], "channel A actor")
		if g.requireString(actorA, "userDisplayName", "channel A actor") != "Nombre 😀" ||
			g.requireString(actorA, "argument", "channel A actor") != "arg 😀" {
			g.fail("channel A actor changed: %v", actorA)
		}
		startedA := g.requireNumber(doneA, "startedAt", "channel A done action")
		finishedA := g.requireNumber(doneA, "finishedAt", "channel A done action")
		if startedA <= 0 || finishedA < startedA {
			g.fail("channel A timestamps started=%v finished=%v", startedA, finishedA)
		}
		futureA := g.requireMap(actionsAfterA[1], "channel A future action")
		if got := g.requireString(futureA, "status", "channel A future action"); got != "pending" {
			g.fail("channel A future action status=%q want pending", got)
		}
		if got := g.requireString(futureA, "source", "channel A future action"); got != "future" {
			g.fail("channel A future action source=%q", got)
		}
		captured, found := gameRouletteStringVariable(g, channelA, "captured")
		wantCaptured := "roulette-a-ñ😀|draw-a-ñ😀|item-a-ñ😀|Premio ñandú 😀|Nombre 😀"
		if !found || captured != wantCaptured {
			g.fail("channel A captured=%q found=%v want %q", captured, found, wantCaptured)
		}
		if _, hasTrace := gameRouletteStringVariable(g, channelA, "trace"); hasTrace {
			g.fail("channel A unexpectedly has trace variable")
		}

		docB := g.requireDoc("roulette_channels", bson.M{"_id": channelB})
		if got := g.requireNumber(docB, "revision", "action channel B"); got != 5 {
			g.fail("channel B revision=%v want 5 (settle+claim+finish)", got)
		}
		if value, exists := docB["dueAt"]; !exists || value != nil {
			g.fail("channel B dueAt=%#v want null", value)
		}
		stateAfterB := g.requireMap(docB["state"], "channel B state")
		roulettesB := g.requireArray(stateAfterB["roulettes"], "channel B roulettes")
		if len(roulettesB) != 1 {
			g.fail("channel B roulettes=%v want 1", roulettesB)
		}
		rouletteB := g.requireMap(roulettesB[0], "channel B roulette")
		if items := g.requireArray(rouletteB["items"], "channel B items"); len(items) != 0 {
			g.fail("channel B remove-item left items=%v", items)
		}
		if order := g.requireArray(rouletteB["order"], "channel B order"); len(order) != 0 {
			g.fail("channel B remove-item left order=%v", order)
		}
		drawAfterB := g.requireMap(stateAfterB["draw"], "channel B draw")
		if got := g.requireNumber(drawAfterB, "completedAt", "channel B draw"); int64(got) != now-1000 {
			g.fail("channel B draw completedAt=%v want %d", got, now-1000)
		}
		historyB := g.requireArray(stateAfterB["history"], "channel B history")
		if len(historyB) != 1 {
			g.fail("channel B history=%v want 1", historyB)
		}
		historyEntry := g.requireMap(historyB[0], "channel B history entry")
		if got := g.requireString(historyEntry, "id", "channel B history entry"); got != "draw-b-ñ😀" {
			g.fail("channel B history id=%q", got)
		}
		historyWinner := g.requireMap(historyEntry["winner"], "channel B history winner")
		if got := g.requireString(historyWinner, "label", "channel B history winner"); got != "Premio ñandú 😀" {
			g.fail("channel B history winner label=%q", got)
		}
		if _, hasSlots := historyEntry["slots"]; hasSlots {
			g.fail("channel B history entry kept slots")
		}
		actionsAfterB := g.requireArray(docB["actions"], "channel B actions")
		if len(actionsAfterB) != 1 {
			g.fail("channel B remove-item lost action record: %v", actionsAfterB)
		}
		doneB := g.requireMap(actionsAfterB[0], "channel B action")
		if got := g.requireString(doneB, "status", "channel B action"); got != "done" {
			g.fail("channel B action status=%q want done", got)
		}
		if got := g.requireString(doneB, "drawId", "channel B action"); got != "draw-b-ñ😀" {
			g.fail("channel B action drawId=%q", got)
		}
		removed, found := gameRouletteStringVariable(g, channelB, "removed")
		wantRemoved := "draw-b-ñ😀|item-ñ😀|Premio ñandú 😀|Owner ñ😀"
		if !found || removed != wantRemoved {
			g.fail("channel B removed=%q found=%v want %q", removed, found, wantRemoved)
		}

		// Replay is inert: no second claim, no second effect, no duplicate variable writes.
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "roulette-actions.batch_channels", "idle", 0)
		if got := g.requireNumber(g.requireDoc("roulette_channels", bson.M{"_id": channelA}), "revision", "replay A"); got != 6 {
			g.fail("replay changed channel A revision to %v", got)
		}
		if got, _ := gameRouletteStringVariable(g, channelA, "captured"); got != wantCaptured {
			g.fail("replay changed captured to %q", got)
		}
		if got := g.requireNumber(g.requireDoc("roulette_channels", bson.M{"_id": channelB}), "revision", "replay B"); got != 5 {
			g.fail("replay changed channel B revision to %v", got)
		}
		if got, _ := gameRouletteStringVariable(g, channelB, "removed"); got != wantRemoved {
			g.fail("replay changed removed to %q", got)
		}

		// Failure after claim: FinishAction write fails, the pass exits 1, the action
		// remains running with its one effect, and a retry never appends it again.
		g.dropCollection("roulette_channels")
		g.dropCollection("astvariables")
		channelC := "992003"
		gameRouletteSeedOwner(g, channelC, "Owner C")
		sourceTrace := `%(*trace[] %(roulette_draw_id))`
		actionsC := bson.A{
			bson.M{
				"drawId":     "draw-fail-ñ😀",
				"rouletteId": "roulette-c",
				"itemId":     "item-c",
				"label":      "Falla",
				"source":     sourceTrace,
				"dueAt":      float64(now - 1000),
				"status":     "pending",
			},
		}
		g.insertOne("roulette_channels", gameRouletteActionChannelDoc(channelC, int32(0), gameRouletteEmptyState(), actionsC, float64(now-1000)))
		g.setValidator("roulette_channels", bson.M{"revision": bson.M{"$lte": 1}})
		g.runOnce(1)
		docC := g.requireDoc("roulette_channels", bson.M{"_id": channelC})
		if got := g.requireNumber(docC, "revision", "failed finish C"); got != 1 {
			g.fail("failed finish C revision=%v want 1", got)
		}
		actionsCAfter := g.requireArray(docC["actions"], "channel C actions")
		actionC := g.requireMap(actionsCAfter[0], "channel C action")
		if got := g.requireString(actionC, "status", "channel C action"); got != "running" {
			g.fail("failed finish C status=%q want running", got)
		}
		if finished, has := actionC["finishedAt"]; has && finished != nil {
			g.fail("failed finish C recorded finishedAt=%#v", finished)
		}
		traceC := gameRouletteTrace(g, channelC)
		if len(traceC) != 1 || traceC[0] != "draw-fail-ñ😀" {
			g.fail("channel C trace after one side effect=%v", traceC)
		}
		g.setValidator("roulette_channels", bson.M{})
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "roulette-actions.batch_channels", "idle", 0)
		docCAfterRetry := g.requireDoc("roulette_channels", bson.M{"_id": channelC})
		if got := g.requireNumber(docCAfterRetry, "revision", "channel C retry"); got != 1 {
			g.fail("channel C retry revision=%v want 1", got)
		}
		actionCRetry := g.requireMap(g.requireArray(docCAfterRetry["actions"], "channel C retry actions")[0], "channel C retry action")
		if got := g.requireString(actionCRetry, "status", "channel C retry action"); got != "running" {
			g.fail("channel C retry status=%q want running (never auto-retried)", got)
		}
		traceCRetry := gameRouletteTrace(g, channelC)
		if len(traceCRetry) != 1 || traceCRetry[0] != "draw-fail-ñ😀" {
			g.fail("channel C retry replayed effect: %v", traceCRetry)
		}

		// Failure before claim leaves the action pending with no variable effect;
		// clearing storage lets a fresh worker claim and finish it once.
		g.dropCollection("roulette_channels")
		g.dropCollection("astvariables")
		channelD := "992004"
		gameRouletteSeedOwner(g, channelD, "Owner D")
		actionsD := bson.A{
			bson.M{
				"drawId":     "draw-recover-ñ😀",
				"rouletteId": "roulette-d",
				"itemId":     "item-d",
				"label":      "Recupera",
				"source":     sourceTrace,
				"dueAt":      float64(now - 1000),
				"status":     "pending",
			},
		}
		g.insertOne("roulette_channels", gameRouletteActionChannelDoc(channelD, int32(0), gameRouletteEmptyState(), actionsD, float64(now-1000)))
		g.setValidator("roulette_channels", bson.M{"_id": bson.M{"$exists": false}})
		g.runOnce(1)
		docD := g.requireDoc("roulette_channels", bson.M{"_id": channelD})
		if got := g.requireNumber(docD, "revision", "failed claim D"); got != 0 {
			g.fail("failed claim D revision=%v want 0", got)
		}
		actionD := g.requireMap(g.requireArray(docD["actions"], "channel D actions")[0], "channel D action")
		if got := g.requireString(actionD, "status", "channel D action"); got != "pending" {
			g.fail("failed claim D status=%q want pending", got)
		}
		if started, has := actionD["startedAt"]; has && started != nil {
			g.fail("failed claim D recorded startedAt=%#v", started)
		}
		if got := g.count("astvariables", bson.M{"channelID": channelD}); got != 0 {
			g.fail("failed claim D wrote %d astvariables docs", got)
		}
		g.setValidator("roulette_channels", bson.M{})
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "roulette-actions.batch_channels", "ok", 1)
		recoveredD := g.requireDoc("roulette_channels", bson.M{"_id": channelD})
		if got := g.requireNumber(recoveredD, "revision", "recovered D"); got != 2 {
			g.fail("recovered D revision=%v want 2", got)
		}
		actionDRecovered := g.requireMap(g.requireArray(recoveredD["actions"], "recovered D actions")[0], "recovered D action")
		if got := g.requireString(actionDRecovered, "status", "recovered D action"); got != "done" {
			g.fail("recovered D status=%q want done", got)
		}
		traceD := gameRouletteTrace(g, channelD)
		if len(traceD) != 1 || traceD[0] != "draw-recover-ñ😀" {
			g.fail("recovered D trace=%v", traceD)
		}
		g.runOnce(0)
		if got := gameRouletteTrace(g, channelD); len(got) != 1 || got[0] != "draw-recover-ñ😀" {
			g.fail("D replay changed trace: %v", got)
		}
		if got := g.requireNumber(g.requireDoc("roulette_channels", bson.M{"_id": channelD}), "revision", "D replay"); got != 2 {
			g.fail("D replay revision=%v want 2", got)
		}

		// Conflicting actionDueAt index makes startup exit 1 before any effect.
		g.dropCollection("roulette_channels")
		_, err := g.s.DB.Collection("roulette_channels").Indexes().CreateOne(g.ctx, mongo.IndexModel{
			Keys:    bson.D{{Key: "_id", Value: 1}},
			Options: options.Index().SetName("actionDueAt_1"),
		})
		if err != nil {
			g.fail("seed conflicting actionDueAt index: %v", err)
		}
		g.runOnce(1)
		if got := g.count("roulette_channels", bson.M{}); got != 0 {
			g.fail("startup failure created %d roulette docs", got)
		}
	})
}
