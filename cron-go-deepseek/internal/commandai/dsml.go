package commandai

import (
	"fmt"
	"math"
	"regexp"
	"strings"
)

// DSMLToolCallsMarker is the raw DSML pointer returned by some DeepSeek
// upstreams instead of structured tool_calls.
const DSMLToolCallsMarker = "<｜DSML｜tool_calls>"

var (
	dsmlTagPattern       = regexp.MustCompile(`</?｜DSML｜[^>]*>?`)
	dsmlInvokePattern    = regexp.MustCompile(`(?s)<｜DSML｜invoke name="([^"]+)"\s*>([\s\S]*?)(?:</｜DSML｜invoke>|$)`)
	dsmlParameterPattern = regexp.MustCompile(`(?s)<｜DSML｜parameter name="([^"]+)" string="(true|false)"\s*>([\s\S]*?)(?:</｜DSML｜parameter>|$)`)
)

// ToolCall is one normalized tool invocation requested by the provider.
type ToolCall struct {
	ID           string
	Name         string
	ArgumentsRaw string
	Arguments    any
}

func stripDsmlMarkup(content string) string {
	markerIndex := strings.Index(content, DSMLToolCallsMarker)
	withoutBlock := content
	if markerIndex != -1 {
		withoutBlock = content[:markerIndex]
	}
	return wireTrimSpace(dsmlTagPattern.ReplaceAllString(withoutBlock, ""))
}

func wireTrimSpace(value string) string {
	return jsTrim(value)
}

func recoverDsmlToolCalls(content string, nowMillis int64) []ToolCall {
	invokeMatches := dsmlInvokePattern.FindAllStringSubmatch(content, -1)
	if len(invokeMatches) == 0 {
		return nil
	}
	recovered := make([]ToolCall, 0, len(invokeMatches))
	for index, match := range invokeMatches {
		name := match[1]
		body := match[2]
		args := make(map[string]any)
		paramMatches := dsmlParameterPattern.FindAllStringSubmatch(body, -1)
		for _, param := range paramMatches {
			paramName := param[1]
			isString := param[2]
			rawValue := jsTrim(param[3])
			if isString == "true" {
				args[paramName] = rawValue
				continue
			}
			if rawValue == "true" {
				args[paramName] = true
				continue
			}
			if rawValue == "false" {
				args[paramName] = false
				continue
			}
			if rawValue != "" {
				number := jsNumber(rawValue)
				if !math.IsNaN(number) && !math.IsInf(number, 0) {
					args[paramName] = number
					continue
				}
			}
			args[paramName] = rawValue
		}
		encoded, err := marshalJSONNoEscape(args)
		arguments := "{}"
		if err == nil {
			arguments = string(encoded)
		}
		recovered = append(recovered, ToolCall{
			ID:           fmt.Sprintf("dsml_%d_%d", nowMillis, index),
			Name:         name,
			ArgumentsRaw: arguments,
		})
	}
	return recovered
}

func toolCallsToMaps(calls []ToolCall) []any {
	out := make([]any, 0, len(calls))
	for _, call := range calls {
		out = append(out, map[string]any{
			"id":   call.ID,
			"type": "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": call.ArgumentsRaw,
			},
		})
	}
	return out
}
