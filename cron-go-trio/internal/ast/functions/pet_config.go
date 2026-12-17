package functions

import (
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/billing"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type petConfig struct {
	revision             any
	unavailable          petError
	chat, events         bool
	maxLength, queueSize int
	askLane              string
	cooldown             time.Duration
}

func (c petConfig) eligible(a petAction) error {
	if c.unavailable != "" {
		return c.unavailable
	}
	if a.Origin.Kind == ast.OriginChatCommand && !c.chat || a.Origin.Kind == ast.OriginTwitchEvent && !c.events {
		return petError("trigger_disabled")
	}
	if a.operation == "talk" && doc.RuneCount(a.text) > c.maxLength {
		return petError("text_too_long")
	}
	return nil
}

// Admission uses the owner's stored plan and current settings. The command's
// level, plan hints and arguments cannot grant access to the owner's pet.
func petConfiguration(store petStore, id bson.ObjectID, channel string) (petConfig, error) {
	var cfg petConfig
	user, err := store.one("users", bson.M{"_id": id, "accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channel}}}, "plan_tier")
	if err != nil {
		return cfg, err
	}
	if user == nil {
		return cfg, petError("access_denied")
	}
	if tier := doc.String(user, "plan_tier"); tier != billing.Premium && tier != billing.Pro {
		return cfg, petError("plan_required")
	}
	record, err := store.one("pet_settings", bson.M{"userId": id})
	if err != nil {
		return cfg, err
	}
	s := doc.Map(record, "settings")
	cfg.revision = record["revision"]
	if cfg.revision == nil {
		cfg.revision = int32(0)
	}
	// Apply defaults per missing field so a saved opt-out still wins.
	behavior := doc.Map(s, "behavior")
	chat, hasChat := behavior["respondToChat"]
	events, hasEvents := behavior["respondToEvents"]
	cfg.chat = !hasChat || doc.Bool(chat)
	cfg.events = !hasEvents || doc.Bool(events)
	cfg.maxLength = 280
	if limit, ok := behavior["maxReplyLength"]; ok {
		cfg.maxLength = int(doc.Int(limit))
	}
	cfg.cooldown = time.Duration(doc.Int(behavior, "cooldownSeconds")) * time.Second
	cfg.queueSize = 5
	if behavior["queueSize"] != nil {
		cfg.queueSize = int(doc.Int(behavior, "queueSize"))
	}
	cfg.askLane = doc.String(behavior, "askLane")
	if doc.Get(s, "sources.independent") == false {
		cfg.unavailable = "pet_source_disabled"
		return cfg, nil
	}
	if doc.String(s, "personality.source") == "profile" {
		profile, err := store.one("channelaipersonalities", bson.M{"channelID": channel, "profiles.profileID": doc.String(s, "personality.profileId")}, "_id")
		if err != nil {
			return cfg, err
		}
		if profile == nil {
			cfg.unavailable = "personality_unavailable"
			return cfg, nil
		}
	}
	if doc.String(s, "appearance.kind") == "vts" {
		ok, err := petVTSReady(store, id.Hex(), cfg.revision, doc.String(s, "playback.vtsSessionId"))
		if err != nil {
			return cfg, err
		}
		if !ok {
			cfg.unavailable = "vts_unavailable"
		}
	} else if !petImagesReady(store, channel, doc.String(s, "appearance.idleAssetId"), doc.String(s, "appearance.talkingAssetId")) {
		cfg.unavailable = "appearance_unavailable"
	}
	if cfg.unavailable == "" && (!doc.Bool(s, "enabled") || !doc.Bool(s, "tts.enabled")) {
		cfg.unavailable = "pet_unavailable"
	}
	return cfg, nil
}

func petImagesReady(store petStore, channel, idle, talking string) bool {
	if idle == "" || talking == "" {
		return false
	}
	library, err := store.one("asset_libraries", bson.M{"_id": channel}, "assets.id", "assets.kind", "assets.mime", "assets.state", "assets.purpose")
	if err != nil {
		return false
	}
	ready := map[string]bool{}
	for _, asset := range doc.Array(library, "assets") {
		id := doc.String(asset, "id")
		if (id != idle && id != talking) || doc.String(asset, "state") != "ready" || doc.String(asset, "purpose") == "pet-mood" || doc.String(asset, "kind") != "image" {
			continue
		}
		switch doc.String(asset, "mime") {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			ready[id] = true
		}
	}
	return ready[idle] && ready[talking]
}

func petVTSReady(store petStore, owner string, revision any, session string) (bool, error) {
	if session == "" {
		return false, nil
	}
	runtime, err := store.one(petRuntimes, bson.M{"_id": owner}, "generation")
	if err != nil || runtime["generation"] == nil {
		return false, err
	}
	instance, err := store.one("pet_readiness", bson.M{"_id": "api-instance"}, "apiInstanceId")
	if err != nil || doc.String(instance, "apiInstanceId") == "" {
		return false, err
	}
	now := store.now()
	row, err := store.one("pet_readiness", bson.M{"_id": owner, "apiInstanceId": instance["apiInstanceId"], "generation": runtime["generation"], "settingsRevision": revision, "sessionId": session,
		"expiresAt": bson.M{"$gt": now}, "authorizationExpiresAt": bson.M{"$gt": now}, "validatedAt": bson.M{"$gt": now.Add(-15 * time.Second), "$lte": now}}, "_id")
	return row != nil, err
}
