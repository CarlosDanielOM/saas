package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("duel", gameDuelCase)
}

func gameDuelNextWidget(g *gameCase, messages <-chan *redis.Message, timeout time.Duration) (bson.M, bool) {
	select {
	case message, ok := <-messages:
		if !ok || message == nil {
			return nil, false
		}
		var event bson.M
		if err := json.Unmarshal([]byte(message.Payload), &event); err != nil {
			g.fail("decode widget-feed payload %q: %v", message.Payload, err)
		}
		return event, true
	case <-time.After(timeout):
		return nil, false
	}
}

func gameDuelRequireNoWidget(g *gameCase, messages <-chan *redis.Message, label string) {
	if event, found := gameDuelNextWidget(g, messages, 250*time.Millisecond); found {
		g.fail("%s produced unexpected widget event: %v", label, event)
	}
}

func gameDuelAssertEnded(g *gameCase, event bson.M, channel, runID, challenger, opponent, winner, loser string, endsAt int64) {
	if got := g.requireString(event, "channel", "widget event"); got != channel {
		g.fail("widget channel=%q want %q", got, channel)
	}
	if got := g.requireString(event, "type", "widget event"); got != "duel" {
		g.fail("widget type=%q want duel", got)
	}
	if g.requireNumber(event, "timestamp", "widget event") <= 0 {
		g.fail("widget timestamp not positive: %v", event["timestamp"])
	}
	data := g.requireMap(event["data"], "widget data")
	if got := g.requireString(data, "id", "widget data"); got != runID {
		g.fail("widget run id=%q want %q", got, runID)
	}
	if got := g.requireString(data, "phase", "widget data"); got != "ended" {
		g.fail("widget phase=%q want ended", got)
	}
	if got := g.requireString(data, "challenger", "widget data"); got != challenger {
		g.fail("widget challenger=%q want %q", got, challenger)
	}
	if got := g.requireString(data, "opponent", "widget data"); got != opponent {
		g.fail("widget opponent=%q want %q", got, opponent)
	}
	if got := g.requireString(data, "mode", "widget data"); got != "overlay" && got != "chat" {
		g.fail("widget mode=%q", got)
	}
	if got := g.requireString(data, "winner", "widget data"); got != winner {
		g.fail("widget winner=%q want %q", got, winner)
	}
	if got := g.requireString(data, "loser", "widget data"); got != loser {
		g.fail("widget loser=%q want %q", got, loser)
	}
	if got := g.requireNumber(data, "endsAt", "widget data"); int64(got) != endsAt {
		g.fail("widget endsAt=%v want %d", got, endsAt)
	}
	if at := g.requireNumber(data, "at", "widget data"); at <= 0 {
		g.fail("widget at=%v want positive epoch ms", at)
	}
	if g.requireBool(data, "test", "widget data") {
		g.fail("widget test flag must be false")
	}
}

func gameDuelSeedDoc(channel string, revision int32, settings bson.M, run bson.M, challenge any, dueAt any, statsRevision int32) bson.M {
	if settings == nil {
		settings = bson.M{"enabled": true, "timeoutEnabled": false, "language": "en", "leaderboard": true, "rivalries": true}
	}
	return bson.M{
		"_id":                channel,
		"revision":           revision,
		"settings":           settings,
		"challenge":          challenge,
		"run":                run,
		"tokenHash":          nil,
		"dueAt":              dueAt,
		"leaseUntil":         int32(0),
		"statsRevision":      statsRevision,
		"languageConfigured": true,
		"receipts":           bson.A{},
	}
}

func gameDuelCase(ctx context.Context, s *lab.Suite) error {
	return gameRunCase(ctx, s, func(g *gameCase) {
		// Dry-run is inert and prints the exact baseline description.
		g.runDryRun("duel: durable battle deadlines, winner announcements and moderator restoration")
		g.requireNoCollections()

		pubsub := g.s.Redis.Subscribe(g.ctx, "widget-feed")
		defer func() { _ = pubsub.Close() }()
		if _, err := pubsub.Receive(g.ctx); err != nil {
			g.fail("subscribe widget-feed: %v", err)
		}
		messages := pubsub.Channel()

		now := time.Now().UnixMilli()

		// A: due tracked overlay run with timeout disabled and receipted announcement.
		// Exercises claim -> timeout disable path -> result record -> completion -> widget ended.
		channelA := "991501"
		runAID := "run-duel-ñandú-😀"
		endsA := now - 1000
		runA := bson.M{
			"id":                    runAID,
			"challenger":            "Ána😀",
			"opponent":              "相手",
			"winner":                "left",
			"mode":                  "overlay",
			"startedAt":             now - 60000,
			"endsAt":                endsA,
			"timeoutEnabled":        false,
			"timeoutSeconds":        int32(60),
			"language":              "es",
			"phrases":               bson.A{bson.M{"at": now - 5000, "text": "no debe enviarse"}},
			"phraseIndex":           int32(1),
			"announcementAttempted": true,
			"timeoutAttempted":      false,
			"completedAt":           nil,
		}
		settingsA := bson.M{
			"enabled":        true,
			"timeoutEnabled": false,
			"timeoutSeconds": int32(60),
			"language":       "es",
			"leaderboard":    true,
			"rivalries":      true,
		}
		g.insertOne("duel_widgets", gameDuelSeedDoc(channelA, int32(2), settingsA, runA, nil, endsA, int32(0)))

		g.clearTelemetry()
		g.runOnce(0)

		docA := g.requireDoc("duel_widgets", bson.M{"_id": channelA})
		if got := g.requireNumber(docA, "revision", "duel A"); got != 4 {
			g.fail("duel A revision=%v want 4 (timeout claim + completion)", got)
		}
		if got := g.requireNumber(docA, "statsRevision", "duel A"); got != 1 {
			g.fail("duel A statsRevision=%v want 1", got)
		}
		if got := g.requireNumber(docA, "leaseUntil", "duel A"); got != 0 {
			g.fail("duel A leaseUntil=%v want 0", got)
		}
		if value, ok := docA["dueAt"]; !ok || value != nil {
			g.fail("duel A dueAt=%#v want null", value)
		}
		runAAfter := g.requireMap(docA["run"], "duel A run")
		if got := g.requireString(runAAfter, "challenger", "duel A run"); got != "Ána😀" {
			g.fail("duel A challenger corrupted: %q", got)
		}
		if got := g.requireString(runAAfter, "opponent", "duel A run"); got != "相手" {
			g.fail("duel A opponent corrupted: %q", got)
		}
		if !g.requireBool(runAAfter, "timeoutAttempted", "duel A run") {
			g.fail("duel A timeoutAttempted not receipted")
		}
		if value, ok := runAAfter["completedAt"]; !ok || value == nil {
			g.fail("duel A completedAt=%#v want numeric", value)
		}
		if g.requireNumber(runAAfter, "completedAt", "duel A run") <= 0 {
			g.fail("duel A completedAt not positive")
		}

		resultA := g.requireDoc("duel_results", bson.M{"_id": runAID})
		if got := g.requireString(resultA, "channel", "duel result A"); got != channelA {
			g.fail("duel result A channel=%q", got)
		}
		if got := g.requireString(resultA, "winner", "duel result A"); got != "Ána😀" {
			g.fail("duel result A winner=%q want Ána😀", got)
		}
		if got := g.requireString(resultA, "loser", "duel result A"); got != "相手" {
			g.fail("duel result A loser=%q want 相手", got)
		}
		if streamer, present := resultA["streamer"]; !present || streamer != nil {
			g.fail("duel result A streamer=%#v present=%v want null", streamer, present)
		}
		if got := g.requireNumber(resultA, "at", "duel result A"); int64(got) != endsA {
			g.fail("duel result A at=%v want %d", got, endsA)
		}

		eventA, ok := gameDuelNextWidget(g, messages, 3*time.Second)
		if !ok {
			g.fail("duel A produced no widget ended event")
		}
		gameDuelAssertEnded(g, eventA, channelA, runAID, "Ána😀", "相手", "Ána😀", "相手", endsA)
		metrics := g.collectMetrics()
		g.requireMetric(metrics, "worker", "duel.batch_events", "idle", 0)

		// Replay of A is inert: no second result, no revision bump, no second widget event.
		beforeReplayA := g.requireDoc("duel_widgets", bson.M{"_id": channelA})
		g.runOnce(0)
		gameDuelRequireNoWidget(g, messages, "duel A replay")
		afterReplayA := g.requireDoc("duel_widgets", bson.M{"_id": channelA})
		if g.requireNumber(afterReplayA, "revision", "duel A replay") != g.requireNumber(beforeReplayA, "revision", "duel A") ||
			g.requireNumber(afterReplayA, "statsRevision", "duel A replay") != 1 {
			g.fail("duel A replay changed revision/stat")
		}
		if got := g.count("duel_results", bson.M{"_id": runAID}); got != 1 {
			g.fail("duel A replay result count=%d want 1", got)
		}

		// B/C/D in one pass: legacy overlay (missing tracked) counts; custom rules
		// and chat mode never record; all produce one ended widget event.
		channelB, channelC, channelD := "991502", "991503", "991504"
		runBID, runCID, runDID := "run-legacy-ñ😀", "run-custom-😀", "run-chat-ñ"
		bDue, cDue, dDue := now-3000, now-2000, now-1000
		runB := bson.M{
			"id": runBID, "challenger": "alice-😀", "opponent": "bob-ñ", "winner": "left", "mode": "overlay",
			"startedAt": now - 60000, "endsAt": bDue + 1000, "timeoutEnabled": false, "timeoutSeconds": int32(60),
			"language": "en", "phrases": bson.A{}, "phraseIndex": int32(0),
			"announcementAttempted": true, "timeoutAttempted": true, "completedAt": nil,
		}
		runC := bson.M{
			"id": runCID, "challenger": "alice-😀", "opponent": "bob-ñ", "winner": "right", "mode": "overlay",
			"tracked": false, "startedAt": now - 60000, "endsAt": cDue + 1000, "timeoutEnabled": false,
			"timeoutSeconds": int32(60), "language": "en", "phrases": bson.A{}, "phraseIndex": int32(0),
			"announcementAttempted": true, "timeoutAttempted": true, "completedAt": nil,
		}
		runD := bson.M{
			"id": runDID, "challenger": "alice-😀", "opponent": "bob-ñ", "winner": "left", "mode": "chat",
			"startedAt": now - 60000, "endsAt": dDue + 1000, "timeoutEnabled": false, "timeoutSeconds": int32(60),
			"language": "en", "phrases": bson.A{}, "phraseIndex": int32(0),
			"announcementAttempted": true, "timeoutAttempted": true, "completedAt": nil,
		}
		g.insertMany("duel_widgets",
			gameDuelSeedDoc(channelB, int32(1), nil, runB, nil, bDue, int32(0)),
			gameDuelSeedDoc(channelC, int32(1), bson.M{
				"enabled": true, "timeoutEnabled": false, "language": "en", "leaderboard": true, "rivalries": true,
				"rules": bson.M{"hp": int32(200)},
			}, runC, nil, cDue, int32(0)),
			gameDuelSeedDoc(channelD, int32(1), nil, runD, nil, dDue, int32(0)),
		)
		g.runOnce(0)

		seen := map[string]bool{}
		for i := 0; i < 3; i++ {
			event, ok := gameDuelNextWidget(g, messages, 3*time.Second)
			if !ok {
				g.fail("duel multifight produced only %d/3 widget events", i)
			}
			data := g.requireMap(event["data"], "duel multifight widget data")
			id := g.requireString(data, "id", "duel multifight widget data")
			if seen[id] {
				g.fail("duplicate duel widget event for %s", id)
			}
			seen[id] = true
			if id == runBID {
				gameDuelAssertEnded(g, event, channelB, runBID, "alice-😀", "bob-ñ", "alice-😀", "bob-ñ", bDue+1000)
			} else if id == runCID {
				gameDuelAssertEnded(g, event, channelC, runCID, "alice-😀", "bob-ñ", "bob-ñ", "alice-😀", cDue+1000)
			} else if id == runDID {
				gameDuelAssertEnded(g, event, channelD, runDID, "alice-😀", "bob-ñ", "alice-😀", "bob-ñ", dDue+1000)
			} else {
				g.fail("unexpected duel widget run id %q", id)
			}
		}
		if len(seen) != 3 || !seen[runBID] || !seen[runCID] || !seen[runDID] {
			g.fail("duel multifight widget ids=%v want B/C/D", seen)
		}
		docB := g.requireDoc("duel_widgets", bson.M{"_id": channelB})
		if got := g.requireNumber(docB, "statsRevision", "duel B"); got != 1 {
			g.fail("legacy overlay missing tracked must record, statsRevision=%v", got)
		}
		if got := g.requireNumber(docB, "revision", "duel B"); got != 2 {
			g.fail("duel B revision=%v want 2", got)
		}
		g.requireDoc("duel_results", bson.M{"_id": runBID})
		for _, item := range []struct {
			channel string
			runID   string
			label   string
			rev     float64
		}{
			{channelC, runCID, "custom rules", 2},
			{channelD, runDID, "chat mode", 2},
		} {
			doc := g.requireDoc("duel_widgets", bson.M{"_id": item.channel})
			if got := g.requireNumber(doc, "statsRevision", item.label); got != 0 {
				g.fail("%s statsRevision=%v want 0", item.label, got)
			}
			if got := g.requireNumber(doc, "revision", item.label); got != item.rev {
				g.fail("%s revision=%v want %v", item.label, got, item.rev)
			}
			g.requireNoDoc("duel_results", bson.M{"_id": item.runID})
			if value, ok := doc["dueAt"]; !ok || value != nil {
				g.fail("%s dueAt=%#v want null", item.label, value)
			}
			run := g.requireMap(doc["run"], item.label+" run")
			if value, ok := run["completedAt"]; !ok || value == nil {
				g.fail("%s run not completed: %#v", item.label, value)
			}
		}

		// E: expired challenge clears without touching a run. F: stale due row on
		// an already completed run clears dueAt without a duplicate widget result.
		channelE, channelF := "991505", "991506"
		g.insertMany("duel_widgets",
			gameDuelSeedDoc(channelE, int32(5), nil, nil, bson.M{
				"id": "challenge-😀", "challenger": "a", "opponent": "b", "expiresAt": now - 500,
			}, now-1000, int32(0)),
			gameDuelSeedDoc(channelF, int32(7), nil, bson.M{
				"id": "run-done-ñ", "challenger": "a", "opponent": "b", "winner": "left", "mode": "overlay",
				"startedAt": now - 120000, "endsAt": now - 60000, "timeoutEnabled": false, "timeoutSeconds": int32(60),
				"language": "en", "phrases": bson.A{}, "phraseIndex": int32(0),
				"announcementAttempted": true, "timeoutAttempted": true, "completedAt": now - 30000,
			}, nil, now-1000, int32(1)),
		)
		g.runOnce(0)
		gameDuelRequireNoWidget(g, messages, "duel challenge/completed pass")
		docE := g.requireDoc("duel_widgets", bson.M{"_id": channelE})
		if value, ok := docE["challenge"]; !ok || value != nil {
			g.fail("duel E challenge=%#v want null", value)
		}
		if value, ok := docE["dueAt"]; !ok || value != nil {
			g.fail("duel E dueAt=%#v want null", value)
		}
		if got := g.requireNumber(docE, "revision", "duel E"); got != 6 {
			g.fail("duel E revision=%v want 6", got)
		}
		if got := g.requireNumber(docE, "leaseUntil", "duel E"); got != 0 {
			g.fail("duel E leaseUntil=%v want 0", got)
		}
		docF := g.requireDoc("duel_widgets", bson.M{"_id": channelF})
		if value, ok := docF["dueAt"]; !ok || value != nil {
			g.fail("duel F dueAt=%#v want null", value)
		}
		if got := g.requireNumber(docF, "revision", "duel F"); got != 7 {
			g.fail("duel F revision=%v want unchanged 7", got)
		}
		if got := g.requireNumber(docF, "statsRevision", "duel F"); got != 1 {
			g.fail("duel F statsRevision=%v want unchanged 1", got)
		}
		runF := g.requireMap(docF["run"], "duel F run")
		if got := g.requireNumber(runF, "completedAt", "duel F run"); int64(got) != now-30000 {
			g.fail("duel F completedAt=%v want %d", got, now-30000)
		}

		// G: a failed pass exits 1, leaves the due row abandoned without effects;
		// clearing the storage failure lets a fresh process settle it exactly once.
		channelG := "991507"
		runGID := "run-fail-ñ😀"
		endsG := now - 1000
		runG := bson.M{
			"id": runGID, "challenger": "ñ", "opponent": "😀", "winner": "left", "mode": "overlay",
			"startedAt": now - 60000, "endsAt": endsG, "timeoutEnabled": false, "timeoutSeconds": int32(60),
			"language": "en", "phrases": bson.A{}, "phraseIndex": int32(0),
			"announcementAttempted": true, "timeoutAttempted": true, "completedAt": nil,
		}
		g.insertOne("duel_widgets", gameDuelSeedDoc(channelG, int32(1), nil, runG, nil, endsG, int32(0)))
		g.setValidator("duel_widgets", bson.M{"_id": bson.M{"$exists": false}})
		g.runOnce(1)
		gameDuelRequireNoWidget(g, messages, "failed duel pass")
		failed := g.requireDoc("duel_widgets", bson.M{"_id": channelG})
		if got := g.requireNumber(failed, "revision", "failed duel G"); got != 1 {
			g.fail("failed duel G revision=%v want 1", got)
		}
		if got := g.requireNumber(failed, "leaseUntil", "failed duel G"); got != 0 {
			g.fail("failed duel G leaseUntil=%v want 0", got)
		}
		if value, ok := failed["dueAt"]; !ok || value == nil {
			g.fail("failed duel G dueAt=%#v want still due", value)
		}
		failedRun := g.requireMap(failed["run"], "failed duel G run")
		if value, ok := failedRun["completedAt"]; !ok || value != nil {
			g.fail("failed duel G completedAt=%#v want null", value)
		}
		g.requireNoDoc("duel_results", bson.M{"_id": runGID})

		g.setValidator("duel_widgets", bson.M{})
		g.runOnce(0)
		eventG, ok := gameDuelNextWidget(g, messages, 3*time.Second)
		if !ok {
			g.fail("recovered duel G produced no widget event")
		}
		gameDuelAssertEnded(g, eventG, channelG, runGID, "ñ", "😀", "ñ", "😀", endsG)
		recovered := g.requireDoc("duel_widgets", bson.M{"_id": channelG})
		if got := g.requireNumber(recovered, "revision", "recovered duel G"); got != 2 {
			g.fail("recovered duel G revision=%v want 2", got)
		}
		if got := g.requireNumber(recovered, "statsRevision", "recovered duel G"); got != 1 {
			g.fail("recovered duel G statsRevision=%v want 1", got)
		}
		if value, ok := recovered["dueAt"]; !ok || value != nil {
			g.fail("recovered duel G dueAt=%#v want null", value)
		}
		resultG := g.requireDoc("duel_results", bson.M{"_id": runGID})
		if got := g.requireString(resultG, "winner", "duel result G"); got != "ñ" {
			g.fail("duel result G winner=%q", got)
		}
		if got := g.count("duel_results", bson.M{"channel": channelG}); got != 1 {
			g.fail("duel result G count=%d want 1", got)
		}
	})
}
