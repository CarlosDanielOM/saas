package main

import (
	"context"
	"encoding/json"
	"time"

	"dimacron/checks/lab"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("duel", gameDuel) }

const (
	gameFights   = "duel_widgets"
	gameRestores = "duel_moderator_restores"
	gameResults  = "duel_results"
)

func gameFight(id string, ends float64, attempted bool) bson.M {
	run := bson.M{"id": "run" + id, "challenger": "alice", "opponent": "bob", "winner": "left", "mode": "overlay", "language": "es", "startedAt": ends - 12000,
		"endsAt": ends, "completedAt": nil, "phrases": bson.A{}, "phraseIndex": 0, "timeoutEnabled": true, "timeoutSeconds": 15,
		"announcementAttempted": attempted, "timeoutAttempted": attempted, "maxHp": 200,
		"turns": bson.A{bson.M{"attacker": "right", "damage": 48, "comboHeal": 5}, bson.M{"attacker": "left", "damage": 100, "heal": 4}}}
	return bson.M{"_id": id, "revision": 7, "statsRevision": 2, "leaseUntil": 0, "dueAt": ends, "settings": bson.M{"timeoutEnabled": true}, "run": run}
}

func gameDuel(ctx context.Context, s *lab.Suite) error {
	g := &gameLab{ctx: ctx, Suite: s}
	now := float64(time.Now().UnixMilli())
	challenge := func(id string, lease float64) bson.M {
		return bson.M{"_id": id, "revision": 2, "challenge": bson.M{"id": "invite", "expiresAt": now - 1000}, "leaseUntil": lease, "dueAt": now - 1000}
	}
	legacy := gameFight("101", now-3000, true)
	legacy["run"].(bson.M)["enraged"] = "right"
	// Result inserted just before a previous process crashed. Complete without a duplicate.
	g.insert(gameResults, bson.M{"_id": "run102", "channel": "102", "winner": "alice", "loser": "bob", "streamer": nil, "at": now - 2000})
	g.insert(gameFights, legacy, gameFight("102", now-2000, true), challenge("103", 0), challenge("104", now+300000),
		bson.M{"_id": "105", "revision": 4, "dueAt": now - 1000, "leaseUntil": 0, "run": nil})
	feed := s.Redis.Subscribe(ctx, "widget-feed")
	defer feed.Close()
	if _, err := feed.ReceiveTimeout(ctx, 2*time.Second); err != nil {
		return err
	}
	g.once()
	after := float64(time.Now().UnixMilli())
	g.expect(gameFights, "103", bson.M{"challenge": nil, "revision": 3, "leaseUntil": 0, "dueAt": nil})
	g.expect(gameFights, "104", bson.M{"challenge.id": "invite", "revision": 2, "leaseUntil": now + 300000})
	g.expect(gameFights, "105", bson.M{"revision": 4, "dueAt": nil, "leaseUntil": 0})
	for _, id := range []string{"101", "102"} {
		g.expect(gameFights, id, bson.M{"revision": 8, "statsRevision": 3, "leaseUntil": 0, "dueAt": nil, "run.completedAt": gameTimestamp{now, after}})
	}
	g.expect(gameResults, "run101", bson.M{"channel": "101", "winner": "alice", "loser": "bob", "at": now - 3000, "streamer": "bob"})
	g.count(gameResults, bson.M{}, 2)
	g.index(gameResults, false, "channel", "winner", "loser")
	g.index(gameFights, false, "dueAt")
	g.index(gameRestores, false, "dueAt")
	g.pass(after)
	gameEnded(g, feed, map[string]float64{"101": now - 3000, "102": now - 2000})
	if g.err != nil {
		return g.err
	}

	now = after
	g.account("106", "pro")
	g.account("107", "premium")
	g.account(gameBot, "pro")
	g.check(s.Redis.SAdd(ctx, "twitch:106:editors", "bob").Err())
	g.check(s.Redis.Expire(ctx, "twitch:106:editors", 24*time.Hour).Err())
	editor := gameFight("106", now+1000, false)
	editor["dueAt"] = now
	editorRun := editor["run"].(bson.M)
	editorRun["tracked"] = false
	editorRun["phrases"] = bson.A{bson.M{"at": now, "text": "¡Lucha! 🛡️"}}
	g.insert(gameFights, editor)
	phrase := gameChat("106", "¡Lucha! 🛡️", func() {
		g.expect(gameFights, "106", bson.M{"revision": 8, "run.phraseIndex": 1, "dueAt": now + 1000, "leaseUntil": now + 30000})
	})
	phrase.status = 400
	phrase.response = bson.M{"error": "Bad Request", "message": "rechazado"}
	g.pass(now, phrase)
	g.pass(now + 999)
	g.expect(gameFights, "106", bson.M{"revision": 9, "leaseUntil": 0, "run.announcementError": "rechazado", "run.phraseIndex": 1, "run.completedAt": nil})
	const message = "@alice ha ganado el duelo contra @bob con 161 HP restantes."
	g.pass(now+1000, gameChat("106", message, func() {
		g.expect(gameFights, "106", bson.M{"revision": 10, "run.announcementAttempted": true, "run.timeoutAttempted": false})
	}))
	g.expect(gameFights, "106", bson.M{"revision": 12, "statsRevision": 2, "run.completedAt": now + 1000, "run.timeoutAttempted": true, "run.timeoutError": gameAbsent{}, "leaseUntil": 0, "dueAt": nil})
	g.count(gameResults, bson.M{"channel": "106"}, 0)
	gameModerator(g, now+2000, message)
	gameEnded(g, feed, map[string]float64{"106": now + 1000, "107": now + 2000})
	return g.err
}

// Use a marker on the subscribed connection to bound the no-duplicate assertion.
func gameEnded(g *gameLab, feed *redis.PubSub, want map[string]float64) {
	if g.err != nil {
		return
	}
	const marker = "end-of-fixture"
	g.check(g.Redis.Publish(g.ctx, "widget-feed", marker).Err())
	for g.err == nil {
		item, err := feed.ReceiveTimeout(g.ctx, 2*time.Second)
		if err != nil {
			g.check(err)
			return
		}
		msg, ok := item.(*redis.Message)
		if !ok {
			g.require(false, "unexpected subscription event")
			return
		}
		if msg.Payload == marker {
			break
		}
		var e struct {
			Channel, Type string
			Timestamp     float64
			Data          struct {
				ID, Phase, Challenger, Opponent, Mode, Winner, Loser string
				At, EndsAt                                           float64
				Test                                                 *bool
			}
		}
		g.check(json.Unmarshal([]byte(msg.Payload), &e))
		ends, found := want[e.Channel]
		d := e.Data
		g.require(found && e.Type == "duel" && d.ID == "run"+e.Channel && d.Phase == "ended" && d.Winner == "alice" && d.Loser == "bob" && d.Challenger == "alice" && d.Opponent == "bob" && d.Mode == "overlay" && d.EndsAt == ends && d.At >= ends && e.Timestamp >= d.At && d.Test != nil && !*d.Test, "incorrect or duplicate duel widget event")
		delete(want, e.Channel)
	}
	g.require(len(want) == 0, "missing duel widget event")
}

func gameModerator(g *gameLab, now float64, message string) {
	const id = "107"
	const mods = "twitch:107:moderators"
	const query = "broadcaster_id=107&user_id=176"
	g.insert(gameFights, gameFight(id, now, false))
	user := gameCall{method: "GET", path: "users", query: "login=bob", token: "app", status: 200, response: bson.M{"data": bson.A{bson.M{"id": "176", "login": "bob", "display_name": "Bob"}}},
		during: func() {
			g.expect(gameFights, id, bson.M{"run.timeoutAttempted": true, "revision": 9, "leaseUntil": now + 30000})
		}}
	read := gameCall{method: "GET", path: "moderation/moderators", query: query, token: id, status: 200, response: bson.M{"data": bson.A{bson.M{"user_id": "176", "user_login": "bob", "user_name": "Bob"}}}}
	demote := gameCall{method: "DELETE", path: read.path, query: query, token: id, status: 204, during: func() {
		g.expect(gameRestores, "run107", bson.M{"channel": id, "userId": "176", "leaseUntil": 0, "dueAt": now + 45000})
	}}
	timeout := gameCall{method: "POST", path: "moderation/bans", query: "broadcaster_id=107&moderator_id=" + gameBot, token: gameBot, status: 200,
		body: map[string]any{"data": map[string]any{"user_id": "176", "reason": "Duel", "duration": float64(15)}}, response: bson.M{"data": bson.A{bson.M{"user_id": "176"}}}}
	g.pass(now, gameChat(id, message, nil), user, read, demote, timeout)
	g.expect(gameRestores, "run107", bson.M{"dueAt": now + 25000, "leaseUntil": 0})
	g.expect(gameFights, id, bson.M{"revision": 10, "statsRevision": 3, "run.completedAt": now, "run.timeoutError": gameAbsent{}, "dueAt": nil, "leaseUntil": 0})
	g.expect(gameResults, "run107", bson.M{"winner": "alice", "loser": "bob", "streamer": nil, "at": now})
	g.pass(now + 24999)
	read.response = bson.M{"data": bson.A{}}
	add := gameCall{method: "POST", path: read.path, query: query, token: id, status: 503, response: bson.M{"error": "Unavailable", "message": "try later"},
		during: func() { g.expect(gameRestores, "run107", bson.M{"leaseUntil": now + 55000}) }}
	g.pass(now+25000, read, add)
	g.expect(gameRestores, "run107", bson.M{"dueAt": now + 55000, "leaseUntil": 0})
	g.pass(now + 54999)
	// A successful restore also repairs all four moderator cache entries.
	g.check(g.Redis.Set(g.ctx, mods, `{"data":[],"ids":[],"logins":[],"displayNames":[]}`, time.Hour).Err())
	add.status = 204
	add.response = nil
	add.during = nil
	user.query = "id=176"
	user.during = nil
	g.pass(now+55000, read, add, user)
	g.pass(now + 55001)
	g.count(gameRestores, bson.M{}, 0)
	g.count(gameResults, bson.M{}, 3)
	for _, key := range []string{mods, mods + ":ids", mods + ":logins", mods + ":mapping"} {
		g.ttl(key, 2*time.Hour)
	}
	for suffix, value := range map[string]string{":ids": "176", ":logins": "bob"} {
		members, err := g.Redis.SMembers(g.ctx, mods+suffix).Result()
		g.check(err)
		g.require(len(members) == 1 && members[0] == value, "wrong restored moderator set "+suffix)
	}
	cached, err := g.Redis.HGet(g.ctx, mods+":mapping", "bob").Result()
	g.check(err)
	g.require(cached == "176", "wrong restored moderator mapping")
	raw, err := g.Redis.Get(g.ctx, mods).Bytes()
	g.check(err)
	var list struct {
		IDs, Logins, DisplayNames []string
		Data                      []struct {
			ID string `json:"user_id"`
		}
	}
	g.require(json.Unmarshal(raw, &list) == nil && len(list.IDs) == 1 && list.IDs[0] == "176" && len(list.Logins) == 1 && list.Logins[0] == "bob" && len(list.DisplayNames) == 1 && list.DisplayNames[0] == "Bob" && len(list.Data) == 1 && list.Data[0].ID == "176", "wrong restored moderator JSON")
}
