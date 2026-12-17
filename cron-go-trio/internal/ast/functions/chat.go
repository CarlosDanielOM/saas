package functions

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

func registerChat(r *ast.Registry, d Deps) error {
	announce := func(c *ast.Call) (ast.Value, error) { return chatAnnounce(c, d.Twitch), nil }
	meta := ast.Metadata{
		Description: "Sends a Twitch announcement. Optional first word selects blue, green, orange, purple or primary; default primary. Message must be 1-500 characters. Returns the message for normal delivery if the announcement fails.",
		Syntax:      "announce [color] message", Category: "chat",
		Examples:     []string{"announce Welcome everyone!", "announce purple Five minutes left!"},
		MinUserLevel: 7, Keywords: []string{"announcement", "announce", "anuncio"},
	}
	if err := r.Register("announce", announce, &meta); err != nil {
		return err
	}
	meta.AliasOf = "announce"
	if err := r.Register("announcement", announce, &meta); err != nil {
		return err
	}
	if err := r.Register("shoutout", func(c *ast.Call) (ast.Value, error) {
		// Share the per-run target lookup with twitch.channel and show.clip.
		if id := doc.String(twitchTarget(c, d), "id"); id != "" {
			chatShoutout(c, d.Twitch, id)
		}
		return "", nil
	}, &ast.Metadata{
		Description: "Sends only a native Twitch shoutout to the target login (optional @). Missing or invalid targets do nothing.", Syntax: "shoutout target", Category: "chat",
		Examples: []string{"shoutout streamer"}, MinUserLevel: 7, Keywords: []string{"shoutout", "twitch shoutout", "recomendar canal"},
	}); err != nil {
		return err
	}
	if err := r.Register("chat.announcement", announce, &meta); err != nil {
		return err
	}
	return r.Register("chat.send", func(c *ast.Call) (ast.Value, error) {
		message := ast.Trim(c.Arg(0))
		if message == "" {
			return "", nil
		}
		// The composed sender owns the activity row, including refused sends.
		result, err := d.Chat.Send(c.Ctx, c.Exec.BroadcasterID, message, ast.ChatDelivery{})
		if err != nil {
			return "chat.send: Error sending Twitch chat message", nil
		}
		if result.Error {
			return "chat.send: " + result.Message, nil
		}
		return "", nil
	}, &ast.Metadata{
		Description: "Sends a message to chat as the bot.", Syntax: "chat.send message", Category: "chat",
		Examples: []string{"chat.send Hello everyone!"}, Keywords: []string{"send message", "say", "enviar mensaje", "decir en chat", "hablar"},
	})
}

type chatHelix interface {
	ModeratorCredential(context.Context, string, string) (twitch.Credential, error)
	BotCredential(context.Context) (twitch.Credential, error)
	Helix(context.Context, twitch.Credential, twitch.Request) (*twitch.Response, error)
}

func chatAnnounce(c *ast.Call, tw chatHelix) string {
	message := ast.Trim(c.Joined(" "))
	color := "primary"
	first := message
	if i := strings.IndexFunc(message, ast.IsSpace); i >= 0 {
		first = message[:i]
	}
	switch word := ast.Lower(first); word {
	case "blue", "green", "orange", "purple", "primary":
		color = word
		message = ast.Trim(message[len(first):])
	}
	if message == "" {
		return "Usage: $(announce [blue|green|orange|purple|primary] message)"
	}
	if doc.RuneCount(message) > 500 {
		return "announce: message must be at most 500 characters"
	}
	channel := c.Exec.BroadcasterID
	cred, err := tw.ModeratorCredential(c.Ctx, channel, twitch.BotAccountID)
	if err != nil {
		return message
	}
	// Twitch must acknowledge with 204. Never retry a potentially accepted
	// POST. Failure returns the original text to ordinary AST delivery.
	response, err := tw.Helix(c.Ctx, cred, twitch.Request{
		Method: http.MethodPost, Path: "chat/announcements", Operation: "sendAnnouncement",
		Query: url.Values{"broadcaster_id": {channel}, "moderator_id": {twitch.BotAccountID}},
		JSON:  map[string]string{"message": message, "color": color},
	})
	if err != nil || response.Status != http.StatusNoContent {
		return message
	}
	return ""
}

func chatShoutout(c *ast.Call, tw chatHelix, target string) {
	cred, err := tw.BotCredential(c.Ctx)
	if err != nil {
		return
	}
	// A native shoutout is best effort. Failure must not stop subsequent clips.
	_, _ = tw.Helix(c.Ctx, cred, twitch.Request{
		Method: http.MethodPost, Path: "chat/shoutouts", Operation: "sendShoutout",
		Query: url.Values{"from_broadcaster_id": {c.Exec.BroadcasterID}, "to_broadcaster_id": {target}, "moderator_id": {twitch.BotAccountID}},
	})
}
