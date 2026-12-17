package functions

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func registerUser(r *ast.Registry, d Deps) error {
	if err := registerBuiltin(r, "user", userName); err != nil {
		return err
	}
	if err := registerBuiltin(r, "touser", userTarget); err != nil {
		return err
	}
	return registerBuiltin(r, "randomuser", func(c *ast.Call) (ast.Value, error) { return userRandom(c, d) })
}

func userDisplay(ec *ast.ExecutionContext) string {
	for _, v := range []any{ec.EventData["chatter_user_name"], ec.EventData["chatter_user_login"], ec.ExtraContext["userName"], ec.ExtraContext["userLogin"], ec.UserDisplayName, ec.UserLogin} {
		if doc.Truthy(v) {
			return ast.JSString(v)
		}
	}
	return ""
}

func userName(c *ast.Call) (ast.Value, error) {
	name := userDisplay(c.Exec)
	tokens := ast.SplitSpace(ast.Lower(join(c, 0)))
	if len(tokens) < 2 || tokens[0] != "ignore" {
		return name, nil
	}
	symbols, numbers := false, false
	for _, token := range tokens[1:] {
		switch token {
		case "symbols":
			symbols = true
		case "numbers":
			numbers = true
		default:
			return name, nil
		}
	}
	usable := false
	filtered := strings.Map(func(ch rune) rune {
		numeric := unicode.IsNumber(ch)
		if numbers && numeric {
			return -1
		}
		if unicode.IsLetter(ch) || numeric {
			usable = true
		} else if symbols && !unicode.IsMark(ch) {
			return -1
		}
		return ch
	}, name)
	if !usable {
		return "viewer", nil
	}
	return filtered, nil
}

var userEscape = strings.NewReplacer("$", "\\$", "%", "\\%", "*", "\\*")

func userTarget(c *ast.Call) (ast.Value, error) {
	target := arg(c, 0)
	if !argumentTruthy(target) {
		target = c.Exec.Argument
	}
	if !argumentTruthy(target) {
		return userDisplay(c.Exec), nil
	}
	if s, ok := target.(string); ok {
		return userEscape.Replace(s), nil
	}
	return ast.JSString(target), nil
}

type userChatter struct {
	Login   string `json:"user_login"`
	Display string `json:"user_name"`
}

func userChatters(ctx context.Context, client *twitch.Client, channel string) ([]userChatter, string) {
	const failure = "Internal server error"
	credential, err := client.ModeratorCredential(ctx, channel, channel)
	if err != nil {
		var auth *twitch.AuthError
		if errors.As(err, &auth) {
			return nil, auth.Message
		}
		return nil, failure
	}
	res, err := client.Helix(ctx, credential, twitch.Request{Path: "chat/chatters", Query: url.Values{"broadcaster_id": {channel}, "moderator_id": {twitch.BotAccountID}}, Operation: "getChatters"})
	if err != nil {
		return nil, failure
	}
	var body struct {
		Data           []userChatter
		Error, Message string
	}
	if res.Decode(&body) != nil {
		return nil, failure
	}
	if body.Error != "" || !res.OK() {
		if body.Message != "" {
			return nil, body.Message
		}
		return nil, failure
	}
	return body.Data, ""
}

func userRandom(c *ast.Call, d Deps) (ast.Value, error) {
	tokens := strings.FieldsFunc(ast.Lower(join(c, 0)), func(ch rune) bool { return ch == ',' || ast.IsSpace(ch) })
	excluded := map[string]bool{}
	if i := slices.Index(tokens, "ignore"); i >= 0 {
		for _, token := range tokens[i+1:] {
			excluded[strings.TrimPrefix(token, "@")] = true
		}
		tokens = tokens[:i]
	}
	ec := c.Exec
	if !slices.Contains(tokens, "local") {
		blacklist, err := ec.Run.RandomUsers.Blacklist(c.Ctx, func(ctx context.Context) ([]string, error) {
			db, err := database(c, d)
			if err != nil {
				return nil, err
			}
			var row struct {
				Blacklist []string `bson:"blacklist"`
			}
			err = db.Collection("random_user_settings").FindOne(ctx, bson.M{"channelID": ec.BroadcasterID}, options.FindOne().SetProjection(bson.M{"blacklist": 1})).Decode(&row)
			if errors.Is(err, mongo.ErrNoDocuments) {
				return nil, nil
			}
			return row.Blacklist, err
		})
		if err != nil {
			return "<unable to load randomuser blacklist>", nil
		}
		for _, name := range blacklist {
			excluded[ast.Lower(name)] = true
		}
	}
	chatters, msg := userChatters(c.Ctx, d.Twitch, ec.BroadcasterID)
	if msg != "" {
		return msg, nil
	}
	return userPick(ec, chatters, excluded, slices.Contains(tokens, "unique"), d.Rand), nil
}

func userPick(ec *ast.ExecutionContext, chatters []userChatter, excluded map[string]bool, unique bool, random func(int) int) string {
	if len(chatters) == 0 && !unique && len(excluded) == 0 {
		if fallback := userDisplay(ec); fallback != "" {
			return fallback
		}
		return "Unknown"
	}
	var eligible []userChatter
	for _, chatter := range chatters {
		login, display := ast.Lower(chatter.Login), ast.Lower(chatter.Display)
		id := login
		if id == "" {
			id = display
		}
		if id == "" || excluded[login] || excluded[display] || unique && ec.Run.RandomUsers.Selected(id) {
			continue
		}
		eligible = append(eligible, chatter)
	}
	for len(eligible) > 0 {
		i := random(len(eligible))
		chosen := eligible[i]
		id := chosen.Login
		if id == "" {
			id = chosen.Display
		}
		if ec.Run.RandomUsers.Select(ast.Lower(id)) || !unique {
			if chosen.Display != "" {
				return chosen.Display
			}
			return chosen.Login
		}
		eligible = slices.Delete(eligible, i, i+1)
	}
	return "<no eligible chatters>"
}
