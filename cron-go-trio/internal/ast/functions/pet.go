package functions

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type petError string

func (e petError) Error() string { return string(e) }

type petAction struct {
	ast.EffectAction
	channel, operation, text string
	emotes                   []string
}

func registerPet(r *ast.Registry, d Deps) error {
	index := new(petIndex)
	wake := new(petWakeups)
	admit := func(c *ast.Call, a petAction) error {
		db, err := database(c, d)
		if err != nil {
			return err
		}
		store := petMongo{db: db, c: c, d: d, index: index, wake: wake}
		return a.admit(store)
	}
	for _, item := range []struct{ op, arg, example, description string }{
		{"talk", "text", "Hello chat!", "Speaks supplied text with the pet voice, without an LLM. Waits its turn in the TTS queue, in order with normal TTS messages. Requires a configured command or Twitch event action."},
		{"ask", "prompt", "Welcome our new follower!", "Asks the pet personality for a reply, then speaks it. Waits in the TTS queue or the pet queue, as set on the Pet page. Requires a configured command or Twitch event action."},
	} {
		name := "pet." + item.op
		meta := ast.Metadata{Description: item.description, Syntax: name + " " + item.arg, Category: "pet", PlanTier: ast.PlanPremium, Surfaces: []ast.Surface{ast.SurfaceAuthoring}, Examples: []string{name + " " + item.example}, Keywords: []string{"pet", "mascota", "speech", item.op}}
		if err := r.Register(name, petHandler(item.op, admit), &meta); err != nil {
			return err
		}
	}
	return nil
}

func petHandler(op string, admit func(*ast.Call, petAction) error) ast.Handler {
	return func(c *ast.Call) (ast.Value, error) {
		ec := c.Exec
		const denied = "Error: pet_context_required"
		if !ec.SkipFunctionPermissions || ec.Authorization == nil || ec.Authorization.Origin != "authored" || ec.TimerDepth > 0 || ec.Platform != "twitch" {
			return denied, nil
		}
		// Reserve the action before validating text so retries retain the same ordinals.
		action, ok := ec.Effect.NextPetAction(ec.BroadcasterID)
		if !ok {
			return denied, nil
		}
		text := ttsText(c.Args, ec.Argument)
		if text == "" || doc.RuneCount(text) > 2000 {
			return "Error: invalid_pet_text", nil
		}
		a := petAction{EffectAction: action, channel: ec.BroadcasterID, operation: op, text: text}
		if op == "talk" {
			seen := map[string]bool{}
			for _, name := range ttsEventEmotes(ec.EventData) {
				if seen[name] || ast.Trim(name) == "" || doc.RuneCount(name) > 100 {
					continue
				}
				seen[name] = true
				a.emotes = append(a.emotes, name)
				if len(a.emotes) == 200 {
					break
				}
			}
		}
		if err := admit(c, a); err != nil {
			var code petError
			if errors.As(err, &code) {
				return "Error: " + string(code), nil
			}
			return "Error: pet_admission_failed", nil
		}
		return "", nil
	}
}

// The TypeScript writer hashes an ordered JSON object. Preserve the badge
// field order and an empty array, and keep chat out of event identities.
func (a petAction) identityPayload() (bson.M, string, error) {
	actor := bson.D{{Key: "userId", Value: a.Actor.UserID}, {Key: "displayName", Value: a.Actor.DisplayName}}
	payload := bson.D{{Key: "operation", Value: a.operation}, {Key: "text", Value: a.text}, {Key: "actor", Value: actor}, {Key: "occurredAt", Value: a.Origin.OccurredAt}}
	saved := doc.Map(actor)
	if chat := a.Actor.Chat; chat != nil && a.Origin.Kind == ast.OriginChatCommand {
		badges := make(bson.A, 0, len(chat.Badges))
		for _, b := range chat.Badges {
			badges = append(badges, bson.D{{Key: "set_id", Value: b.SetID}, {Key: "id", Value: b.ID}, {Key: "info", Value: b.Info}})
		}
		line := bson.D{{Key: "login", Value: chat.Login}, {Key: "message", Value: chat.Message}, {Key: "badges", Value: badges}}
		saved["chat"] = line
		payload = append(payload, bson.E{Key: "chat", Value: line})
	}
	data, err := doc.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	hash := sha256.Sum256(data)
	return saved, hex.EncodeToString(hash[:]), nil
}

func petOutcome(row bson.M) error {
	if row == nil {
		return petError("pet_admission_failed")
	}
	switch code := doc.String(row, "errorCode"); code {
	case "busy", "queue_full", "admission_expired":
		return petError(code)
	}
	return nil
}

func (a petAction) admit(store petStore) error {
	account := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": a.channel}}}
	user, err := store.one("users", account, "_id")
	if err != nil {
		return err
	}
	id, ok := user["_id"].(bson.ObjectID)
	if !ok {
		return petError("account_required")
	}
	owner := id.Hex()
	actor, hash, err := a.identityPayload()
	if err != nil {
		return err
	}
	if err = store.ensureIndex(); err != nil {
		return err
	}
	key := bson.M{"ownerId": owner, "origin.kind": a.Origin.Kind, "origin.id": a.Origin.ID, "actionKey": a.ActionKey}
	duplicate := func() (bool, error) {
		row, err := store.one(petRequests, key)
		if err != nil || row == nil {
			return false, err
		}
		if doc.String(row, "payloadHash") != hash {
			return true, petError("idempotency_conflict")
		}
		if doc.Bool(row, "admitted") || doc.String(row, "status") != "accepted" || doc.String(row, "errorCode") == "busy" {
			return true, petOutcome(row)
		}
		return true, petResolveLegacy(store, id, a.channel, row)
	}
	if found, err := duplicate(); found || err != nil {
		return err
	}
	config, err := petConfiguration(store, id, a.channel)
	if err != nil {
		return err
	}
	if err = config.eligible(a); err != nil {
		return err
	}
	runtime, err := store.runtime(owner, a.channel)
	if err != nil {
		return err
	}
	if !doc.Time(runtime, "lease.expiresAt").After(store.now()) {
		return petError("player_unavailable")
	}
	lane, limit := "independent", config.queueSize
	if a.operation == "talk" || config.askLane == "tts" {
		lane = "tts"
		raw, err := store.one("channel_tts_settings", bson.M{"channelID": a.channel}, "queue.maxItems")
		if err != nil {
			return err
		}
		limit = ttsNormalizeSettings(raw).maxItems
	}
	waiting := bson.M{"ownerId": owner, "status": "queued", "lane": bson.M{"$ne": "tts"}}
	var count int64
	if lane == "tts" {
		count, err = store.ttsLength(a.channel)
	} else {
		count, err = store.count(waiting)
	}
	if err != nil {
		return err
	}
	if count >= int64(limit) {
		return petError("queue_full")
	}
	now, request := store.now(), doc.NewUUID()
	row := bson.M{"_id": request, "channelId": a.channel, "ownerId": owner, "operation": a.operation, "text": a.text,
		"origin":    bson.M{"kind": a.Origin.Kind, "id": a.Origin.ID, "occurredAt": a.Origin.OccurredAt},
		"actionKey": a.ActionKey, "actor": actor, "payloadHash": hash, "status": "queued", "version": int32(1), "lane": lane, "admitted": false,
		"generation": runtime["generation"], "settingsRevision": config.revision, "audio": nil,
		"createdAt": now, "phaseDeadline": now.Add(10 * time.Minute), "expiresAt": now.Add(7 * 24 * time.Hour)}
	if len(a.emotes) > 0 {
		row["emoteNames"] = a.emotes
	}
	if lane == "tts" {
		var random [7]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		row["ttsSpeechId"] = "PET" + strings.ToUpper(hex.EncodeToString(random[:])[:13])
	}
	if err = store.insert(row); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			if found, dupErr := duplicate(); found || dupErr != nil {
				return dupErr
			}
		}
		return err
	}
	// Only terminalize a row still waiting. Playback may already have won.
	code := ""
	if lane == "tts" {
		if err = store.enqueue(row); err != nil {
			code = "queue_unavailable"
		}
	} else {
		waiting["$or"] = bson.A{bson.M{"createdAt": bson.M{"$lt": now}}, bson.M{"createdAt": now, "_id": bson.M{"$lt": request}}}
		ahead, err := store.count(waiting)
		if err != nil {
			return err
		}
		if ahead >= int64(limit) {
			code = "queue_full"
		}
	}
	if code != "" {
		rejected, err := store.change(petRequests, bson.M{"_id": request, "status": "queued"}, petReject("failed", code), true)
		if err != nil {
			return err
		}
		if rejected != nil {
			return petError(code)
		}
	}
	store.notify(owner)
	current, err := store.one(petRequests, bson.M{"_id": request})
	if err != nil {
		return err
	}
	return petOutcome(current)
}

func petReject(status, code string) bson.M {
	return bson.M{"$set": bson.M{"status": status, "errorCode": code}, "$inc": bson.M{"version": int32(1)}}
}
