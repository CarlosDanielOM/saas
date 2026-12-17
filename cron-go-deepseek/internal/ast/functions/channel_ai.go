package functions

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

var twitchAISanitizer = strings.NewReplacer("$", `\$`, "%", `\%`, "*", `\*`)

func twitchSanitizeAIOutput(output string) string {
	return twitchAISanitizer.Replace(output)
}

func twitchExecuteAICommand(ctx context.Context, env *platform.Env, channelID, prompt string) (bool, string) {
	if env == nil || env.HTTP == nil {
		return true, "[AI: Connection error]"
	}
	apiKey := ""
	if env.Vars != nil {
		apiKey = strings.TrimSpace(env.Vars.Get("OPENROUTER_API_KEY"))
	}
	if apiKey == "" {
		return true, "[AI: Connection error]"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	requestBody := map[string]any{
		"model": "deepseek/deepseek-v4.1-flash",
		"messages": []map[string]any{
			{"role": "user", "content": prompt},
		},
		"max_tokens": 25000,
		"user":       channelID,
		"usage":      map[string]any{"include": true},
	}
	encoded, err := twitchEncodeJSONNoEscape(requestBody)
	if err != nil {
		return true, "[AI: Connection error]"
	}
	requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "https://openrouter.ai/api/v1/chat/completions", bytes.NewReader(encoded))
	if err != nil {
		return true, "[AI: Connection error]"
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+apiKey)
	request.Header.Set("HTTP-Referer", "https://domdimabot.com")
	request.Header.Set("X-OpenRouter-Title", "DomDimaBot")
	request.Header.Set("X-OpenRouter-Description", "DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun.")
	request.Header.Set("X-OpenRouter-Categories", "general-chat, roleplay")
	response, err := env.HTTP.Do(request)
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "executeAiCommand", "OpenRouter request failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return true, "[AI: Connection error]"
	}
	if response == nil {
		return true, "[AI: Connection error]"
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	var bodyBytes []byte
	if response.Body != nil {
		bodyBytes, err = io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			return true, "[AI: Connection error]"
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message := "[AI: Service error]"
		var errorPayload map[string]any
		if json.Unmarshal(bodyBytes, &errorPayload) == nil {
			if errValue, ok := errorPayload["error"]; ok {
				switch typed := errValue.(type) {
				case map[string]any:
					if text := twitchStringField(typed, "message"); text != "" {
						message = text
					}
				case string:
					if typed != "" {
						message = typed
					}
				}
			} else if text := twitchMessageField(errorPayload); text != "" {
				message = text
			}
		}
		return true, message
	}
	var payload map[string]any
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		return true, "[AI: Connection error]"
	}
	if Truthy(twitchErrorField(payload)) {
		message := "[AI: Service error]"
		if errValue, ok := payload["error"].(map[string]any); ok {
			if text := twitchStringField(errValue, "message"); text != "" {
				message = text
			}
		} else if text := twitchMessageField(payload); text != "" {
			message = text
		}
		return true, message
	}
	choices := twitchArrayField(payload, "choices")
	if len(choices) == 0 {
		return true, "[AI: Service error]"
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return true, "[AI: Service error]"
	}
	messageMap := twitchMapField(choice, "message")
	content := ""
	if messageMap != nil {
		if value, ok := messageMap["content"].(string); ok {
			content = value
		}
	}
	return false, twitchSanitizeAIOutput(content)
}

func twitchAIHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	prompt := twitchRawArgument(args, call.Context.Argument)
	if prompt == "" {
		return "[AI: No prompt provided]", nil
	}
	account := twitchGetTwitchAccountByID(ctx, call.Env, call.Context.BroadcasterID)
	if account == nil {
		return "[AI: Streamer context unavailable]", nil
	}
	_, message := twitchExecuteAICommand(ctx, call.Env, call.Context.BroadcasterID, prompt)
	return message, nil
}
