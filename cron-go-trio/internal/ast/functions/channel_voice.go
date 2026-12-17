package functions

import (
	"errors"
	"slices"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func channelVoice(raw string, favorites []any) (string, string) {
	name := ast.Lower(ast.Trim(raw))
	if name == "" {
		return "", ""
	}
	for _, key := range []string{"gojo", "rias_gremory", "toji_fushiguro", "carlos_bodoque"} {
		if key == name || strings.ReplaceAll(key, "_", " ") == name {
			return key, key
		}
	}
	for _, field := range []string{"alias", "name"} {
		for _, item := range favorites {
			v := doc.String(item, field)
			if field == "name" {
				v = ast.Trim(v)
			}
			if ast.Lower(v) == name {
				return doc.String(item, "id"), doc.String(item, "name")
			}
		}
	}
	return "", ""
}

func channelLegacyVoice(stored bson.M) (string, any) {
	if stored["provider"] == "kokoro" {
		voice := ast.Lower(doc.Trimmed(stored, "voices.kokoroDefault"))
		switch voice {
		case "af_heart", "ef_dora":
			return "female", nil
		case "am_michael", "em_alex":
			return "male", nil
		}
		if slices.Contains(channelKokoro, voice) {
			return "male", voice
		}
	}
	return "male", nil
}

func channelSetVoice(c *ast.Call, d Deps, name string) (string, error) {
	db, err := database(c, d)
	if err != nil {
		return "", err
	}
	id := c.Exec.BroadcasterID
	filter := bson.M{"channelID": id}
	var favorites, stored bson.M
	err = db.Collection("channel_fish_voice_favorites").FindOne(c.Ctx, filter).Decode(&favorites)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return "", err
	}
	key, label := channelVoice(name, doc.Array(favorites, "favorites"))
	if key == "" || label == "" {
		return "", nil
	}
	settings := db.Collection("channel_tts_settings")
	err = settings.FindOne(c.Ctx, filter).Decode(&stored)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return "", err
	}
	now := d.Env.Clock.Now()
	// Keep the old Standard voice when switching an unmigrated channel to Fish.
	if _, ok := doc.Lookup(stored, "voices.gender"); stored != nil && !ok {
		gender, override := channelLegacyVoice(stored)
		match := bson.M{"channelID": id, "voices.gender": bson.M{"$exists": false}, "provider": stored["provider"], "voices.kokoroDefault": doc.Get(stored, "voices.kokoroDefault")}
		res, err := settings.UpdateOne(c.Ctx, match, bson.M{"$set": bson.M{"provider": "fish", "voices.cloneDefault": key, "voices.gender": gender, "voices.override": override, "updatedAt": now}})
		if err != nil || res.MatchedCount > 0 {
			return label, err
		}
	}
	channel := ""
	if c.Exec.Streamer != nil {
		channel = c.Exec.Streamer.Name
	}
	tags := bson.M{}
	for _, tag := range channelExpressiveTags {
		tags[tag] = true
	}
	defaults := bson.M{"channelID": id, "channel": channel, "createdAt": now, "enabled": true, "defaultLanguage": "es", "voices.en": "am_michael", "voices.es": "em_alex", "voices.override": nil,
		"filters":        bson.M{"skipEmotes": true, "stripLinks": true, "normalizeWhitespace": true, "maxLength": 280, "expressiveTags": tags, "freeformTags": false},
		"queue.maxItems": 5, "playback.allOutputs": false, "__v": 0}
	_, err = settings.UpdateOne(c.Ctx, filter, bson.M{"$set": bson.M{"provider": "fish", "voices.cloneDefault": key, "updatedAt": now}, "$setOnInsert": defaults}, options.UpdateOne().SetUpsert(true))
	return label, err
}

var channelKokoro = []string{"af_alloy", "af_aoede", "af_bella", "af_heart", "af_jessica", "af_kore", "af_nicole", "af_nova", "af_river", "af_sarah", "af_sky", "am_adam", "am_echo", "am_eric", "am_fenrir", "am_liam", "am_michael", "am_onyx", "am_puck", "am_santa", "bf_alice", "bf_emma", "bf_isabella", "bf_lily", "bm_daniel", "bm_fable", "bm_george", "bm_lewis", "ef_dora", "em_alex", "em_santa", "ff_siwis", "hf_alpha", "hf_beta", "hm_omega", "hm_psi", "if_sara", "im_nicola", "jf_alpha", "jf_gongitsune", "jf_nezumi", "jf_tebukuro", "jm_kumo", "pf_dora", "pm_alex", "pm_santa", "zf_xiaobei", "zf_xiaoni", "zf_xiaoxiao", "zf_xiaoyi", "zm_yunjian", "zm_yunxi", "zm_yunxia", "zm_yunyang"}
var channelExpressiveTags = []string{"happy", "sad", "angry", "excited", "calm", "nervous", "confident", "surprised", "scared", "worried", "disappointed", "curious", "sarcastic", "satisfied", "delighted", "upset", "frustrated", "depressed", "empathetic", "embarrassed", "disgusted", "moved", "proud", "relaxed", "grateful", "disdainful", "unhappy", "anxious", "hysterical", "indifferent", "uncertain", "doubtful", "confused", "regretful", "guilty", "ashamed", "jealous", "envious", "hopeful", "optimistic", "pessimistic", "nostalgic", "lonely", "bored", "contemptuous", "sympathetic", "compassionate", "determined", "resigned", "whisper", "shouting", "soft", "singing", "slow", "fast", "emphasis", "screaming", "laugh", "chuckle", "giggle", "cry", "sigh", "gasp", "inhale", "exhale", "sobbing", "groaning", "panting", "yawning", "snoring", "clear throat", "pause", "long-pause", "audience laughing", "background laughter"}
