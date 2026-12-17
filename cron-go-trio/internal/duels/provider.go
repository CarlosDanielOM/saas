package duels

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
)

type provider struct {
	tw    *twitch.Client
	redis core.Redis
}

func (p provider) editor(ctx context.Context, id, login string) (bool, error) {
	client, err := p.redis.Client(ctx, "duel-timeout")
	if err != nil {
		return false, err
	}
	if login == "" {
		return false, nil
	}
	return client.SIsMember(ctx, "twitch:"+id+":editors", strings.ToLower(login)).Result()
}

var internalError = errors.New("Internal server error")

func providerFailure(resp *twitch.Response, fallback string) error {
	if problem, err := resp.Problem(); err == nil && problem.Message != "" {
		return errors.New(problem.Message)
	}
	if fallback == "" {
		fallback = http.StatusText(resp.Status)
	}
	if fallback == "" {
		return internalError
	}
	return errors.New(fallback)
}

type user struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Name  string `json:"display_name"`
}

func (p provider) user(ctx context.Context, by, value string) (user, error) {
	cred, err := p.tw.AppCredential(ctx)
	if err != nil {
		return user{}, internalError
	}
	resp, err := p.tw.Helix(ctx, cred, twitch.Request{Path: "users", Query: url.Values{by: {value}}})
	if err != nil {
		return user{}, internalError
	}
	var data struct {
		Data  []user
		Error string
	}
	if resp.Decode(&data) != nil {
		return user{}, internalError
	}
	if !resp.OK() || data.Error != "" {
		return user{}, providerFailure(resp, "")
	}
	if len(data.Data) == 0 || data.Data[0].ID == "" {
		return user{}, errors.New("User not found")
	}
	return data.Data[0], nil
}

func (p provider) lookup(ctx context.Context, login string) (string, error) {
	info, err := p.user(ctx, "login", login)
	return info.ID, err
}

func (p provider) roleRequest(ctx context.Context, id, uid, method string) (*twitch.Response, error) {
	cred, err := p.tw.StreamerCredential(ctx, id, "")
	if err != nil {
		return nil, err
	}
	resp, err := p.tw.Helix(ctx, cred, twitch.Request{Path: "moderation/moderators", Method: method, Query: url.Values{"broadcaster_id": {id}, "user_id": {uid}}})
	if err != nil {
		return nil, internalError
	}
	return resp, nil
}

func (p provider) moderator(ctx context.Context, id, uid string) (bool, error) {
	if _, err := p.redis.Client(ctx, "getChannelModerators"); err != nil {
		return false, internalError
	}
	resp, err := p.roleRequest(ctx, id, uid, http.MethodGet)
	if err != nil {
		return false, err
	}
	var data struct {
		Data []struct {
			ID string `json:"user_id"`
		}
		Error string
	}
	if resp.Decode(&data) != nil {
		return false, internalError
	}
	if !resp.OK() || data.Error != "" {
		return false, providerFailure(resp, "")
	}
	if data.Data == nil {
		return false, internalError
	}
	for _, u := range data.Data {
		if u.ID == uid {
			return true, nil
		}
	}
	return false, nil
}

func (p provider) remove(ctx context.Context, id, uid string) error {
	result := p.tw.RemoveChannelModerator(ctx, id, uid)
	if result.Error {
		return errors.New(result.Message)
	}
	return nil
}

func (p provider) ban(ctx context.Context, id, uid string, seconds int) error {
	cred, err := p.tw.ModeratorCredential(ctx, id, twitch.BotAccountID)
	if err != nil {
		return err
	}
	// Never retry an ambiguous POST. The bot account owns this credential.
	resp, err := p.tw.Helix(ctx, cred, twitch.Request{Method: http.MethodPost, Path: "moderation/bans",
		Query: url.Values{"broadcaster_id": {id}, "moderator_id": {twitch.BotAccountID}},
		JSON:  map[string]any{"data": map[string]any{"user_id": uid, "duration": seconds, "reason": "Duel"}}})
	if err != nil {
		return internalError
	}
	problem, _ := resp.Problem()
	if !resp.OK() || problem.Error != "" {
		return providerFailure(resp, "")
	}
	return nil
}

func (p provider) add(ctx context.Context, id, uid string) error {
	resp, err := p.roleRequest(ctx, id, uid, http.MethodPost)
	if err != nil {
		return err
	}
	if resp.Status != http.StatusNoContent {
		return providerFailure(resp, "Failed to add moderator")
	}
	u, err := p.user(ctx, "id", uid)
	if err != nil {
		return nil
	} // the role is restored; its profile is optional
	client, err := p.redis.Client(ctx, "addModerator")
	if err != nil {
		return err
	}
	key := "twitch:" + id + ":moderators"
	raw, err := client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil || raw == "" {
		return err
	}
	updated, err := addCached(raw, u)
	if err != nil {
		return err
	}
	const ttl = 7200 * time.Second
	_, err = client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Set(ctx, key, updated, ttl)
		pipe.SAdd(ctx, key+":ids", u.ID)
		pipe.Expire(ctx, key+":ids", ttl)
		pipe.SAdd(ctx, key+":logins", u.Login)
		pipe.Expire(ctx, key+":logins", ttl)
		pipe.HSet(ctx, key+":mapping", u.Login, u.ID)
		pipe.Expire(ctx, key+":mapping", ttl)
		return nil
	})
	return err
}

func addCached(raw string, u user) ([]byte, error) {
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil, err
	}
	for key, value := range map[string]any{"data": map[string]any{"user_id": u.ID, "user_login": u.Login, "user_name": u.Name}, "ids": u.ID, "logins": u.Login, "displayNames": u.Name} {
		list, ok := data[key].([]any)
		if !ok {
			return nil, internalError
		}
		data[key] = append(list, value)
	}
	return doc.Marshal(data)
}
