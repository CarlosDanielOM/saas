package functions

import (
	"context"
	"net/url"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/eventsub"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func interactionSubscribed(c *ast.Call, d Deps, types []string) bool {
	db, err := database(c, d)
	if err != nil {
		return false
	}
	var found []string
	err = db.Collection("eventsubs").Distinct(c.Ctx, "type", bson.M{"channelID": c.Exec.BroadcasterID, "type": bson.M{"$in": types}}).Decode(&found)
	return err == nil && len(found) == len(types)
}

const interactionCallback = "https://subscriptions.domdimabot.com/eventsub"
const interactionPath = "eventsub/subscriptions"

func interactionMatches(row bson.M, id, kind string) bool {
	return doc.String(row, "id") != "" && row["type"] == kind && row["version"] == "1" && doc.String(row, "condition.broadcaster_user_id") == id && doc.String(row, "transport.method") == "webhook" && doc.String(row, "transport.callback") == interactionCallback
}

func interactionReady(row bson.M) bool {
	return row["status"] == "enabled" || row["status"] == "webhook_callback_verification_pending"
}

func interactionRemote(c *ast.Call, d Deps, cred twitch.Credential, kind string) ([]bson.M, bool) {
	id := c.Exec.BroadcasterID
	q := url.Values{"first": {"100"}, "user_id": {id}}
	seen := map[string]bool{}
	var remote []bson.M
	for range 1000 {
		resp, err := d.Twitch.Helix(c.Ctx, cred, twitch.Request{Path: interactionPath, Query: q})
		var page struct {
			Data       []bson.M
			Pagination struct{ Cursor string }
			Error      any
		}
		if err != nil || !resp.OK() || resp.Decode(&page) != nil || doc.Truthy(page.Error) || page.Data == nil {
			return nil, false
		}
		remote = append(remote, page.Data...)
		cursor := page.Pagination.Cursor
		if cursor == "" {
			scopes := twitchRequest(c, d, twitch.RoleApp, "GET", "authorization/users", url.Values{"user_id": {id}}, nil)
			for _, user := range scopes.data {
				if doc.String(user, "user_id") != id {
					continue
				}
				for _, grant := range doc.Array(user, "scopes") {
					if grant == "channel:read:"+kind+"s" || grant == "channel:manage:"+kind+"s" {
						return remote, true
					}
				}
			}
			return nil, false
		}
		if seen[cursor] {
			return nil, false
		}
		seen[cursor] = true
		q.Set("after", cursor)
	}
	return nil, false
}

// Repair only the requested channel and kind. Never run global reconciliation
// or replace announcement preferences from an AST read.
func interactionActivate(call *ast.Call, d Deps, kind string, types []string) bool {
	ctx, cancel := context.WithTimeout(call.Ctx, 30*time.Second)
	defer cancel()
	copyCall := *call
	copyCall.Ctx = ctx
	c := &copyCall
	id := c.Exec.BroadcasterID
	db, err := database(c, d)
	if err != nil {
		return false
	}
	app, err := d.Twitch.AppCredential(ctx)
	if err != nil {
		return false
	}
	remote, ok := interactionRemote(c, d, app, kind)
	if !ok {
		return false
	}
	account, err := d.Twitch.Account(ctx, id)
	if err != nil || account == nil {
		return false
	}
	for _, name := range types {
		var chosen bson.M
		var stale []string
		for _, row := range remote {
			if !interactionMatches(row, id, name) {
				continue
			}
			if interactionReady(row) {
				chosen = row
				break
			}
			stale = append(stale, doc.String(row, "id"))
		}
		if chosen == nil {
			secret := d.Env.Vars.Get("TWITCH_EVENTSUB_SECRET")
			if secret == "" {
				return false
			}
			if _, err := d.Twitch.StreamerCredential(ctx, id, ""); err != nil {
				return false
			}
			for _, sub := range stale {
				resp, err := d.Twitch.Helix(ctx, app, twitch.Request{Method: "DELETE", Path: interactionPath, Query: url.Values{"id": {sub}}})
				if err != nil || !resp.OK() {
					return false
				}
				if _, err = db.Collection("eventsubs").DeleteOne(ctx, bson.M{"id": sub, "channelID": id}); err != nil {
					return false
				}
			}
			body := bson.M{"type": name, "version": "1", "condition": bson.M{"broadcaster_user_id": id}, "transport": bson.M{"method": "webhook", "callback": interactionCallback, "secret": secret}}
			resp, err := d.Twitch.Helix(ctx, app, twitch.Request{Method: "POST", Path: interactionPath, JSON: body})
			if err != nil {
				return false
			}
			if resp.Status == 409 {
				remote, ok = interactionRemote(c, d, app, kind)
				if !ok {
					return false
				}
				for _, row := range remote {
					if interactionMatches(row, id, name) && interactionReady(row) {
						chosen = row
						break
					}
				}
			} else {
				chosen = twitchDecode(resp).first()
			}
		}
		if !interactionMatches(chosen, id, name) || !interactionReady(chosen) {
			return false
		}
		set := bson.M{"channelID": id, "channel": account.Name}
		for _, k := range []string{"id", "type", "version", "status", "condition", "created_at", "transport"} {
			if value, ok := chosen[k]; ok {
				set[k] = value
			}
		}
		set["cost"] = doc.NumberValue(doc.Float(chosen, "cost"))
		if _, err = db.Collection("eventsubs").UpdateOne(ctx, bson.M{"id": chosen["id"]}, eventsub.UpsertFields(set), options.UpdateOne().SetUpsert(true)); err != nil {
			return false
		}
	}
	return true
}
