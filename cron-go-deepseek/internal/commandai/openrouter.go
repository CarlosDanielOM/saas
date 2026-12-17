package commandai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

const openRouterResponseLimit = 16 << 20

type ExtractedError struct {
	Message string
	Type    string
	Code    string
	Status  *int
}

func statusNumber(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return int(math.Trunc(typed)), true
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case json.Number:
		number, err := typed.Int64()
		if err == nil {
			return int(number), true
		}
		parsed, parseErr := typed.Float64()
		if parseErr == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			return int(math.Trunc(parsed)), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func extractOpenRouterError(data map[string]any) ExtractedError {
	result := ExtractedError{Message: "Unknown error"}
	if data == nil {
		return result
	}
	if errValue, exists := data["error"]; exists {
		if flag, ok := errValue.(bool); ok && flag {
			if message, ok := data["message"].(string); ok {
				result.Message = message
				if status, ok := statusNumber(data["status"]); ok {
					result.Status = &status
				}
				return result
			}
		}
		if errorObject := toMap(errValue); errorObject != nil {
			if message, ok := errorObject["message"].(string); ok {
				result.Message = message
			}
			if errorType, ok := errorObject["type"].(string); ok {
				result.Type = errorType
			}
			if code, ok := errorObject["code"].(string); ok {
				result.Code = code
			}
			return result
		}
	}
	if message, ok := data["message"].(string); ok {
		result.Message = message
		if status, ok := statusNumber(data["status"]); ok {
			result.Status = &status
		}
	}
	return result
}

func providerReportedCostUSD(usage map[string]any) *float64 {
	if usage == nil {
		return nil
	}
	return memory.ProviderReportedCostUSD(usage)
}

func providerStatusText(resp *http.Response) string {
	if resp == nil {
		return ""
	}
	text := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
	if text != "" {
		return text
	}
	return http.StatusText(resp.StatusCode)
}

func sleepWithClock(ctx context.Context, clock platform.Clock, delay time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	return clock.Sleep(ctx, delay)
}

func callOpenRouter(
	ctx context.Context,
	deps *Deps,
	model string,
	messages []any,
	tools []any,
	channelID string,
	maxTokens int,
	sessionID string,
	traceID string,
	extraOptions map[string]any,
) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if messages == nil {
		messages = []any{}
	}
	if tools == nil {
		tools = []any{}
	}
	apiKey := deps.rawVars().Get("OPENROUTER_API_KEY")
	body := map[string]any{
		"model":      model,
		"messages":   messages,
		"tools":      tools,
		"max_tokens": maxTokens,
		"user":       channelID,
		"usage":      map[string]any{"include": true},
		"session_id": sessionID,
		"trace":      map[string]any{"trace_id": traceID},
	}
	for key, value := range extraOptions {
		body[key] = value
	}
	encoded, err := marshalJSONNoEscape(body)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		"Content-Type":             "application/json",
		"Authorization":            "Bearer " + apiKey,
		"HTTP-Referer":             "https://domdimabot.com",
		"X-OpenRouter-Title":       "DomDimaBot",
		"X-OpenRouter-Description": "DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun.",
		"X-Trace-ID":               traceID,
		"X-OpenRouter-Categories":  "general-chat, roleplay",
	}
	deps.debug(ctx, "", "[AI Harness] Calling OpenRouter", map[string]any{
		"message":      "[AI Harness] Calling OpenRouter",
		"sessionId":    sessionID,
		"traceId":      traceID,
		"model":        model,
		"messageCount": len(messages),
		"toolCount":    len(tools),
	}, platform.LogDestinationConsole, channelID)
	if deps == nil || deps.HTTP == nil {
		return nil, errors.New("HTTP client is not configured")
	}
	clock := deps.rawClock()
	delays := []time.Duration{1 * time.Second, 3 * time.Second, 5 * time.Second}
	retryOn := map[int]bool{429: true, 500: true, 502: true, 503: true, 504: true}
	var lastErr error

	for attempt := 0; attempt <= DefaultRetryCount; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		statusCode, statusText, responseBody, retryable, attemptErr := func() (int, string, []byte, bool, error) {
			attemptCtx, cancel := context.WithTimeout(ctx, OpenRouterTimeout)
			defer cancel()
			request, reqErr := http.NewRequestWithContext(attemptCtx, http.MethodPost, OpenRouterChatURL, bytes.NewReader(encoded))
			if reqErr != nil {
				return 0, "", nil, false, reqErr
			}
			for key, value := range headers {
				request.Header.Set(key, value)
			}
			response, doErr := deps.HTTP.Do(request)
			if doErr != nil {
				return 0, "", nil, false, doErr
			}
			if response == nil {
				return 0, "", nil, false, errors.New("OpenRouter returned no response")
			}
			if response.Body == nil {
				return response.StatusCode, providerStatusText(response), []byte{}, false, nil
			}
			if attempt < DefaultRetryCount && retryOn[response.StatusCode] {
				_ = response.Body.Close()
				return response.StatusCode, providerStatusText(response), nil, true, nil
			}
			defer response.Body.Close()
			raw, readErr := io.ReadAll(io.LimitReader(response.Body, openRouterResponseLimit+1))
			if readErr != nil {
				return 0, "", nil, false, readErr
			}
			if len(raw) > openRouterResponseLimit {
				return 0, "", nil, false, errors.New("OpenRouter response body exceeds limit")
			}
			return response.StatusCode, providerStatusText(response), raw, false, nil
		}()
		if attemptErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(attemptErr, context.DeadlineExceeded) {
				lastErr = fmt.Errorf("Request timed out after %dms (attempt %d/%d)", OpenRouterTimeout.Milliseconds(), attempt+1, DefaultRetryCount+1)
			} else {
				lastErr = attemptErr
			}
			if attempt < DefaultRetryCount {
				delay := delays[attempt]
				if attempt >= len(delays) {
					delay = delays[len(delays)-1]
				}
				if sleepErr := sleepWithClock(ctx, clock, delay); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, lastErr
		}
		if retryable && attempt < DefaultRetryCount {
			delay := delays[attempt]
			if attempt >= len(delays) {
				delay = delays[len(delays)-1]
			}
			if sleepErr := sleepWithClock(ctx, clock, delay); sleepErr != nil {
				return nil, sleepErr
			}
			continue
		}
		if statusCode < 200 || statusCode >= 300 {
			deps.logError(ctx, "callOpenRouter", "OpenRouter HTTP error", map[string]any{
				"function":   "callOpenRouter",
				"error":      "OpenRouter HTTP error",
				"status":     statusCode,
				"statusText": statusText,
				"model":      model,
				"channelId":  channelID,
			}, platform.LogDestinationBoth, channelID)
			return map[string]any{
				"error":   true,
				"message": "OpenRouter API error: " + strconv.Itoa(statusCode) + " " + statusText,
				"status":  statusCode,
			}, nil
		}
		if len(responseBody) == 0 {
			return nil, errors.New("OpenRouter response is empty")
		}
		var payload map[string]any
		if err := json.Unmarshal(responseBody, &payload); err != nil {
			return nil, err
		}
		if payload == nil {
			return nil, errors.New("OpenRouter response is not an object")
		}
		return payload, nil
	}
	if lastErr == nil {
		lastErr = errors.New("Request failed after retries")
	}
	return nil, lastErr
}

func assistantContent(data map[string]any) string {
	if data == nil {
		return ""
	}
	choices := toArray(data["choices"])
	if len(choices) == 0 {
		return ""
	}
	choice := toMap(choices[0])
	if choice == nil {
		return ""
	}
	message := mapField(choice, "message")
	if message == nil {
		return ""
	}
	content, ok := message["content"]
	if !ok || content == nil {
		return ""
	}
	if text, ok := content.(string); ok {
		return text
	}
	return ""
}

func firstAssistantMessage(data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	choices := toArray(data["choices"])
	if len(choices) == 0 {
		return nil
	}
	choice := toMap(choices[0])
	if choice == nil {
		return nil
	}
	return mapField(choice, "message")
}

func parseToolCallsFromAssistant(assistant map[string]any) ([]ToolCall, error) {
	rawCalls := toArray(assistant["tool_calls"])
	if len(rawCalls) == 0 {
		return nil, nil
	}
	calls := make([]ToolCall, 0, len(rawCalls))
	for _, raw := range rawCalls {
		call := toMap(raw)
		if call == nil {
			return nil, errors.New("invalid tool call shape")
		}
		function := mapField(call, "function")
		if function == nil {
			return nil, errors.New("invalid tool call function")
		}
		rawArguments, ok := function["arguments"].(string)
		if !ok {
			return nil, errors.New("tool call arguments must be a string")
		}
		var parsed any
		if err := json.Unmarshal([]byte(rawArguments), &parsed); err != nil {
			return nil, err
		}
		calls = append(calls, ToolCall{
			ID:           stringField(call, "id"),
			Name:         stringField(function, "name"),
			ArgumentsRaw: rawArguments,
			Arguments:    parsed,
		})
	}
	return calls, nil
}

func toolDefinitionName(definition any) string {
	def := toMap(definition)
	if def == nil {
		return ""
	}
	function := mapField(def, "function")
	if function == nil {
		return ""
	}
	return stringField(function, "name")
}

func usageInteger(usage map[string]any, key string) int64 {
	if usage == nil {
		return 0
	}
	value := usage[key]
	if !jsTruthy(value) {
		return 0
	}
	number := jsNumber(value)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0
	}
	if math.IsNaN(number) {
		return 0
	}
	return int64(math.Trunc(number))
}

func usageCostDetails(usage map[string]any) (prompt float64, completion float64, hasPrompt bool, hasCompletion bool) {
	details := mapField(usage, "cost_details")
	if details == nil {
		return 0, 0, false, false
	}
	if value, exists := details["upstream_inference_prompt_cost"]; exists {
		if jsTruthy(value) {
			number := jsNumber(value)
			if !math.IsNaN(number) {
				prompt = number
				hasPrompt = true
			}
		} else if !jsTruthy(value) {
			prompt = 0
			hasPrompt = true
		}
	}
	if value, exists := details["upstream_inference_completions_cost"]; exists {
		if jsTruthy(value) {
			number := jsNumber(value)
			if !math.IsNaN(number) {
				completion = number
				hasCompletion = true
			}
		} else if !jsTruthy(value) {
			completion = 0
			hasCompletion = true
		}
	}
	return prompt, completion, hasPrompt, hasCompletion
}

func stringFromMapField(m map[string]any, key string) string {
	return strings.TrimSpace(stringField(m, key))
}
