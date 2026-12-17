package main

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("roulette-completion", gameRouletteCompletionCase)
}

func gameRouletteDueState(now int64) bson.M {
	return bson.M{
		"roulettes": bson.A{},
		"activeId":  nil,
		"visible":   true,
		"draw":      nil,
		"history":   bson.A{},
		"hideAt":    float64(now),
	}
}

func gameRouletteChannelDoc(id string, revision int32, state bson.M, dueAt any) bson.M {
	return bson.M{
		"_id":         id,
		"revision":    revision,
		"state":       state,
		"tokenHash":   nil,
		"dueAt":       dueAt,
		"receipts":    bson.A{},
		"actions":     bson.A{},
		"actionDueAt": nil,
	}
}

func gameRouletteCompletionCase(ctx context.Context, s *lab.Suite) error {
	return gameRunCase(ctx, s, func(g *gameCase) {
		g.runDryRun("roulette-completion: durable Mongo deadlines, no external providers")
		g.requireNoCollections()

		now := time.Now().UnixMilli()
		docs := make([]any, 0, 207)
		dueIDs := make([]string, 0, 205)
		for i := 0; i < 205; i++ {
			id := fmt.Sprintf("game-roulette-%03d", i)
			dueIDs = append(dueIDs, id)
			docs = append(docs, gameRouletteChannelDoc(id, int32(0), gameRouletteDueState(now-1000), now-1000))
		}
		futureID := "game-roulette-future"
		futureDue := now + 60000
		futureState := bson.M{
			"roulettes": bson.A{},
			"activeId":  nil,
			"visible":   true,
			"draw":      nil,
			"history":   bson.A{},
			"hideAt":    float64(futureDue),
		}
		docs = append(docs, gameRouletteChannelDoc(futureID, int32(0), futureState, futureDue))
		staleID := "game-roulette-stale"
		staleState := bson.M{
			"roulettes": bson.A{},
			"activeId":  nil,
			"visible":   true,
			"draw":      nil,
			"history":   bson.A{},
			"hideAt":    nil,
		}
		docs = append(docs, gameRouletteChannelDoc(staleID, int32(0), staleState, now-1000))
		g.insertMany("roulette_channels", docs...)

		expectedChanged := []float64{100, 100, 5}
		var elapsed time.Duration
		for pass := 0; pass < 3; pass++ {
			g.clearTelemetry()
			res := g.runOnce(0)
			elapsed += res.Duration
			metrics := g.collectMetrics()
			g.requireMetric(metrics, "worker", "roulette_completion.batch_channels", "ok", expectedChanged[pass])
		}
		if elapsed >= 3*time.Second {
			g.fail("205 due channels took %s across 3 passes, want bounded drain", elapsed)
		}
		for _, id := range dueIDs {
			doc := g.requireDoc("roulette_channels", bson.M{"_id": id})
			if got := g.requireNumber(doc, "revision", "settled channel "+id); got != 1 {
				g.fail("%s revision=%v want 1", id, got)
			}
			if value, exists := doc["dueAt"]; !exists || value != nil {
				g.fail("%s dueAt=%#v want null", id, value)
			}
			state := g.requireMap(doc["state"], "settled state "+id)
			if g.requireBool(state, "visible", "settled state "+id) {
				g.fail("%s visible=true want false", id)
			}
			if value, exists := state["hideAt"]; !exists || value != nil {
				g.fail("%s hideAt=%#v want null", id, value)
			}
		}
		futureDoc := g.requireDoc("roulette_channels", bson.M{"_id": futureID})
		if got := g.requireNumber(futureDoc, "revision", "future channel"); got != 0 {
			g.fail("future channel revision=%v want 0", got)
		}
		if got := g.requireNumber(futureDoc, "dueAt", "future channel"); int64(got) != futureDue {
			g.fail("future channel dueAt=%v want %d", got, futureDue)
		}
		futureAfter := g.requireMap(futureDoc["state"], "future state")
		if !g.requireBool(futureAfter, "visible", "future state") ||
			int64(g.requireNumber(futureAfter, "hideAt", "future state")) != futureDue {
			g.fail("future state changed: %v", futureAfter)
		}
		staleDoc := g.requireDoc("roulette_channels", bson.M{"_id": staleID})
		if got := g.requireNumber(staleDoc, "revision", "stale channel"); got != 0 {
			g.fail("stale channel revision=%v want 0", got)
		}
		if got := g.requireNumber(staleDoc, "dueAt", "stale channel"); int64(got) != now-1000 {
			g.fail("stale channel dueAt=%v want unchanged %d", got, now-1000)
		}
		staleAfter := g.requireMap(staleDoc["state"], "stale state")
		if !g.requireBool(staleAfter, "visible", "stale state") {
			g.fail("stale state visible changed")
		}

		// A pass containing only an unsettleable stale deadline succeeds with zero changes.
		g.dropCollection("roulette_channels")
		g.insertOne("roulette_channels", gameRouletteChannelDoc(staleID, int32(0), staleState, now-1000))
		g.clearTelemetry()
		g.runOnce(0)
		metrics := g.collectMetrics()
		g.requireMetric(metrics, "worker", "roulette_completion.batch_channels", "idle", 0)
		staleOnly := g.requireDoc("roulette_channels", bson.M{"_id": staleID})
		if got := g.requireNumber(staleOnly, "revision", "stale-only channel"); got != 0 {
			g.fail("stale-only channel revision=%v want 0", got)
		}
		if got := g.requireNumber(staleOnly, "dueAt", "stale-only channel"); int64(got) != now-1000 {
			g.fail("stale-only channel dueAt=%v want unchanged", got)
		}

		// Storage failure exits 1 leaving the due state untouched; a fresh process
		// settles it once the failure clears, and the next pass is inert.
		g.dropCollection("roulette_channels")
		failID := "game-roulette-fail"
		failState := gameRouletteDueState(now - 500)
		failState["history"] = bson.A{bson.M{"id": "old-draw-ñ😀"}}
		g.insertOne("roulette_channels", gameRouletteChannelDoc(failID, int32(0), failState, now-500))
		g.setValidator("roulette_channels", bson.M{"_id": bson.M{"$exists": false}})
		g.runOnce(1)
		failed := g.requireDoc("roulette_channels", bson.M{"_id": failID})
		if got := g.requireNumber(failed, "revision", "failed completion"); got != 0 {
			g.fail("failed completion revision=%v want 0", got)
		}
		if value, exists := failed["dueAt"]; !exists || value == nil {
			g.fail("failed completion dueAt=%#v want still due", value)
		}
		failedAfter := g.requireMap(failed["state"], "failed completion state")
		if !g.requireBool(failedAfter, "visible", "failed completion state") ||
			int64(g.requireNumber(failedAfter, "hideAt", "failed completion state")) != now-500 {
			g.fail("failed completion state changed: %v", failedAfter)
		}
		history := g.requireArray(failedAfter["history"], "failed history")
		if len(history) != 1 {
			g.fail("failed completion history=%v", history)
		}
		if item := g.requireMap(history[0], "failed history item"); g.requireString(item, "id", "failed history item") != "old-draw-ñ😀" {
			g.fail("failed completion corrupted history utf8")
		}

		g.setValidator("roulette_channels", bson.M{})
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "roulette_completion.batch_channels", "ok", 1)
		recovered := g.requireDoc("roulette_channels", bson.M{"_id": failID})
		if got := g.requireNumber(recovered, "revision", "recovered completion"); got != 1 {
			g.fail("recovered completion revision=%v want 1", got)
		}
		recoveredAfter := g.requireMap(recovered["state"], "recovered completion state")
		if g.requireBool(recoveredAfter, "visible", "recovered completion state") {
			g.fail("recovered completion visible=true")
		}
		if value, exists := recoveredAfter["hideAt"]; !exists || value != nil {
			g.fail("recovered completion hideAt=%#v want null", value)
		}
		if value, exists := recovered["dueAt"]; !exists || value != nil {
			g.fail("recovered completion dueAt=%#v want null", value)
		}
		g.clearTelemetry()
		g.runOnce(0)
		metrics = g.collectMetrics()
		g.requireMetric(metrics, "worker", "roulette_completion.batch_channels", "idle", 0)
		if got := g.requireNumber(g.requireDoc("roulette_channels", bson.M{"_id": failID}), "revision", "replayed completion"); got != 1 {
			g.fail("replayed completion revision=%v want 1", got)
		}

		// Conflicting dueAt index makes startup fail with exit 1 before any writes.
		g.dropCollection("roulette_channels")
		_, err := g.s.DB.Collection("roulette_channels").Indexes().CreateOne(g.ctx, mongo.IndexModel{
			Keys:    bson.D{{Key: "_id", Value: 1}},
			Options: options.Index().SetName("dueAt_1"),
		})
		if err != nil {
			g.fail("seed conflicting index: %v", err)
		}
		g.runOnce(1)
	})
}
