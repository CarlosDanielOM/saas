package functions

import (
	"cmp"
	"net/url"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func channelRaw(c *ast.Call) string {
	if len(c.Args) == 0 {
		return ast.Trim(c.Exec.Argument)
	}
	parts := make([]string, len(c.Args))
	for i, v := range c.Args {
		parts[i] = ast.JSString(v)
	}
	return ast.Trim(strings.Join(parts, " "))
}

func registerChannel(r *ast.Registry, d Deps) error {
	return twitchRegister(r, channelCatalog, func(c *ast.Call) (ast.Value, error) {
		raw := channelRaw(c)
		id := c.Exec.BroadcasterID
		q := url.Values{"broadcaster_id": {id}}
		var confirmation string
		switch c.Name {
		case "ad", "ad.time":
			if v := c.Exec.EventData["duration_seconds"]; doc.Truthy(v) {
				return cmp.Or(ast.JSString(v), "0"), nil
			}
			return "0", nil
		case "ai":
			return channelAI(c, d, raw)
		case "raid":
			words := strings.FieldsFunc(raw, doc.IsJSSpace)
			if len(words) == 0 {
				return "", nil
			}
			login := ast.Lower(strings.TrimPrefix(words[0], "@"))
			if login == "" {
				return "", nil
			}
			target := doc.String(twitchUser(c, d, login), "id")
			if target == "" {
				account, err := d.Twitch.Account(c.Ctx, login)
				if err != nil || account == nil || account.ID == "" {
					return "User not found", nil
				}
				target = account.ID
			}
			result := twitchRequest(c, d, twitch.RoleStreamer, "POST", "raids", url.Values{"from_broadcaster_id": {id}, "to_broadcaster_id": {target}}, nil)
			return result.problem, nil
		case "unraid":
			result := twitchRequest(c, d, twitch.RoleStreamer, "DELETE", "raids", q, nil)
			if result.status != 204 {
				return "Error cancelling raid: " + cmp.Or(result.problem, twitchInternal), nil
			}
			confirmation = "Raid cancelled!"
		case "set.title", "set.game":
			body := bson.M{}
			if c.Name == "set.title" {
				if raw == "" {
					return "Usage: $(set.title new title)", nil
				}
				body["title"] = raw
				confirmation = "Title updated to: " + raw
			} else {
				if raw == "" {
					return "Usage: $(set.game game name)", nil
				}
				game, problem := channelSearch(c, d, raw)
				if problem != "" {
					return "Error finding game: " + problem, nil
				}
				body["game_id"] = game.id
				confirmation = "Game updated to: " + game.name
			}
			result := twitchRequest(c, d, twitch.RoleStreamer, "PATCH", "channels", q, body)
			if result.status != 204 {
				return "Error setting " + strings.TrimPrefix(c.Name, "set.") + ": " + cmp.Or(result.problem, twitchInternal), nil
			}
		case "set.voice":
			if raw == "" {
				return "Usage: $(set.voice voice_name)", nil
			}
			label, err := channelSetVoice(c, d, raw)
			if err != nil {
				return "Error: Unable to change the TTS voice right now.", nil
			}
			if label == "" {
				return "Error: Voice \"" + raw + "\" is not on this account. Choose one of the four default voices or a saved favorite.", nil
			}
			confirmation = "TTS voice changed to " + label + "."
		default:
			return channelInteraction(c, d, raw), nil
		}
		_, _ = d.Chat.Send(c.Ctx, id, confirmation, ast.ChatDelivery{})
		return "", nil
	})
}
