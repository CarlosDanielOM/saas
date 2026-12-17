package functions

import (
	"context"
	"math"
	"net/http"
	"strconv"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type chatTTSStatusData struct {
	Connected   bool
	Playing     bool
	Preparing   bool
	QueueLength int
}

type chatTTSStatusResult struct {
	Error   bool
	Message string
	Data    chatTTSStatusData
}

type chatTTSControlResult struct {
	Error   bool
	Message string
}

func chatTTSStatusFromValue(value any) (chatTTSStatusData, bool) {
	data := chatMapValue(value)
	if data == nil {
		return chatTTSStatusData{}, false
	}
	connected, okConnected := data["connected"].(bool)
	playing, okPlaying := data["playing"].(bool)
	preparing, okPreparing := data["preparing"].(bool)
	if !okConnected || !okPlaying || !okPreparing {
		return chatTTSStatusData{}, false
	}
	rawQueue, exists := data["queueLength"]
	if !exists {
		return chatTTSStatusData{}, false
	}
	queueNumber, okNumber := chatNumberValue(rawQueue)
	if !okNumber || math.IsNaN(queueNumber) || math.IsInf(queueNumber, 0) ||
		math.Trunc(queueNumber) != queueNumber || queueNumber < 0 || queueNumber > 9007199254740991 {
		return chatTTSStatusData{}, false
	}
	return chatTTSStatusData{
		Connected:   connected,
		Playing:     playing,
		Preparing:   preparing,
		QueueLength: int(queueNumber),
	}, true
}

func chatGetTTSStatus(ctx context.Context, env *platform.Env, channelID string) chatTTSStatusResult {
	token := chatStreamerToken(ctx, env, channelID)
	if token == "" {
		return chatTTSStatusResult{Error: true, Message: "Reconnect the channel owner’s account in the dashboard"}
	}
	requestCtx, cancel := chatParseTimeoutContext(ctx, chatInternalAPITimeout)
	defer cancel()
	target := chatInternalAPIBase(env) + "/speech/" + chatEncodeURIComponent(channelID) + "/status"
	status, _, body, err := chatDoRequest(
		requestCtx,
		env,
		http.MethodGet,
		target,
		map[string]string{"Authorization": "Bearer " + token},
		nil,
	)
	if err != nil {
		return chatTTSStatusResult{Error: true, Message: "TTS status is temporarily unavailable"}
	}
	payload, ok := chatDecodeJSONMap(body)
	if !ok {
		return chatTTSStatusResult{Error: true, Message: "TTS status is temporarily unavailable"}
	}
	if status < 200 || status > 299 || Truthy(payload["error"]) {
		message := chatJSONFieldString(payload, "message")
		if message == "" {
			message = "Unable to read TTS status"
		}
		return chatTTSStatusResult{Error: true, Message: message}
	}
	data, valid := chatTTSStatusFromValue(payload["data"])
	if !valid {
		message := chatJSONFieldString(payload, "message")
		if message == "" {
			message = "Unable to read TTS status"
		}
		return chatTTSStatusResult{Error: true, Message: message}
	}
	return chatTTSStatusResult{Error: false, Data: data}
}

func chatFormatTTSStatus(data chatTTSStatusData) string {
	connection := "disconnected"
	if data.Connected {
		connection = "connected"
	}
	activity := "idle"
	if data.Playing {
		activity = "playing"
	} else if data.Preparing {
		activity = "preparing"
	} else if data.QueueLength != 0 {
		activity = "waiting"
	}
	return "TTS: " + connection + " · " + activity + " · " + strconv.Itoa(data.QueueLength) + " queued"
}

func chatTTSStatusFunction(ctx context.Context, call *ast.Call, args []ast.Value, name string) (ast.Value, error) {
	failedValue := func() ast.Value {
		switch name {
		case "tts.connected":
			return false
		case "tts.queue.length":
			return -1
		default:
			return "Error: Unable to read TTS status"
		}
	}
	var contextData *ast.Context
	var env *platform.Env
	if call != nil {
		env = call.Env
		contextData = call.Context
	}
	platformName := ""
	if contextData != nil {
		platformName = contextData.Platform
	}
	if len(args) > 0 || platformName != "twitch" {
		if name == "tts.status" {
			if len(args) > 0 {
				return "Usage: $(tts.status)", nil
			}
			return "Error: TTS status currently requires a Twitch channel", nil
		}
		return failedValue(), nil
	}
	channelID := ""
	if contextData != nil {
		channelID = contextData.BroadcasterID
	}
	result := chatGetTTSStatus(ctx, env, channelID)
	if result.Error {
		if name == "tts.status" {
			return "Error: " + result.Message, nil
		}
		return failedValue(), nil
	}
	switch name {
	case "tts.connected":
		return result.Data.Connected, nil
	case "tts.queue.length":
		return result.Data.QueueLength, nil
	default:
		return chatFormatTTSStatus(result.Data), nil
	}
}

func chatTTSStatusHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	return chatTTSStatusFunction(ctx, call, args, "tts.status")
}

func chatTTSConnectedHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	return chatTTSStatusFunction(ctx, call, args, "tts.connected")
}

func chatTTSQueueLengthHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	return chatTTSStatusFunction(ctx, call, args, "tts.queue.length")
}

func chatControlTTS(ctx context.Context, env *platform.Env, channelID, action string) chatTTSControlResult {
	token := chatStreamerToken(ctx, env, channelID)
	if token == "" {
		return chatTTSControlResult{Error: true, Message: "Reconnect the channel owner’s account in the dashboard"}
	}
	encoded, err := chatMarshalJSONNoEscape(struct {
		Action string `json:"action"`
	}{Action: action})
	if err != nil {
		return chatTTSControlResult{Error: true, Message: "TTS controls are temporarily unavailable"}
	}
	requestCtx, cancel := chatParseTimeoutContext(ctx, chatInternalAPITimeout)
	defer cancel()
	target := chatInternalAPIBase(env) + "/speech/" + chatEncodeURIComponent(channelID) + "/control"
	status, _, body, err := chatDoRequest(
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
		return chatTTSControlResult{Error: true, Message: "TTS controls are temporarily unavailable"}
	}
	payload, ok := chatDecodeJSONMap(body)
	if !ok {
		return chatTTSControlResult{Error: true, Message: "TTS controls are temporarily unavailable"}
	}
	resultError := status < 200 || status >= 300 || Truthy(payload["error"])
	message := chatJSONFieldString(payload, "message")
	if message == "" {
		message = "TTS control failed"
	}
	return chatTTSControlResult{Error: resultError, Message: message}
}

func chatTTSActionHandler(action string) ast.Handler {
	return func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
		name := "tts." + action
		if len(args) > 0 {
			return "Usage: $(" + name + ")", nil
		}
		var contextData *ast.Context
		var env *platform.Env
		if call != nil {
			env = call.Env
			contextData = call.Context
		}
		platformName := ""
		channelID := ""
		if contextData != nil {
			platformName = contextData.Platform
			channelID = contextData.BroadcasterID
		}
		if platformName != "twitch" {
			return "Error: TTS controls currently require a Twitch channel", nil
		}
		result := chatControlTTS(ctx, env, channelID, action)
		if result.Error {
			return "Error: " + result.Message, nil
		}
		return "", nil
	}
}
