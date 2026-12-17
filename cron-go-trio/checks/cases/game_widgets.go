package main

import (
	"context"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("widgets", gameWidgets) }

const (
	gameWidgetsStore = "widget_channels"
	gameWidgetID     = "991721"
	gamePollTitle    = "DBD: Elige una carta (abc12345)"
	gamePerk         = "killer:perk:Agitation"
)

func gameWidget(id, phase, mode, item string, at float64) bson.M {
	run := bson.M{"id": "abc12345-run", "operation": mode, "draw": bson.M{"itemId": item, "endsAt": at}, "characterId": nil, "perkIds": bson.A{},
		"sequence": bson.M{"poll": true, "perks": true}, "pollTitle": gamePollTitle, "pollId": nil, "choiceIds": bson.A{}, "joker": true,
		"cards": bson.A{2, 0, 4, 1, 3}, "winningCard": nil, "perkCount": nil, "error": nil}
	// The second configured perk is excluded, making the inner draw deterministic.
	const excluded = "killer:perk:K33P03"
	config := bson.M{"language": "es", "pollSeconds": 15, "spinSeconds": 4, "jokerPointsPerVote": 40, "channelPointsVoting": false, "excludedIds": bson.A{excluded},
		"subWheels": bson.A{bson.M{"id": "inner", "name": "Ráfaga", "role": "killer", "perkIds": bson.A{gamePerk, excluded}, "weight": 1, "copies": 1}}}
	return bson.M{"_id": id, "revision": 3, "dueAt": at, "receipts": bson.A{bson.M{"key": "keep"}},
		"state": bson.M{"packId": "dbd-killer-challenge", "config": config, "phase": phase, "visible": true, "run": run, "nextAt": at}}
}

func gameWidgets(ctx context.Context, s *lab.Suite) error {
	g := &gameLab{ctx: ctx, Suite: s}
	now := float64(time.Now().UnixMilli())
	g.account(gameWidgetID, "premium")
	g.account("991722", "free")
	g.account("991723", "pro")
	g.insert(gameWidgetsStore, gameWidget(gameWidgetID, "perk-spin", "perks", "wheel:inner", now-1000),
		gameWidget("991722", "character-spin", "characters", "killer:character:K40", now-1000),
		gameWidget("991723", "character-spin", "characters", "killer:character:K26", now-1000),
		gameWidget("991724", "character-spin", "characters", "killer:character:K26", now+120000))
	g.once()
	after := float64(time.Now().UnixMilli())
	g.index(gameWidgetsStore, false, "dueAt")
	g.expect(gameWidgetsStore, "991722", bson.M{"revision": 3, "state.phase": "character-spin", "state.nextAt": now - 1000, "dueAt": gameTimestamp{now + 60000, after + 60000}})
	g.expect(gameWidgetsStore, "991723", bson.M{"revision": 4, "state.phase": "complete", "state.nextAt": nil, "dueAt": nil, "state.loadouts.killer.characterId": "killer:character:K26", "state.run.characterId": "killer:character:K26"})
	g.expect(gameWidgetsStore, "991724", bson.M{"revision": 3, "dueAt": now + 120000})
	g.expect(gameWidgetsStore, gameWidgetID, bson.M{"revision": 4, "state.phase": "perk-result", "state.run.perkIds": bson.A{}, "dueAt": gameTimestamp{now + 3000, after + 3000}, "state.nextAt": gameTimestamp{now + 3000, after + 3000}})
	g.pass(after + 3000)
	g.expect(gameWidgetsStore, gameWidgetID, bson.M{"revision": 5, "state.phase": "perk-spin", "state.run.draw.wheelId": "inner", "state.run.draw.poolIds": bson.A{gamePerk}, "state.run.draw.slot": 0,
		"state.run.draw.itemId": gamePerk, "state.run.draw.startedAt": after + 3000, "state.run.draw.endsAt": after + 7000, "dueAt": after + 7000})
	g.pass(after + 7000)
	g.expect(gameWidgetsStore, gameWidgetID, bson.M{"revision": 6, "state.phase": "complete", "state.run.perkIds": bson.A{gamePerk}, "state.loadouts.killer.perkIds": bson.A{gamePerk}, "state.nextAt": nil, "dueAt": nil, "receipts.0.key": "keep"})
	if g.err != nil {
		return g.err
	}
	if err := s.Reset(ctx); err != nil {
		return err
	}
	g.account(gameWidgetID, "pro")
	gamePolls(g, now)
	return g.err
}

func gamePoll(status string, order string) bson.M {
	choices := bson.A{}
	for _, id := range order {
		i := int(id - 'a')
		choices = append(choices, bson.M{"id": string(id), "title": fmt.Sprintf("Carta %d", i+1), "votes": []int{3, 2, 9, 0, 7}[i], "channel_points_votes": []int{1, 2, 4, 0, 3}[i]})
	}
	return bson.M{"id": "poll", "title": gamePollTitle, "status": status, "broadcaster_id": gameWidgetID, "duration": 15, "choices": choices}
}

func gamePollRead(byID bool, polls ...bson.M) gameCall {
	query := "broadcaster_id=" + gameWidgetID
	if byID {
		query += "&id=poll"
	}
	return gameCall{method: "GET", path: "polls", query: query, token: gameWidgetID, status: 200, response: bson.M{"data": append([]bson.M{}, polls...)}}
}

func gamePolls(g *gameLab, now float64) {
	const id = gameWidgetID
	const store = gameWidgetsStore
	g.insert(store, gameWidget(id, "character-result", "challenge", "killer:character:K40", now))
	active := gamePoll("ACTIVE", "abcde")
	var choices []any
	for i := 1; i <= 5; i++ {
		choices = append(choices, map[string]any{"title": fmt.Sprintf("Carta %d", i)})
	}
	create := gameCall{method: "POST", path: "polls", token: id, status: 200, response: bson.M{"data": bson.A{active}},
		body: map[string]any{"broadcaster_id": id, "title": gamePollTitle, "duration": float64(15), "choices": choices, "channel_points_voting_enabled": true, "channel_points_per_vote": float64(40)},
		during: func() {
			g.expect(store, id, bson.M{"revision": 4, "state.phase": "poll-starting", "dueAt": now + 30000, "state.nextAt": now + 30000})
		}}
	snapshot := "twitch:" + id + ":poll:snapshot"
	g.check(g.Redis.HSet(g.ctx, snapshot, "generation", "old", "json", "stale").Err())
	g.pass(now, gamePollRead(false), create, gamePollRead(false, active))
	g.expect(store, id, bson.M{"revision": 5, "state.phase": "polling", "state.run.pollId": "poll", "state.run.choiceIds": bson.A{"a", "b", "c", "d", "e"}, "state.run.pollEndsAt": now + 15000, "dueAt": now, "state.nextAt": now})
	hash, err := g.Redis.HGetAll(g.ctx, snapshot).Result()
	g.check(err)
	g.require(len(hash) == 1 && hash["generation"] != "" && hash["generation"] != "old", "poll snapshot not invalidated")
	g.ttl(snapshot, 300*time.Second)
	// No streamer permission means no provider call. A later successful read must clear the error.
	account := "accounts:twitch:" + id + ":data"
	g.check(g.Redis.HSet(g.ctx, account, "has_permissions", "false").Err())
	g.pass(now)
	g.expect(store, id, bson.M{"revision": 6, "state.phase": "polling", "state.run.error": "Poll results temporarily unavailable", "dueAt": now + 5000, "state.nextAt": now + 5000})
	g.check(g.Redis.HSet(g.ctx, account, "has_permissions", "true").Err())
	g.pass(now + 4999)
	g.pass(now+5000, gamePollRead(true, gamePoll("ACTIVE", "edcba")))
	g.expect(store, id, bson.M{"revision": 7, "state.run.error": nil, "state.run.winningCard": nil, "state.run.votes": bson.A{3, 2, 9, 0, 7}, "state.run.channelPointsVotes": bson.A{1, 2, 4, 0, 3}, "dueAt": now + 8000})
	g.pass(now+8000, gamePollRead(true, gamePoll("ARCHIVED", "cbade")))
	g.expect(store, id, bson.M{"revision": 8, "state.phase": "reveal", "state.run.winningCard": 2, "state.run.perkCount": 4, "state.run.votes": bson.A{3, 2, 9, 0, 7}, "state.run.channelPointsVotes": bson.A{1, 2, 4, 0, 3}, "state.nextAt": now + 11500, "dueAt": now + 11500})
	// A lost launch response permits rediscovery only, even when Twitch has no record.
	restart := func() {
		g.patch(store, id, bson.M{"state": gameWidget(id, "poll-starting", "poll", "killer:character:K40", now)["state"], "dueAt": now})
	}
	restart()
	g.pass(now, gamePollRead(false))
	g.pass(now + 1)
	g.expect(store, id, bson.M{"revision": 9, "state.phase": "poll-error", "state.run.error": "Could not confirm the widget poll. Check Twitch before retrying.", "dueAt": nil, "state.nextAt": nil})
	restart()
	g.pass(now, gamePollRead(false, active))
	g.expect(store, id, bson.M{"revision": 10, "state.phase": "polling", "state.run.pollId": "poll"})
	g.pass(now, gamePollRead(true, gamePoll("COMPLETED", "abcd")))
	g.expect(store, id, bson.M{"revision": 11, "state.phase": "poll-error", "state.run.error": "Unexpected Twitch poll result. No card was revealed.", "state.run.winningCard": nil, "dueAt": nil})
	// The broadcaster replaced the run while Twitch was answering.
	restart()
	lookup := gamePollRead(false, active)
	lookup.during = func() {
		g.patch(store, id, bson.M{"revision": 12, "state.run.id": "new", "state.phase": "idle", "state.nextAt": nil, "dueAt": nil})
	}
	g.pass(now, lookup)
	g.expect(store, id, bson.M{"revision": 12, "state.run.id": "new", "state.phase": "idle", "state.run.pollId": nil, "dueAt": nil})
}
