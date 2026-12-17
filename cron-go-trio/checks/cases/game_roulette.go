package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() {
	lab.Register("roulette-completion", gameCompletion)
	lab.Register("roulette-actions", gameActions)
}

const gameWheels = "roulette_channels"

func gameWheel(id, action string, end float64, hide any) bson.M {
	winner := bson.M{"itemId": "tea", "key": "b", "label": "抹茶 🍵", "copy": 2, "multiplier": 2, "weight": 1}
	draw := bson.M{"id": "spin", "rouletteId": "wheel", "startedAt": end - 4000, "endsAt": end, "completedAt": nil, "winner": winner, "slots": bson.A{winner}, "winnerAction": action, "hideAfterSeconds": hide}
	items := bson.A{
		bson.M{"id": "tea", "label": "改名", "copies": bson.A{"a", "b"}, "multiplier": 2, "weight": 1},
		bson.M{"id": "other", "label": "Café", "copies": bson.A{"c"}, "multiplier": 1, "weight": 1},
	}
	wheel := bson.M{"id": "wheel", "order": bson.A{"a", "c", "b"}, "items": items}
	state := bson.M{"activeId": "wheel", "roulettes": bson.A{wheel}, "draw": draw, "history": bson.A{}, "visible": true, "hideAt": nil}
	return bson.M{"_id": id, "revision": 7, "dueAt": end, "state": state, "receipts": bson.A{bson.M{"key": "retain"}}, "actions": bson.A{}, "actionDueAt": nil}
}

func gameCompletion(ctx context.Context, s *lab.Suite) error {
	g := &gameLab{ctx: ctx, Suite: s}
	now := float64(time.Now().UnixMilli())
	end := now - 1000
	copyRow := gameWheel("1", "remove-copy", end, 120)
	var history bson.A
	for i := range 100 {
		history = append(history, bson.M{"id": fmt.Sprint(i)})
	}
	copyRow["state"].(bson.M)["history"] = history
	stale := gameWheel("4", "keep", now+60000, nil)
	stale["dueAt"] = end
	g.insert(gameWheels, copyRow, gameWheel("2", "remove-item", now-60000, 1), gameWheel("3", "keep", now+60000, nil), stale)
	g.once()
	g.index(gameWheels, false, "dueAt")
	g.expect(gameWheels, "1", bson.M{"revision": 8, "dueAt": end + 120000, "state.visible": true, "state.hideAt": end + 120000,
		"state.draw.completedAt": end, "state.draw.slots.0.key": "b", "state.history.0.slots": gameAbsent{}, "state.history.0.completedAt": end,
		"state.history.0.winner.label": "抹茶 🍵", "state.history.99.id": "98", "state.history.100": gameAbsent{},
		"state.roulettes.0.order": bson.A{"a", "c"}, "state.roulettes.0.items.0.copies": bson.A{"a"}, "state.roulettes.0.items.0.multiplier": 1,
		"state.roulettes.0.items.1.label": "Café", "receipts.0.key": "retain"})
	g.expect(gameWheels, "2", bson.M{"revision": 8, "dueAt": nil, "state.visible": false, "state.hideAt": nil, "state.draw.completedAt": now - 60000,
		"state.roulettes.0.order": bson.A{"c"}, "state.roulettes.0.items.0.id": "other", "state.roulettes.0.items.1": gameAbsent{}})
	g.expect(gameWheels, "3", bson.M{"revision": 7, "dueAt": now + 60000, "state.history": bson.A{}})
	g.expect(gameWheels, "4", bson.M{"revision": 7, "dueAt": end, "state.draw.completedAt": nil})
	// The exact hide boundary is inclusive. A stale dueAt can settle when the draw catches up.
	g.pass(end + 120000)
	g.pass(end + 120001)
	g.expect(gameWheels, "1", bson.M{"revision": 9, "dueAt": nil, "state.visible": false, "state.hideAt": nil, "state.history.1.id": "0"})
	for _, id := range []string{"3", "4"} {
		g.expect(gameWheels, id, bson.M{"revision": 8, "dueAt": nil, "state.visible": true, "state.draw.completedAt": now + 60000, "state.roulettes.0.order": bson.A{"a", "c", "b"}, "state.history.1": gameAbsent{}})
	}
	return g.err
}

func gameJob(id, source string, due float64) bson.M {
	return bson.M{"drawId": id, "rouletteId": "wheel", "itemId": "tea", "label": "抹茶 🍵", "source": source, "status": "pending", "dueAt": due,
		"actor": bson.M{"userId": "175", "userLogin": "zoe", "userDisplayName": "Zoë", "argument": "$(user)"}}
}

func gameActions(ctx context.Context, s *lab.Suite) error {
	g := &gameLab{ctx: ctx, Suite: s}
	const id = "991701"
	now := float64(time.Now().UnixMilli())
	row := gameWheel(id, "remove-item", now-1000, nil)
	claimed := gameJob("unknown", "never", now-4000)
	claimed["status"] = "running"
	claimed["startedAt"] = now - 3500
	row["actions"] = bson.A{claimed, gameJob("future", "later", now+90000)}
	row["actionDueAt"] = now + 90000
	// Local cache assignments exercise a complete claim through the CLI without chat.
	local := gameWheel("991702", "keep", now-1000, nil)
	local["actions"] = bson.A{gameJob("spin", "%(#prize %(roulette_item)) %(##winner $(user))", now-1000)}
	local["actionDueAt"] = now - 1000
	g.insert(gameWheels, row, local)
	g.once()
	window := gameTimestamp{now, float64(time.Now().UnixMilli())}
	g.expect(gameWheels, "991702", bson.M{"revision": 10, "dueAt": nil, "actionDueAt": nil, "state.draw.completedAt": now - 1000,
		"actions.0.status": "done", "actions.0.startedAt": window, "actions.0.finishedAt": window})
	for suffix, expected := range map[string]string{"prize": "抹茶 🍵", "winner:id:175": "Zoë"} {
		key := "twitch:991702:variable:" + suffix
		got, err := s.Redis.Get(ctx, key).Result()
		g.check(err)
		g.require(got == expected, "wrong scoped roulette variable "+suffix)
		g.ttl(key, 24*time.Hour)
	}
	g.expect(gameWheels, id, bson.M{"revision": 7, "state.draw.completedAt": nil, "actions.0.status": "running", "actions.1.status": "pending"})
	g.index(gameWheels, false, "actionDueAt")
	g.account(id, "free")
	command := func(name, body string, enabled bool, cooldown int) bson.M {
		return bson.M{"channelID": id, "cmd": name, "name": name, "message": body, "enabled": enabled, "userLevel": 10, "cooldown": cooldown, "count": 0}
	}
	g.insert("commands", command("first", "uno &p1 #(child)", true, 60), command("child", "嵐", true, 0), command("off", "disabled", false, 0), command("last", "fin", true, 0))
	job := gameJob("spin", "$(user) %(roulette_item) %(roulette_draw_id) &p1 #(first café) #(off) #(first twice) #(last)", now-1000)
	fail := gameJob("fail", "hold #(last)", now-2000)
	g.patch(gameWheels, id, bson.M{"actions": bson.A{claimed, gameJob("future", "later", now+90000), job, fail}, "actionDueAt": now - 2000})
	// Array order wins over timestamp. Removal and running must both be durable before chat.
	g.pass(now, gameChat(id, "Zoë 抹茶 🍵 spin $(user)", func() {
		g.expect(gameWheels, id, bson.M{"revision": 9, "actions.2.status": "running", "actions.2.startedAt": now, "actions.2.finishedAt": gameAbsent{}, "actionDueAt": now - 2000,
			"state.draw.completedAt": now - 1000, "state.roulettes.0.order": bson.A{"c"}})
		n, err := s.Redis.Exists(ctx, "command:execution:cooldown:"+id+":first").Result()
		g.check(err)
		g.require(n == 0, "reference executed before outer chat")
	}), gameChat(id, "uno café", nil), gameChat(id, "嵐", nil), gameChat(id, "fin", nil))
	g.expect(gameWheels, id, bson.M{"revision": 10, "actions.2.status": "done", "actions.2.finishedAt": now, "actions.3.status": "pending", "actions.0.status": "running", "actions.1.status": "pending", "actionDueAt": now - 2000})
	cooldown := "command:execution:cooldown:" + id + ":first"
	val, err := s.Redis.Get(ctx, cooldown).Result()
	g.check(err)
	g.require(val == "1", "reference cooldown missing")
	g.ttl(cooldown, time.Minute)
	key := id + ":commands:first"
	cached, err := s.Redis.Get(ctx, key).Bytes()
	g.check(err)
	var cmd map[string]any
	g.require(json.Unmarshal(cached, &cmd) == nil && cmd["cmd"] == "first" && cmd["message"] == "uno &p1 #(child)", "wrong command cache entry")
	g.ttl(key, time.Hour)
	held := gameChat(id, "hold", func() {
		g.expect(gameWheels, id, bson.M{"revision": 11, "actions.3.status": "running", "actionDueAt": now + 90000})
	})
	held.response = bson.M{"data": bson.A{bson.M{"is_sent": false}}}
	g.pass(now+1, held)
	g.pass(now + 2)
	g.expect(gameWheels, id, bson.M{"revision": 12, "actions.3.status": "failed", "actions.3.finishedAt": now + 1, "actions.0.status": "running", "actions.0.finishedAt": gameAbsent{}, "actionDueAt": now + 90000})
	// A concurrent replacement invalidates the original positional acknowledge.
	g.pass(now+90000, gameChat(id, "later", func() {
		g.patch(gameWheels, id, bson.M{"actions.1.drawId": "replacement", "revision": 14})
	}))
	g.expect(gameWheels, id, bson.M{"revision": 14, "actions.1.drawId": "replacement", "actions.1.status": "running", "actions.1.finishedAt": gameAbsent{}, "actionDueAt": nil})
	return g.err
}
