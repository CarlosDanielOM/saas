package defense

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

func (s *service) execute(ctx context.Context, a M) response {
	channel := str(a["channelID"])
	if a["kind"] != "ban" {
		return s.chat(ctx, channel, str(a["message"]))
	}
	return s.ban(ctx, a, twitch.New(s.env))
}

type moderator interface {
	BotCredential(context.Context) (twitch.Credential, error)
	Helix(context.Context, twitch.Credential, twitch.Request) (*twitch.Response, error)
}

func (s *service) ban(ctx context.Context, a M, client moderator) response {
	channel := str(a["channelID"])
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	internal := response{failed: true, message: "Internal server error"}
	credential, err := client.BotCredential(ctx)
	if ctx.Err() != nil {
		return internal
	}
	if err != nil {
		msg := "Failed to get Twitch bot token"
		var auth *twitch.AuthError
		if errors.As(err, &auth) {
			msg = auth.Message
		}
		return response{failed: true, status: 403, message: msg}
	}
	data := M{"user_id": a["followerID"]}
	if reason := str(a["reason"]); reason != "" {
		data["reason"] = reason
	}
	// A transport failure may mean Twitch already applied this action. Only
	// the persisted retry policy may try again, never the Helix 401 helper.
	reply, err := client.Helix(ctx, credential, twitch.Request{Method: http.MethodPost, Path: "moderation/bans",
		Query: url.Values{"broadcaster_id": {channel}, "moderator_id": {twitch.BotAccountID}}, JSON: M{"data": data}})
	if err != nil {
		return internal
	}
	r := response{status: reply.Status, message: "Success"}
	r.limits(reply.Header, s.now())
	var body M
	_ = reply.Decode(&body)
	if !reply.OK() || doc.Truthy(body["error"]) {
		r.failed = true
		r.message = str(body["message"])
		if r.message == "" {
			r.message = http.StatusText(r.status)
		}
		if r.message == "" {
			r.message = "Twitch ban request failed"
		}
	}
	return r
}

func (s *service) chat(ctx context.Context, channel, message string) response {
	result := s.send(ctx, channel, message)
	return response{failed: result.Error, status: result.Status, message: result.Message}
}
