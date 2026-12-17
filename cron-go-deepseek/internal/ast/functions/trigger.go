package functions

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"
)

var chatTriggerIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

type chatTriggerRecord struct {
	ID            string
	Name          string
	ChannelID     string
	File          string
	Enabled       bool
	Volume        float64
	AssetID       any
	LibraryItemID any
}

type chatTriggerFile struct {
	FileURL  string
	FileType string
}

type chatSendTriggerResult struct {
	Error   bool
	Message string
}

func chatTriggerEnabledFromDoc(document bson.M) bool {
	value, exists := document["isEnabled"]
	if !exists || value == nil {
		return true
	}
	if enabled, ok := value.(bool); ok {
		return enabled
	}
	return true
}

func chatTriggerVolumeFromDoc(document bson.M) float64 {
	value, exists := document["volume"]
	if !exists || value == nil || value == "" {
		return 100
	}
	number, ok := chatNumberValue(value)
	if ok && !math.IsNaN(number) && !math.IsInf(number, 0) {
		return number
	}
	if text, ok := value.(string); ok {
		parsed, okParse := ParseJavascriptNumber(text)
		if okParse && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			return parsed
		}
	}
	return 100
}

func chatLoadTrigger(ctx context.Context, env *platform.Env, channelID, name string) (*chatTriggerRecord, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	database, err := chatMongoDatabase(ctx, env, "AST parser")
	if err != nil {
		return nil, err
	}
	var document bson.M
	err = database.Collection("triggers").FindOne(ctx, bson.M{
		"channelID": channelID,
		"name":      name,
	}).Decode(&document)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if document == nil {
		return nil, nil
	}
	trigger := &chatTriggerRecord{
		ID:            chatMongoIDString(document["_id"]),
		Name:          doc.String(document, "name"),
		ChannelID:     doc.String(document, "channelID"),
		File:          doc.String(document, "file"),
		Enabled:       chatTriggerEnabledFromDoc(document),
		Volume:        chatTriggerVolumeFromDoc(document),
		AssetID:       document["assetID"],
		LibraryItemID: document["libraryItemID"],
	}
	if trigger.ChannelID == "" {
		trigger.ChannelID = channelID
	}
	return trigger, nil
}

func chatTriggerFileFromAsset(env *platform.Env, asset bson.M) *chatTriggerFile {
	if asset == nil {
		return nil
	}
	id := chatMongoIDString(asset["_id"])
	return &chatTriggerFile{
		FileURL:  chatMediaPlaybackURL(env, id),
		FileType: doc.String(asset, "mimeType"),
	}
}

func chatMediaPlaybackURL(env *platform.Env, id string) string {
	target := chatMediaPublicAPIBase + "/media/" + id
	secret := chatEnvVar(env, "SECRET_KEY")
	if secret == "" {
		return target
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("media:" + id))
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(signature) > 22 {
		signature = signature[:22]
	}
	if signature == "" {
		return target
	}
	return target + "?k=" + signature
}

func chatResolveTriggerPlaybackAsset(ctx context.Context, env *platform.Env, trigger *chatTriggerRecord) (*chatTriggerFile, error) {
	if trigger == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	database, err := chatMongoDatabase(ctx, env, "AST parser")
	if err != nil {
		return nil, err
	}
	if libraryID, ok := chatMongoTruthyID(trigger.LibraryItemID); ok {
		var libraryItem bson.M
		err := database.Collection("usermedialibraryitems").FindOne(ctx, bson.M{
			"_id":       libraryID,
			"channelID": trigger.ChannelID,
			"isActive":  true,
			"deletedAt": nil,
		}).Decode(&libraryItem)
		if err == nil && libraryItem != nil {
			if assetID, okAsset := chatMongoTruthyID(libraryItem["assetID"]); okAsset {
				var asset bson.M
				assetErr := database.Collection("mediaassets").FindOne(ctx, bson.M{
					"_id":       assetID,
					"deletedAt": nil,
				}).Decode(&asset)
				if assetErr == nil && asset != nil {
					return chatTriggerFileFromAsset(env, asset), nil
				}
				if assetErr != nil && !errors.Is(assetErr, mongo.ErrNoDocuments) {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, assetErr
				}
			}
		} else if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
	}
	if assetID, ok := chatMongoTruthyID(trigger.AssetID); ok {
		var asset bson.M
		err := database.Collection("mediaassets").FindOne(ctx, bson.M{
			"_id":       assetID,
			"deletedAt": nil,
		}).Decode(&asset)
		if err == nil && asset != nil {
			return chatTriggerFileFromAsset(env, asset), nil
		}
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
	}
	return nil, nil
}

func chatLogTriggerError(ctx context.Context, env *platform.Env, function, message string, fields map[string]any) {
	if fields == nil {
		fields = map[string]any{}
	}
	if _, exists := fields["function"]; !exists {
		fields["function"] = function
	}
	logAstError(ctx, env, platform.LogLevelError, function, message, fields)
}

func chatSendTrigger(ctx context.Context, env *platform.Env, channelID string, triggerData map[string]any, queue bool) chatSendTriggerResult {
	token := chatStreamerToken(ctx, env, channelID)
	if token == "" {
		account := chatStreamerAccount(ctx, env, channelID)
		permissionsRevoked := account == nil || account.HasPermissions != "true"
		chatLogTriggerError(ctx, env, "sendTrigger", "Failed to get streamer token", map[string]any{
			"function":       "sendTrigger",
			"channelID":      channelID,
			"hasPermissions": account != nil && account.HasPermissions == "true",
		})
		if permissionsRevoked {
			return chatSendTriggerResult{
				Error:   true,
				Message: "I don't have the permissions to perform this action. Please reauthenticate in the dashboard.",
			}
		}
		return chatSendTriggerResult{
			Error:   true,
			Message: "Failed to renew permissions. Please try again later.",
		}
	}
	body := make(map[string]any, len(triggerData)+1)
	for key, value := range triggerData {
		body[key] = value
	}
	body["queue"] = queue
	encoded, err := chatMarshalJSONNoEscape(body)
	if err != nil {
		chatLogTriggerError(ctx, env, "sendTrigger", "sendTrigger failed", map[string]any{
			"channelID": channelID,
			"queue":     queue,
			"error":     err.Error(),
		})
		return chatSendTriggerResult{Error: true, Message: "Internal server error"}
	}
	requestCtx, cancel := chatParseTimeoutContext(ctx, chatPublicAPITimeout)
	defer cancel()
	target := chatMediaPublicAPIBase + "/triggers/" + channelID + "/send"
	status, _, responseBody, err := chatDoRequest(
		requestCtx,
		env,
		http.MethodPost,
		target,
		map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
		},
		encoded,
	)
	if err != nil {
		chatLogTriggerError(ctx, env, "sendTrigger", "sendTrigger failed", map[string]any{
			"channelID": channelID,
			"queue":     queue,
			"error":     err.Error(),
		})
		return chatSendTriggerResult{Error: true, Message: "Internal server error"}
	}
	if status < 200 || status >= 300 {
		payload, ok := chatDecodeJSONMap(responseBody)
		if !ok {
			chatLogTriggerError(ctx, env, "sendTrigger", "sendTrigger failed", map[string]any{
				"channelID": channelID,
				"queue":     queue,
				"status":    status,
				"error":     "invalid response body",
			})
			return chatSendTriggerResult{Error: true, Message: "Internal server error"}
		}
		message := chatJSONFieldString(payload, "message")
		if message == "" {
			message = "Error sending trigger"
		}
		chatLogTriggerError(ctx, env, "sendTrigger", "sendTrigger failed", map[string]any{
			"channelID": channelID,
			"queue":     queue,
			"status":    status,
			"error":     message,
		})
		return chatSendTriggerResult{Error: true, Message: message}
	}
	return chatSendTriggerResult{Error: false, Message: "Trigger sent"}
}

func chatTriggerRunSource(eventData map[string]any) string {
	if eventData == nil {
		return ""
	}
	if messageID, ok := eventData["message_id"].(string); ok && chatTriggerIDPattern.MatchString(messageID) {
		return "chat:" + messageID
	}
	if _, ok := eventData["redeemed_at"].(string); ok {
		if id, okID := eventData["id"].(string); okID && chatTriggerIDPattern.MatchString(id) {
			return "redemption:" + id
		}
	}
	return ""
}

type chatGrowthRecorder interface {
	RecordChannel(ctx context.Context, channel string, milestone growth.Milestone, platformName string)
}

func chatTriggerGrowthRecorder(env *platform.Env) chatGrowthRecorder {
	if env != nil && env.Growth != nil {
		if recorder, ok := env.Growth.(chatGrowthRecorder); ok {
			return recorder
		}
	}
	return growth.New(env)
}

func chatRecordTriggerSent(ctx context.Context, env *platform.Env, call *ast.Call, channelID, source string) {
	if env == nil || channelID == "" {
		return
	}
	first := true
	if source != "" && call != nil && call.Context != nil {
		reads := chatSharedReads(call.Context)
		key := "chat:trigger:run:" + source
		if _, seen := reads[key]; seen {
			first = false
		} else {
			reads[key] = struct{}{}
		}
	}
	client := chatTriggerGrowthRecorder(env)
	if first {
		receipt := "trigger-run:" + source
		if source == "" {
			receipt = "trigger-run:" + chatUUIDv4()
		}
		client.RecordChannel(ctx, channelID, growth.Milestone{
			Type:    "module_used",
			Module:  "triggers",
			Receipt: receipt,
		}, "twitch")
		client.RecordChannel(ctx, channelID, growth.Milestone{
			Type:    "module_metric",
			Module:  "triggers",
			Metric:  "activated",
			Value:   1,
			Receipt: receipt,
		}, "twitch")
	}
	client.RecordChannel(ctx, channelID, growth.Milestone{
		Type:    "module_metric",
		Module:  "triggers",
		Metric:  "actions",
		Value:   1,
		Receipt: "trigger-action:" + chatUUIDv4(),
	}, "twitch")
}

func chatParseQueueFlag(raw string) (bool, bool) {
	normalized := strings.ToLower(chatTrimJS(raw))
	if normalized == "true" {
		return true, true
	}
	if normalized == "false" {
		return false, true
	}
	return false, false
}

func chatTriggerSendHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if len(args) == 0 {
		return "Usage: $(trigger.send trigger_name true|false)", nil
	}
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if trimmed := chatTrimJS(ValueString(arg)); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	queue := false
	if len(parts) > 0 {
		if parsed, ok := chatParseQueueFlag(parts[len(parts)-1]); ok {
			queue = parsed
			parts = parts[:len(parts)-1]
		}
	}
	triggerName := chatTrimJS(strings.Join(parts, " "))
	if triggerName == "" {
		return "Usage: $(trigger.send trigger_name true|false)", nil
	}
	var env *platform.Env
	var channelID string
	var scopeType string
	var contextData *ast.Context
	if call != nil {
		env = call.Env
		contextData = call.Context
		if contextData != nil {
			channelID = contextData.BroadcasterID
			scopeType = contextData.ScopeType
		}
	}
	trigger, err := chatLoadTrigger(ctx, env, channelID, triggerName)
	if err != nil {
		chatLogTriggerError(ctx, env, "trigger.send", "trigger lookup failed", map[string]any{
			"function":  "trigger.send",
			"channelID": channelID,
			"error":     err.Error(),
		})
		return "Internal server error", nil
	}
	if trigger == nil {
		return "Trigger not found: " + triggerName, nil
	}
	if !trigger.Enabled {
		return "Trigger is disabled: " + triggerName, nil
	}
	file, err := chatResolveTriggerPlaybackAsset(ctx, env, trigger)
	if err != nil {
		chatLogTriggerError(ctx, env, "trigger.send", "trigger file resolve failed", map[string]any{
			"function":  "trigger.send",
			"channelID": channelID,
			"error":     err.Error(),
		})
		return "Internal server error", nil
	}
	if file == nil {
		return "Trigger file not found: " + trigger.File, nil
	}
	triggerData := map[string]any{
		"triggerId": trigger.ID,
		"name":      trigger.Name,
		"url":       file.FileURL,
		"mediaType": file.FileType,
		"volume":    trigger.Volume,
	}
	if scopeType != "timer" && contextData != nil {
		firedBy := map[string]any{}
		if chatTrimJS(contextData.UserID) != "" {
			firedBy["id"] = contextData.UserID
		}
		if chatTrimJS(contextData.UserLogin) != "" {
			firedBy["login"] = contextData.UserLogin
		}
		if chatTrimJS(contextData.UserDisplayName) != "" {
			firedBy["name"] = contextData.UserDisplayName
		}
		if len(firedBy) > 0 {
			triggerData["firedBy"] = firedBy
		}
	}
	result := chatSendTrigger(ctx, env, channelID, triggerData, queue)
	if !result.Error && (contextData == nil || contextData.Simulation == nil) {
		eventData := map[string]any(nil)
		if contextData != nil {
			eventData = contextData.EventData
		}
		chatRecordTriggerSent(ctx, env, call, channelID, chatTriggerRunSource(eventData))
	}
	if result.Error {
		return result.Message, nil
	}
	return "", nil
}

func chatRegisterTriggerFunctions(r *ast.Registry, _ Adapters) error {
	return r.Register("trigger.send", chatTriggerSendHandler, ast.FunctionMeta{
		Description:  "Fires a configured sound/video trigger by name. Optional true/false last argument controls queueing.",
		Syntax:       "trigger.send trigger_name [true|false]",
		Category:     "trigger",
		Examples:     []string{"trigger.send airhorn", "trigger.send airhorn true"},
		MinUserLevel: 7,
		Keywords:     []string{"trigger", "alert", "sound", "video", "alerta", "sonido", "reproducir alerta"},
	})
}
