package functions

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/growth"
	"dimacron/internal/twitch"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const triggerAPI = "https://api.domdimabot.com"

type triggerFind func(collection string, filter bson.M) (bson.M, error)

type triggerAuth interface {
	AccessToken(context.Context, string, twitch.Secret) (twitch.Secret, error)
	Account(context.Context, string) (*twitch.Account, error)
}

func registerTrigger(r *ast.Registry, d Deps) error {
	return r.Register("trigger.send", func(c *ast.Call) (ast.Value, error) {
		name, queue := triggerArgs(c.Args)
		if name == "" {
			return "Usage: $(trigger.send trigger_name true|false)", nil
		}
		db, err := database(c, d)
		if err != nil {
			return nil, err
		}
		find := func(collection string, filter bson.M) (bson.M, error) {
			var row bson.M
			err := db.Collection(collection).FindOne(c.Ctx, filter).Decode(&row)
			if errors.Is(err, mongo.ErrNoDocuments) {
				return nil, nil
			}
			return row, err
		}
		return triggerPlay(c, d, name, queue, find, d.Twitch)
	}, &ast.Metadata{
		Description: "Fires a configured sound/video trigger by name. Optional true/false last argument controls queueing.",
		Syntax:      "trigger.send trigger_name [true|false]", Category: "trigger",
		Examples:     []string{"trigger.send airhorn", "trigger.send airhorn true"},
		MinUserLevel: 7,
		Keywords:     []string{"trigger", "alert", "sound", "video", "alerta", "sonido", "reproducir alerta"},
	})
}

func triggerArgs(args []ast.Value) (string, bool) {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if text := ast.Trim(ast.JSString(arg)); text != "" {
			parts = append(parts, text)
		}
	}
	queue := false
	if n := len(parts); n > 0 {
		switch flag := ast.Lower(parts[n-1]); flag {
		case "true", "false":
			queue = flag == "true"
			parts = parts[:n-1]
		}
	}
	return strings.Join(parts, " "), queue
}

func triggerPlay(c *ast.Call, d Deps, name string, queue bool, find triggerFind, auth triggerAuth) (ast.Value, error) {
	channel := c.Exec.BroadcasterID
	row, err := find("triggers", bson.M{"channelID": channel, "name": name})
	if err != nil {
		return nil, err
	}
	if row == nil {
		return "Trigger not found: " + name, nil
	}
	// Missing fields on legacy Trigger documents take Mongoose's defaults.
	if enabled, exists := row["isEnabled"]; exists && enabled != true {
		return "Trigger is disabled: " + name, nil
	}
	asset, err := triggerAsset(channel, row, find)
	if err != nil {
		return nil, err
	}
	if asset == nil {
		return "Trigger file not found: " + ast.JSString(row["file"]), nil
	}
	volume, exists := row["volume"]
	if !exists {
		volume = 100
	}
	body := bson.M{
		"triggerId": triggerID(row["_id"]).Hex(), "name": row["name"],
		"url":       triggerPlaybackURL(triggerID(asset["_id"]).Hex(), d.Env.Vars.Get("SECRET_KEY")),
		"mediaType": asset["mimeType"], "volume": volume, "queue": queue,
	}
	if actor := triggerActor(c.Exec); len(actor) > 0 {
		body["firedBy"] = actor
	}
	if problem := triggerSend(c.Ctx, d.Env.HTTP, auth, channel, body); problem != "" {
		return problem, nil
	}
	triggerRecord(d, channel, c.Exec.EventData)
	return "", nil
}

// Keep growth best effort even if its recorder panics. The shared producer
// deduplicates runs while still counting every accepted action.
func triggerRecord(d Deps, channel string, event map[string]any) {
	if d.Growth == nil {
		return
	}
	defer func() { recover() }()
	d.Growth.RecordTriggerSent(channel, growth.TriggerRunSource(event))
}

func triggerActor(ec *ast.ExecutionContext) map[string]string {
	if ec.ScopeType == "timer" {
		return nil
	}
	actor := map[string]string{}
	for key, value := range map[string]string{"id": ec.UserID, "login": ec.UserLogin, "name": ec.UserDisplayName} {
		if ast.Trim(value) != "" {
			actor[key] = value
		}
	}
	return actor
}

// Never interpolate an arbitrary document into an _id filter.
func triggerID(value any) bson.ObjectID {
	if id, ok := value.(bson.ObjectID); ok {
		return id
	}
	id, _ := bson.ObjectIDFromHex(doc.String(value))
	return id
}

func triggerAsset(channel string, row bson.M, find triggerFind) (bson.M, error) {
	load := func(raw any) (bson.M, error) {
		id := triggerID(raw)
		if id.IsZero() {
			return nil, nil
		}
		return find("mediaassets", bson.M{"_id": id, "deletedAt": nil})
	}
	if id := triggerID(row["libraryItemID"]); !id.IsZero() {
		item, err := find("usermedialibraryitems", bson.M{"_id": id, "channelID": channel, "isActive": true, "deletedAt": nil})
		if err != nil {
			return nil, err
		}
		if item != nil {
			asset, err := load(item["assetID"])
			if err != nil || asset != nil {
				return asset, err
			}
		}
	}
	return load(row["assetID"])
}

// Playback uses the media library's signed API route, never an object URL.
func triggerPlaybackURL(id, secret string) string {
	link := triggerAPI + "/media/" + id
	if secret == "" {
		return link
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("media:" + id))
	return link + "?k=" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))[:22]
}

// The source sends one authenticated POST. A failed refresh can be retried
// by a later invocation, but a lost response must never replay the sound.
func triggerSend(ctx context.Context, client core.HTTP, auth triggerAuth, channel string, body bson.M) string {
	const failure = "Internal server error"
	token, err := auth.AccessToken(ctx, channel, "")
	if err != nil || token == "" {
		account, _ := auth.Account(ctx, channel)
		if account == nil || !account.HasPermissions {
			return "I don't have the permissions to perform this action. Please reauthenticate in the dashboard."
		}
		return "Failed to renew permissions. Please try again later."
	}
	payload, err := doc.Marshal(body)
	if err != nil {
		return failure
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, triggerAPI+"/triggers/"+url.PathEscape(channel)+"/send", bytes.NewReader(payload))
	if err != nil {
		return failure
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	res, err := client.Do(req)
	if err != nil {
		return failure
	}
	defer res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return failure
	}
	problem, err := doc.Parse(data)
	if err != nil || problem == nil {
		return failure
	}
	if message := doc.String(problem, "message"); message != "" {
		return message
	}
	return "Error sending trigger"
}
