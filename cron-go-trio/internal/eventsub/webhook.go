package eventsub

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const endpoint = "eventsub/subscriptions"
const callback = "https://subscriptions.domdimabot.com/eventsub"

type helix interface {
	AppCredential(context.Context) (twitch.Credential, error)
	Account(context.Context, string) (*twitch.Account, error)
	StreamerCredential(context.Context, string, twitch.Secret) (twitch.Credential, error)
	Helix(context.Context, twitch.Credential, twitch.Request) (*twitch.Response, error)
}

type page struct {
	Data       []bson.M
	Error      any
	Pagination struct{ Cursor string }
}

func (p *pass) list(ctx context.Context) ([]bson.M, error) {
	app, err := p.tw.AppCredential(ctx)
	if err != nil || app.ClientID == "" || app.Token == "" {
		return nil, errors.New("Unable to list EventSub subscriptions without an app token and client ID")
	}
	seen := map[string]bool{}
	cursor := ""
	var all []bson.M
	for range 1000 {
		if err := p.guard(ctx); err != nil {
			return nil, err
		}
		query := "first=100"
		if cursor != "" {
			query += "&after=" + url.QueryEscape(cursor)
		}
		res, err := p.tw.Helix(ctx, app, twitch.Request{Path: endpoint, RawQuery: query, Timeout: 30 * time.Second})
		if err != nil {
			return nil, errors.New("Failed to list Twitch EventSub subscriptions")
		}
		var body page
		if !res.OK() || res.Decode(&body) != nil || doc.Truthy(body.Error) || body.Data == nil {
			return nil, fmt.Errorf("Incomplete Twitch EventSub subscription listing (HTTP %d)", res.Status)
		}
		for _, row := range body.Data {
			if doc.String(row, "id") == "" {
				return nil, errors.New("Invalid Twitch EventSub subscription id")
			}
		}
		all = append(all, body.Data...)
		cursor = body.Pagination.Cursor
		if cursor == "" {
			return all, nil
		}
		if seen[cursor] {
			return nil, errors.New("EventSub pagination returned a repeated cursor")
		}
		seen[cursor] = true
	}
	return nil, errors.New("EventSub pagination exceeded safety limit")
}

// A provider rejection is an item error. An ambiguous write, invalid response
// or storage failure aborts the pass and requires a fresh authoritative list.
func (p *pass) subscribe(ctx context.Context, id string, t template, cfg bson.M, ignoreExisting bool) (string, error) {
	secret := p.env.Vars.Get("TWITCH_EVENTSUB_SECRET")
	if secret == "" {
		return "TWITCH_EVENTSUB_SECRET is not set", nil
	}
	account, err := p.tw.Account(ctx, id)
	if err != nil || account == nil {
		return "Streamer not found", nil
	}
	condition := t.condition(id)
	if !ignoreExisting {
		existing, err := p.repo.find(ctx, bson.M{"channelID": id, "type": t.kind, "version": t.version})
		if err != nil {
			return "", err
		}
		for _, row := range existing {
			if rowKey(row) == key(t.kind, t.version, condition) && doc.String(row, "id") != "" {
				return "", nil
			}
		}
	}
	if _, err := p.tw.StreamerCredential(ctx, id, ""); err != nil {
		return "Failed to get streamer header", nil
	}
	app, err := p.tw.AppCredential(ctx)
	if err != nil || app.ClientID == "" || app.Token == "" {
		return "An app access token and client ID are required", nil
	}
	if err := p.guard(ctx); err != nil {
		return "", err
	}
	body := bson.M{"type": t.kind, "version": t.version, "condition": condition,
		"transport": bson.M{"method": "webhook", "callback": callback, "secret": secret}}
	res, err := p.tw.Helix(ctx, app, twitch.Request{Method: "POST", Path: endpoint, JSON: body, Timeout: 30 * time.Second})
	if err != nil {
		return "", errors.New("EventSub webhook request failed")
	}
	var data page
	if res.Decode(&data) != nil {
		return "", errors.New("Invalid EventSub webhook response")
	}
	if !res.OK() || doc.Truthy(data.Error) || len(data.Data) == 0 || doc.String(data.Data[0], "id") == "" {
		return fmt.Sprintf("Twitch returned HTTP %d", res.Status), nil
	}
	row := data.Data[0]
	if rowKey(row) != key(t.kind, t.version, condition) {
		return "", errors.New("Twitch returned an unexpected EventSub subscription")
	}
	if err := p.guard(ctx); err != nil {
		return "", err
	}
	return "", p.repo.upsert(ctx, payload(row, id, account.Name, cfg))
}

func (p *pass) unsubscribe(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, errors.New("Invalid EventSub subscription id")
	}
	app, err := p.tw.AppCredential(ctx)
	if err != nil || app.ClientID == "" || app.Token == "" {
		return false, nil
	}
	if err := p.guard(ctx); err != nil {
		return false, err
	}
	res, err := p.tw.Helix(ctx, app, twitch.Request{Method: "DELETE", Path: endpoint, Query: url.Values{"id": {id}}, Timeout: 30 * time.Second})
	if err != nil {
		return false, errors.New("EventSub unsubscription request failed")
	}
	if res.Status != 204 && res.Status != 404 {
		var data map[string]any
		if res.Decode(&data) != nil {
			return false, errors.New("Invalid EventSub unsubscription response")
		}
		return false, nil
	}
	if err := p.guard(ctx); err != nil {
		return false, err
	}
	_, err = p.repo.remove(ctx, bson.M{"id": id}, false)
	return err == nil, err
}
