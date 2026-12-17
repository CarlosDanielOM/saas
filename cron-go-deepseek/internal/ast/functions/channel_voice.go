package functions

import (
	"context"
	"errors"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

var twitchFishVoiceKeys = []string{"gojo", "rias_gremory", "toji_fushiguro", "carlos_bodoque"}

var twitchKokoroVoices = map[string]struct{}{
	"af_alloy": {}, "af_aoede": {}, "af_bella": {}, "af_heart": {}, "af_jessica": {},
	"af_kore": {}, "af_nicole": {}, "af_nova": {}, "af_river": {}, "af_sarah": {}, "af_sky": {},
	"am_adam": {}, "am_echo": {}, "am_eric": {}, "am_fenrir": {}, "am_liam": {},
	"am_michael": {}, "am_onyx": {}, "am_puck": {}, "am_santa": {},
	"bf_alice": {}, "bf_emma": {}, "bf_isabella": {}, "bf_lily": {},
	"bm_daniel": {}, "bm_fable": {}, "bm_george": {}, "bm_lewis": {},
	"ef_dora": {}, "em_alex": {}, "em_santa": {}, "ff_siwis": {},
	"hf_alpha": {}, "hf_beta": {}, "hm_omega": {}, "hm_psi": {},
	"if_sara": {}, "im_nicola": {},
	"jf_alpha": {}, "jf_gongitsune": {}, "jf_nezumi": {}, "jf_tebukuro": {}, "jm_kumo": {},
	"pf_dora": {}, "pm_alex": {}, "pm_santa": {},
	"zf_xiaobei": {}, "zf_xiaoni": {}, "zf_xiaoxiao": {}, "zf_xiaoyi": {},
	"zm_yunjian": {}, "zm_yunxi": {}, "zm_yunxia": {}, "zm_yunyang": {},
}

type twitchFishVoiceFavorite struct {
	ID    string `bson:"id"`
	Name  string `bson:"name"`
	Alias string `bson:"alias"`
}

func twitchResolveAccountVoice(name string, favorites []twitchFishVoiceFavorite) (string, string, bool) {
	requested := strings.ToLower(strings.TrimSpace(name))
	if requested == "" {
		return "", "", false
	}
	for _, key := range twitchFishVoiceKeys {
		if key == requested || strings.ReplaceAll(key, "_", " ") == requested {
			return key, key, true
		}
	}
	for _, favorite := range favorites {
		if strings.ToLower(favorite.Alias) == requested {
			return favorite.ID, favorite.Name, true
		}
	}
	for _, favorite := range favorites {
		if strings.ToLower(strings.TrimSpace(favorite.Name)) == requested {
			return favorite.ID, favorite.Name, true
		}
	}
	return "", "", false
}

func twitchGetFishVoiceFavorites(ctx context.Context, env *platform.Env, channelID string) ([]twitchFishVoiceFavorite, error) {
	db, err := twitchDatabase(ctx, env, "getFishVoiceFavorites")
	if err != nil {
		return nil, err
	}
	var document struct {
		Favorites []twitchFishVoiceFavorite `bson:"favorites"`
	}
	err = db.Collection("channel_fish_voice_favorites").FindOne(ctx, bson.M{"channelID": channelID}).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return []twitchFishVoiceFavorite{}, nil
	}
	if err != nil {
		return nil, err
	}
	if document.Favorites == nil {
		return []twitchFishVoiceFavorite{}, nil
	}
	return document.Favorites, nil
}

func twitchIsStandardGender(value any) (string, bool) {
	gender, ok := value.(string)
	if !ok {
		return "", false
	}
	if gender == "female" || gender == "male" {
		return gender, true
	}
	return "", false
}

func twitchResolveKokoroVoice(value any) (string, bool) {
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	voice := strings.ToLower(strings.TrimSpace(text))
	if voice == "" {
		return "", false
	}
	if _, exists := twitchKokoroVoices[voice]; !exists {
		return "", false
	}
	return voice, true
}

func twitchFeaturedVoiceChoice(voice string) (string, bool) {
	switch voice {
	case "af_heart", "ef_dora":
		return "female", true
	case "am_michael", "em_alex":
		return "male", true
	default:
		return "", false
	}
}

func twitchStandardVoiceChoice(stored map[string]any) (string, any) {
	voices := doc.Map(stored, "voices")
	if voices != nil {
		if gender, ok := twitchIsStandardGender(doc.Get(voices, "gender")); ok {
			if override, valid := twitchResolveKokoroVoice(doc.Get(voices, "override")); valid {
				return gender, override
			}
			return gender, nil
		}
	}
	legacy := ""
	if doc.String(stored, "provider") == "kokoro" {
		if voice, ok := twitchResolveKokoroVoice(doc.Get(stored, "voices", "kokoroDefault")); ok {
			legacy = voice
		}
	}
	if legacy == "" {
		return "male", nil
	}
	if gender, featured := twitchFeaturedVoiceChoice(legacy); featured {
		return gender, nil
	}
	return "male", legacy
}

func twitchSetChannelFishVoice(ctx context.Context, env *platform.Env, channelID, voice, channel string) error {
	db, err := twitchDatabase(ctx, env, "setChannelFishVoice")
	if err != nil {
		return err
	}
	collection := db.Collection("channel_tts_settings")
	var stored bson.M
	err = collection.FindOne(ctx, bson.M{"channelID": channelID}).Decode(&stored)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	if err == nil && stored != nil {
		if _, ok := twitchIsStandardGender(doc.Get(stored, "voices", "gender")); !ok {
			gender, override := twitchStandardVoiceChoice(stored)
			filter := bson.M{
				"channelID":            channelID,
				"voices.gender":        bson.M{"$exists": false},
				"provider":             doc.Get(stored, "provider"),
				"voices.kokoroDefault": doc.Get(stored, "voices", "kokoroDefault"),
			}
			result, updateErr := collection.UpdateOne(ctx, filter, bson.M{"$set": bson.M{
				"provider":            "fish",
				"voices.cloneDefault": voice,
				"voices.gender":       gender,
				"voices.override":     override,
			}})
			if updateErr != nil {
				return updateErr
			}
			if result.MatchedCount > 0 {
				return nil
			}
		}
	}
	_, err = collection.UpdateOne(
		ctx,
		bson.M{"channelID": channelID},
		bson.M{
			"$set": bson.M{
				"provider":            "fish",
				"voices.cloneDefault": voice,
			},
			"$setOnInsert": bson.M{
				"channelID": channelID,
				"channel":   channel,
			},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func twitchSetVoiceHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	name := twitchRawArgument(args, call.Context.Argument)
	if name == "" {
		return "Usage: $(set.voice voice_name)", nil
	}
	favorites, err := twitchGetFishVoiceFavorites(ctx, call.Env, call.Context.BroadcasterID)
	if err != nil {
		twitchLog(ctx, call.Env, platform.LogLevelError, "setChannelVoice", "Error setting channel TTS voice", map[string]any{
			"channelID": call.Context.BroadcasterID,
			"error":     err.Error(),
		})
		return "Error: Unable to change the TTS voice right now.", nil
	}
	key, label, ok := twitchResolveAccountVoice(name, favorites)
	if !ok {
		return "Error: Voice \"" + name + "\" is not on this account. Choose one of the four default voices or a saved favorite.", nil
	}
	channelName := ""
	if call.Context.Streamer != nil {
		channelName = call.Context.Streamer.Name
	}
	if err := twitchSetChannelFishVoice(ctx, call.Env, call.Context.BroadcasterID, key, channelName); err != nil {
		twitchLog(ctx, call.Env, platform.LogLevelError, "setChannelVoice", "Error setting channel TTS voice", map[string]any{
			"channelID": call.Context.BroadcasterID,
			"error":     err.Error(),
		})
		return "Error: Unable to change the TTS voice right now.", nil
	}
	_ = chatSendTwitchChatMessage(ctx, call.Env, call.Context.BroadcasterID, "TTS voice changed to "+label+".")
	return "", nil
}
