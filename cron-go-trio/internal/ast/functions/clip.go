package functions

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func registerClip(r *ast.Registry, d Deps) error {
	if d.Rand == nil {
		d.Rand = rand.IntN
	}
	return twitchRegister(r, clipCatalog, func(c *ast.Call) (ast.Value, error) {
		if c.Name == "show.clip" {
			clipShow(c, d)
			return "", nil
		}
		params := clipParams(c.Exec.BroadcasterID, channelRaw(c))
		resp := twitchRequest(c, d, twitch.RoleBot, "POST", "clips", params, nil)
		if id := doc.String(resp.first(), "id"); resp.status == 202 && id != "" {
			return "https://clips.twitch.tv/" + id, nil
		}
		return "", nil
	})
}

func clipParams(id, title string) url.Values {
	params := url.Values{"broadcaster_id": {id}}
	tokens := strings.FieldsFunc(title, doc.IsJSSpace)
	if len(tokens) == 0 {
		return params
	}
	if duration := ast.StringToNumber(tokens[0]); !math.IsNaN(duration) {
		if duration < 5 || duration > 60 {
			duration = 30
		}
		params.Set("duration", doc.FormatNumber(duration))
		title = strings.Join(tokens[1:], " ")
	}
	if title != "" {
		params.Set("title", title)
	}
	return params
}

func clipList(c *ast.Call, d Deps, client *redis.Client, id string) []any {
	key := "twitch:" + id + ":clips"
	b, err := client.Get(c.Ctx, key).Bytes()
	if err == nil && len(b) > 0 {
		var list []any
		if json.Unmarshal(b, &list) != nil {
			return nil
		}
		return list
	}
	if err != nil && err != redis.Nil {
		return nil
	}
	result := twitchRequest(c, d, twitch.RoleApp, "GET", "clips", url.Values{"broadcaster_id": {id}, "first": {"50"}}, nil)
	if result.problem != "" || result.data == nil {
		return nil
	}
	b, err = doc.Marshal(result.data)
	if err != nil || client.Set(c.Ctx, key, b, 5*time.Hour).Err() != nil {
		return nil
	}
	return result.data
}

func clipEligible(list []any, shown []string) []any {
	seen := make(map[string]bool, len(shown))
	for _, id := range shown {
		seen[id] = true
	}
	var eligible []any
	for _, row := range list {
		if id := doc.String(row, "id"); id != "" && !seen[id] {
			eligible = append(eligible, row)
		}
	}
	return eligible
}

func clipPick(c *ast.Call, d Deps, client *redis.Client, key string, list []any) bson.M {
	eligible := list
	if seen, err := client.SMembers(c.Ctx, key).Result(); err == nil {
		if fresh := clipEligible(list, seen); len(fresh) > 0 {
			eligible = fresh
		} else {
			client.Del(c.Ctx, key)
		}
	}
	if seen, err := client.SMembers(c.Ctx, key).Result(); err == nil {
		for attempt := range 2 {
			row := eligible[d.Rand(len(eligible))]
			id := doc.String(row, "id")
			if id != "" && (!slices.Contains(seen, id) || attempt == 1) {
				return doc.Map(row)
			}
		}
	}
	return doc.Map(list[d.Rand(len(list))])
}

func clipShow(c *ast.Call, d Deps) {
	user := twitchTarget(c, d)
	id := doc.String(user, "id")
	if id == "" {
		return
	}
	client, err := cache(c, d)
	if err != nil {
		return
	}
	channel := twitchTargetChannel(c, d)
	list := clipList(c, d, client, id)
	if channel == nil || len(list) == 0 {
		return
	}
	color := twitchRequest(c, d, twitch.RoleApp, "GET", "chat/color", url.Values{"user_id": {id}}, nil)
	shade := doc.String(color.first(), "color")
	if shade == "" {
		return
	}
	shown := "twitch:" + id + ":clips:shown"
	selected := clipPick(c, d, client, shown, list)
	if !doc.Truthy(selected["duration"]) || !doc.Truthy(selected["url"]) {
		return
	}
	game := twitchRequest(c, d, twitch.RoleApp, "GET", "games", url.Values{"id": {doc.String(selected, "game_id")}}, nil)
	name := doc.String(game.first(), "name")
	if name == "" {
		name = "Unknown Game"
	}
	key := "twitch:" + c.Exec.BroadcasterID + ":"
	if client.Exists(c.Ctx, key+"clips:connected").Val() != 1 {
		return
	}
	if clip := doc.String(selected, "id"); clip != "" {
		if client.SAdd(c.Ctx, shown, clip).Err() == nil {
			client.Expire(c.Ctx, shown, 24*time.Hour)
		}
	}
	clipID := ""
	for range 6 {
		clipID += string("0123456789ABCDEF"[d.Rand(16)])
	}
	if client.Exists(c.Ctx, key+"clips:connected").Val() != 1 {
		return
	}
	queue := key + "clips:queue"
	n, err := client.ZCard(c.Ctx, queue).Result()
	if err != nil {
		return
	}
	processing, err := client.Exists(c.Ctx, key+"clip:processing").Result()
	if err != nil {
		return
	}
	timestamp := d.Env.Clock.Now().UnixMilli()
	b, err := doc.Marshal(bson.M{"clipID": clipID, "streamerLogin": user["login"], "duration": selected["duration"], "clipUrl": selected["url"], "title": channel["title"], "game": name, "streamer": user["display_name"], "profileImage": user["profile_image_url"], "description": user["description"], "streamerColor": shade, "timestamp": timestamp})
	if err != nil || client.Set(c.Ctx, queue+":data:"+clipID, b, 0).Err() != nil {
		return
	}
	if client.ZAdd(c.Ctx, queue, redis.Z{Member: clipID, Score: float64(timestamp)}).Err() != nil {
		return
	}
	if n == 0 || processing == 0 {
		client.Publish(c.Ctx, key+"clip:request", b)
	}
}
