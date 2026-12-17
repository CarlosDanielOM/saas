package functions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func registerOverlay(r *ast.Registry, d Deps) error {
	for _, op := range []struct{ action, behavior string }{
		{"skip", "Stops current event playback and advances the queue"},
		{"pause", "Holds new playback while the current event finishes"},
		{"resume", "Continues held playback"},
		{"clear", "Removes pending events while current playback continues"},
	} {
		for _, platform := range []string{"all", "twitch", "kick"} {
			name, scope := "overlay."+op.action, "all event origins"
			if platform != "all" {
				name += "." + platform
				scope = platform + " events only"
			}
			err := r.Register(name, func(c *ast.Call) (ast.Value, error) {
				return overlayControl(c, d, op.action, platform), nil
			}, &ast.Metadata{
				Description: op.behavior + ". Applies to " + scope + " across this owner’s Global Overlay scenes.",
				Syntax:      name, Category: "overlay", Examples: []string{name}, MinUserLevel: 7, PlanTier: ast.PlanFree,
				Destructive: op.action == "skip" || op.action == "clear", Keywords: []string{"overlay", op.action, platform, "queue", "superposición", "cola"},
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

const overlayUnavailable = "Error: Overlay controls are temporarily unavailable"

// Match both fields on one account. A Kick ID can also be someone else's Twitch ID.
func overlayOwnerFilter(platform, id string) bson.M {
	return bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": platform, "id": id}}}
}

func overlayChannel(platform, id string, owner bson.M) string {
	if platform == "twitch" {
		return id
	}
	for _, account := range doc.Array(owner, "accounts") {
		if doc.String(account, "type") == "twitch" {
			return doc.String(account, "id")
		}
	}
	return ""
}

func overlayControl(c *ast.Call, d Deps, action, platform string) string {
	if len(c.Args) != 0 {
		return "Usage: $(" + c.Name + ")"
	}
	ec := c.Exec
	if !ec.SkipFunctionPermissions && ec.UserLevel < 7 {
		return "Error: Moderator permission required"
	}
	if ec.Platform != "twitch" && ec.Platform != "kick" {
		return "Error: Unsupported originating platform"
	}
	db, err := d.Env.Mongo.Database(c.Ctx, "overlay-control")
	if err != nil {
		return overlayUnavailable
	}
	var owner bson.M
	err = db.Collection("users").FindOne(c.Ctx, overlayOwnerFilter(ec.Platform, ec.BroadcasterID),
		options.FindOne().SetProjection(bson.M{"accounts.type": 1, "accounts.id": 1})).Decode(&owner)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "Error: Overlay owner account unavailable"
	}
	if err != nil {
		return overlayUnavailable
	}
	channel := overlayChannel(ec.Platform, ec.BroadcasterID, owner)
	if channel == "" {
		return "Error: No linked Global Overlay Studio account"
	}
	token, err := d.Twitch.AccessToken(c.Ctx, channel, "")
	if err != nil || token == "" {
		return "Error: Reconnect the overlay owner’s account in the dashboard"
	}
	return overlayPost(c.Ctx, d.Env, token, channel, action, platform)
}

func overlayPost(ctx context.Context, env *core.Env, token twitch.Secret, channel, action, platform string) string {
	base := env.Vars.Get("INTERNAL_API_URL")
	if base == "" {
		switch {
		case env.Vars.Get("NODE_ENV") == "production":
			base = "http://dima-server:3000"
		case env.Vars.Get("ENVIRONMENT") == "production":
			base = "https://api.domdimabot.com"
		default:
			base = "http://localhost:3000"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	body, err := json.Marshal(map[string]string{"action": action, "platform": platform})
	if err != nil {
		return overlayUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/overlay-studio/"+url.PathEscape(channel)+"/queue", bytes.NewReader(body))
	if err != nil {
		return overlayUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	resp, err := env.HTTP.Do(req)
	if err != nil {
		return overlayUnavailable
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var result struct{ Message string }
	if err != nil || json.Unmarshal(raw, &result) != nil {
		return overlayUnavailable
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return ""
	}
	if result.Message == "" {
		result.Message = "Overlay control failed"
	}
	return "Error: " + result.Message
}
