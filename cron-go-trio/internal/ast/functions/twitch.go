package functions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func twitchRegister(r *ast.Registry, entries []twitchEntry, h ast.Handler) error {
	for _, e := range entries {
		if err := r.Register(e.name, h, &e.meta); err != nil {
			return err
		}
	}
	return nil
}

// Most command endpoints take one attempt, including writes. Only followage
// uses the streamer 401 refresh loop.
type twitchResult struct {
	data    []any
	total   any
	status  int
	problem string
}

func (r twitchResult) first() bson.M {
	if r.problem != "" || len(r.data) == 0 {
		return nil
	}
	return doc.Map(r.data[0])
}

const twitchInternal = "Internal server error"

func twitchRequest(c *ast.Call, d Deps, role twitch.Role, method, path string, q url.Values, body any) twitchResult {
	var cred twitch.Credential
	var err error
	switch role {
	case twitch.RoleApp:
		cred, err = d.Twitch.AppCredential(c.Ctx)
	case twitch.RoleBot:
		if path == "chat/chatters" {
			cred, err = d.Twitch.ModeratorCredential(c.Ctx, c.Exec.BroadcasterID, twitch.BotAccountID)
		} else {
			cred, err = d.Twitch.BotCredential(c.Ctx)
		}
	case twitch.RoleStreamer:
		cred, err = d.Twitch.StreamerCredential(c.Ctx, c.Exec.BroadcasterID, "")
	default:
		return twitchResult{problem: twitchInternal}
	}
	if err != nil {
		var auth *twitch.AuthError
		if role != twitch.RoleApp && errors.As(err, &auth) {
			return twitchResult{problem: auth.Message, status: 403}
		}
		return twitchResult{problem: twitchInternal}
	}
	resp, err := d.Twitch.Helix(c.Ctx, cred, twitch.Request{Method: method, Path: path, Query: q, JSON: body, Worker: "ast_parser", Operation: c.Name})
	if err != nil {
		return twitchResult{problem: twitchInternal}
	}
	return twitchDecode(resp)
}

func twitchDecode(resp *twitch.Response) twitchResult {
	r := twitchResult{status: resp.Status}
	if resp.Status == 204 {
		return r
	}
	var data map[string]any
	if resp.Decode(&data) != nil {
		r.problem = twitchInternal
		return r
	}
	if !resp.OK() || doc.Truthy(data["error"]) || doc.Int(data, "status") >= 400 {
		r.problem = cmp.Or(doc.String(data, "message"), twitchInternal)
		return r
	}
	r.data = doc.Array(data, "data")
	r.total = data["total"]
	return r
}

func twitchUser(c *ast.Call, d Deps, login string) bson.M {
	return twitchRequest(c, d, twitch.RoleApp, "GET", "users", url.Values{"login": {login}}, nil).first()
}

var twitchTargetPattern = regexp.MustCompile("^[a-z0-9_]{1,25}$")

func twitchTarget(c *ast.Call, d Deps) bson.M {
	login := ast.Lower(strings.TrimPrefix(ast.Trim(textArg(c, 0)), "@"))
	if !twitchTargetPattern.MatchString(login) {
		return nil
	}
	user, _ := c.Exec.SharedRead(c.Ctx, "shoutout:user:"+login, func(context.Context) (any, error) {
		return twitchUser(c, d, login), nil
	})
	if doc.String(user, "id") == "" {
		return nil
	}
	return doc.Map(user)
}

func twitchTargetChannel(c *ast.Call, d Deps) bson.M {
	id := doc.String(twitchTarget(c, d), "id")
	if id == "" {
		return nil
	}
	info, _ := c.Exec.SharedRead(c.Ctx, "shoutout:channel:"+id, func(context.Context) (any, error) {
		data, _ := twitchInformation(c, d, id, true)
		return data, nil
	})
	return doc.Map(info)
}

func twitchInformation(c *ast.Call, d Deps, id string, save bool) (bson.M, string) {
	key := "channel:data:" + id
	client, err := cache(c, d)
	if err != nil {
		return nil, twitchInternal
	}
	if b, err := client.Get(c.Ctx, key).Bytes(); err == nil && len(b) > 0 {
		var data bson.M
		if json.Unmarshal(b, &data) != nil {
			return nil, twitchInternal
		}
		return data, ""
	} else if err != nil && !errors.Is(err, redis.Nil) {
		return nil, twitchInternal
	}
	r := twitchRequest(c, d, twitch.RoleApp, "GET", "channels", url.Values{"broadcaster_id": {id}}, nil)
	if r.problem != "" {
		return nil, r.problem
	}
	data := r.first()
	if save {
		b, err := doc.Marshal(data)
		if data == nil || err != nil || client.Set(c.Ctx, key, b, 3*time.Hour).Err() != nil {
			return nil, twitchInternal
		}
	}
	return data, ""
}

func twitchStreamerName(c *ast.Call, d Deps) (string, bool, error) {
	if s := c.Exec.Streamer; s != nil {
		return s.Name, true, nil
	}
	s, err := d.Twitch.Account(c.Ctx, c.Exec.BroadcasterID)
	if err != nil || s == nil {
		return "", false, c.Ctx.Err()
	}
	return s.Name, true, nil
}

func registerTwitch(r *ast.Registry, d Deps) error {
	return twitchRegister(r, twitchCatalog, func(c *ast.Call) (ast.Value, error) {
		id := c.Exec.BroadcasterID
		extra := c.Exec.ExtraContext
		q := url.Values{"broadcaster_id": {id}}
		field := map[string]string{"twitch.game": "game_name", "twitch.channel": "broadcaster_name", "twitch.login": "broadcaster_login"}[c.Name]
		if len(c.Args) > 0 && field != "" {
			return doc.String(twitchTargetChannel(c, d), field), nil
		}
		switch c.Name {
		case "twitch.live":
			result := twitchRequest(c, d, twitch.RoleApp, "GET", "streams", url.Values{"user_id": {id}}, nil)
			return result.problem == "" && len(result.data) > 0, nil
		case "twitch.subs", "twitch.follows":
			path, label := "subscriptions", "subscribers"
			if c.Name == "twitch.follows" {
				path, label = "channels/followers", "followers"
			}
			result := twitchRequest(c, d, twitch.RoleStreamer, "GET", path, q, nil)
			if result.problem != "" {
				return "Error fetching " + label + ": " + result.problem, nil
			}
			if !doc.Truthy(result.total) {
				return "0", nil
			}
			return ast.JSString(result.total), nil
		case "twitch.title", "twitch.game":
			label, fallback := "game", "No game set"
			if c.Name == "twitch.title" {
				field, label, fallback = "title", "channel title", "No title set"
			} else if doc.Truthy(extra["game"]) {
				return ast.JSString(extra["game"]), nil
			}
			data, problem := twitchInformation(c, d, id, false)
			if problem != "" {
				return "Error fetching " + label + ": " + problem, nil
			}
			return cmp.Or(doc.String(data, field), fallback), nil
		case "twitch.viewers":
			if v, ok := extra["viewers"]; ok {
				if v == nil {
					return "null", nil
				}
				return ast.JSString(v), nil
			}
			q.Set("moderator_id", twitch.BotAccountID)
			result := twitchRequest(c, d, twitch.RoleBot, "GET", "chat/chatters", q, nil)
			if result.problem != "" {
				return result.problem, nil
			}
			return strconv.Itoa(len(result.data)), nil
		case "twitch.channel":
			if v := extra["broadcasterName"]; doc.Truthy(v) {
				return ast.JSString(v), nil
			}
			if name, ok, err := twitchStreamerName(c, d); ok || err != nil {
				return cmp.Or(name, "Unknown"), err
			}
			data, problem := twitchInformation(c, d, id, true)
			if problem != "" {
				return "Streamer with provided ID does not exist", nil
			}
			return cmp.Or(doc.String(data, field), "Unknown"), nil
		default:
			if v := extra["broadcasterLogin"]; doc.Truthy(v) {
				return ast.JSString(v), nil
			}
			data, _ := twitchInformation(c, d, id, true)
			if login := doc.String(data, field); login != "" {
				return login, nil
			}
			name, _, err := twitchStreamerName(c, d)
			return ast.Lower(cmp.Or(name, "unknown")), err
		}
	})
}
