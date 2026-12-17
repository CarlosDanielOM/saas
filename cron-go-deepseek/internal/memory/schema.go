package memory

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"

	"dimacron/internal/doc"
)

var memoryActions = []string{"create", "edit", "archive", "delete", "noop"}
var memoryRisks = []string{"low", "medium", "high"}
var memoryTypes = []string{"channel_lore", "running_joke", "known_user_fact", "preference", "boundary"}

// StreamSummaryJSONSchema is the exact response_format.json_schema payload.
var StreamSummaryJSONSchema = map[string]any{
	"name":   "stream_summary_decision",
	"strict": true,
	"schema": map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"summary", "actions"},
		"properties": map[string]any{
			"summary": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []any{"headline", "recap", "highlights"},
				"properties": map[string]any{
					"headline": map[string]any{"type": "string", "maxLength": 120},
					"recap":    map[string]any{"type": "string", "maxLength": 2000},
					"highlights": map[string]any{
						"type":     "array",
						"items":    map[string]any{"type": "string", "maxLength": 500},
						"maxItems": 8,
					},
				},
			},
			"actions": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required": []any{
						"action", "type", "targetMemoryId", "summary", "content",
						"confidence", "risk", "reason", "evidence",
					},
					"properties": map[string]any{
						"action":         map[string]any{"type": "string", "enum": memoryActions},
						"type":           map[string]any{"type": "string", "enum": append(append([]string{}, memoryTypes...), "")},
						"targetMemoryId": map[string]any{"type": "string"},
						"summary":        map[string]any{"type": "string"},
						"content":        map[string]any{"type": "string"},
						"confidence":     map[string]any{"type": "number", "minimum": 0, "maximum": 1},
						"risk":           map[string]any{"type": "string", "enum": memoryRisks},
						"reason":         map[string]any{"type": "string"},
						"evidence": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "string"},
						},
					},
				},
			},
		},
	},
}

// ParseResult is the discriminated parse/validation result.
type ParseResult struct {
	OK         bool
	Data       SummaryOutput
	Error      string
	RawSnippet string
	Phase      string
}

var (
	markdownFencePattern = regexp.MustCompile(`(?s)^` + "```" + `(?:json)?\s*\n?([\s\S]*?)\n?\s*` + "```" + `$`)
	leadingFencePattern  = regexp.MustCompile(`^` + "```" + `(?:json)?\s*\n?`)
	trailingFencePattern = regexp.MustCompile(`(?s)\n?\s*` + "```" + `\s*$`)
)

func stripMarkdownFences(raw string) string {
	cleaned := TrimJSWhitespace(raw)
	if !strings.HasPrefix(cleaned, "```") {
		return cleaned
	}
	match := markdownFencePattern.FindStringSubmatch(cleaned)
	if len(match) > 1 && match[1] != "" {
		return TrimJSWhitespace(match[1])
	}
	cleaned = leadingFencePattern.ReplaceAllString(cleaned, "")
	cleaned = trailingFencePattern.ReplaceAllString(cleaned, "")
	return TrimJSWhitespace(cleaned)
}

func snippet(value string) string {
	return trimRuneLimit(value, 800)
}

func schemaIssue(issues *[]string, path, message string) {
	*issues = append(*issues, path+": "+message)
}

func isJSONObject(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok && object != nil
}

// ParseStreamSummaryResponse parses, strips markdown fences, and validates the
// stream summary output with the same required fields, bounds, defaults, and
// enums as StreamSummaryResponseSchema.
func ParseStreamSummaryResponse(raw string) ParseResult {
	if raw == "" {
		return ParseResult{
			OK:    false,
			Error: "Empty response from LLM",
			Phase: "empty",
		}
	}
	cleaned := stripMarkdownFences(raw)
	if cleaned == "" {
		return ParseResult{
			OK:         false,
			Error:      "Response was empty after stripping markdown fences",
			RawSnippet: snippet(raw),
			Phase:      "empty",
		}
	}
	var parsed any
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return ParseResult{
			OK:         false,
			Error:      "JSON parse error: " + err.Error(),
			RawSnippet: snippet(cleaned),
			Phase:      "json",
		}
	}
	root, ok := isJSONObject(parsed)
	if !ok {
		return ParseResult{
			OK:         false,
			Error:      "Response is not a JSON object",
			RawSnippet: snippet(cleaned),
			Phase:      "json",
		}
	}

	issues := make([]string, 0)
	output := SummaryOutput{
		Summary: SummaryText{Highlights: []string{}},
		Actions: []MemoryAction{},
	}

	summaryRaw, hasSummary := root["summary"]
	summaryObject, summaryOK := isJSONObject(summaryRaw)
	if !hasSummary {
		schemaIssue(&issues, "summary", "Required")
	} else if !summaryOK {
		schemaIssue(&issues, "summary", "Invalid input: expected object")
	} else {
		if value, exists := summaryObject["headline"]; !exists {
			schemaIssue(&issues, "summary.headline", "Required")
		} else if text, ok := value.(string); !ok {
			schemaIssue(&issues, "summary.headline", "Invalid input: expected string")
		} else if runeLen(text) < 1 {
			schemaIssue(&issues, "summary.headline", "String must contain at least 1 character(s)")
		} else if runeLen(text) > 120 {
			schemaIssue(&issues, "summary.headline", "String must contain at most 120 character(s)")
		} else {
			output.Summary.Headline = text
		}

		if value, exists := summaryObject["recap"]; !exists {
			schemaIssue(&issues, "summary.recap", "Required")
		} else if text, ok := value.(string); !ok {
			schemaIssue(&issues, "summary.recap", "Invalid input: expected string")
		} else if runeLen(text) < 1 {
			schemaIssue(&issues, "summary.recap", "String must contain at least 1 character(s)")
		} else if runeLen(text) > 2000 {
			schemaIssue(&issues, "summary.recap", "String must contain at most 2000 character(s)")
		} else {
			output.Summary.Recap = text
		}

		if value, exists := summaryObject["highlights"]; !exists {
			schemaIssue(&issues, "summary.highlights", "Required")
		} else if list, ok := value.([]any); !ok {
			schemaIssue(&issues, "summary.highlights", "Invalid input: expected array")
		} else {
			if len(list) > 8 {
				schemaIssue(&issues, "summary.highlights", "Too big: expected array to have <=8 items")
			}
			highlights := make([]string, 0, len(list))
			for index, item := range list {
				text, ok := item.(string)
				if !ok {
					schemaIssue(&issues, fmt.Sprintf("summary.highlights.%d", index), "Invalid input: expected string")
					continue
				}
				if runeLen(text) > 500 {
					schemaIssue(&issues, fmt.Sprintf("summary.highlights.%d", index), "String must contain at most 500 character(s)")
					continue
				}
				highlights = append(highlights, text)
			}
			output.Summary.Highlights = highlights
		}
	}

	actionsRaw, hasActions := root["actions"]
	if !hasActions {
		schemaIssue(&issues, "actions", "Required")
	} else if actionsList, ok := actionsRaw.([]any); !ok {
		schemaIssue(&issues, "actions", "Invalid input: expected array")
	} else {
		if len(actionsList) > 50 {
			schemaIssue(&issues, "actions", "Too big: expected array to have <=50 items")
		}
		actions := make([]MemoryAction, 0, len(actionsList))
		for index, item := range actionsList {
			prefix := fmt.Sprintf("actions.%d", index)
			actionObject, ok := isJSONObject(item)
			if !ok {
				schemaIssue(&issues, prefix, "Invalid input: expected object")
				continue
			}
			action := MemoryAction{
				Type:           "",
				TargetMemoryID: "",
				Summary:        "",
				Content:        "",
				Confidence:     0,
				Risk:           "low",
				Reason:         "",
				Evidence:       []string{},
			}
			valid := true
			actionValue, exists := actionObject["action"]
			if !exists {
				schemaIssue(&issues, prefix+".action", "Required")
				valid = false
			} else if text, ok := actionValue.(string); !ok {
				schemaIssue(&issues, prefix+".action", "Invalid input: expected string")
				valid = false
			} else if !containsString(memoryActions, text) {
				schemaIssue(&issues, prefix+".action", "Invalid option: expected one of "+strings.Join(memoryActions, "|"))
				valid = false
			} else {
				action.Action = text
			}

			if value, exists := actionObject["type"]; exists {
				if text, ok := value.(string); !ok {
					schemaIssue(&issues, prefix+".type", "Invalid input: expected string")
					valid = false
				} else {
					action.Type = text
				}
			}
			if value, exists := actionObject["targetMemoryId"]; exists {
				if text, ok := value.(string); !ok {
					schemaIssue(&issues, prefix+".targetMemoryId", "Invalid input: expected string")
					valid = false
				} else {
					action.TargetMemoryID = text
				}
			}
			if value, exists := actionObject["summary"]; exists {
				if text, ok := value.(string); !ok {
					schemaIssue(&issues, prefix+".summary", "Invalid input: expected string")
					valid = false
				} else {
					action.Summary = text
				}
			}
			if value, exists := actionObject["content"]; exists {
				if text, ok := value.(string); !ok {
					schemaIssue(&issues, prefix+".content", "Invalid input: expected string")
					valid = false
				} else {
					action.Content = text
				}
			}
			if value, exists := actionObject["confidence"]; exists {
				number, ok := jsonNumber(value)
				if !ok {
					schemaIssue(&issues, prefix+".confidence", "Invalid input: expected number")
					valid = false
				} else if number < 0 || number > 1 {
					schemaIssue(&issues, prefix+".confidence", "Number must be between 0 and 1")
					valid = false
				} else {
					action.Confidence = number
				}
			}
			if value, exists := actionObject["risk"]; exists {
				text, ok := value.(string)
				if !ok {
					schemaIssue(&issues, prefix+".risk", "Invalid input: expected string")
					valid = false
				} else if !containsString(memoryRisks, text) {
					schemaIssue(&issues, prefix+".risk", "Invalid option: expected one of "+strings.Join(memoryRisks, "|"))
					valid = false
				} else {
					action.Risk = text
				}
			}
			if value, exists := actionObject["reason"]; exists {
				if text, ok := value.(string); !ok {
					schemaIssue(&issues, prefix+".reason", "Invalid input: expected string")
					valid = false
				} else {
					action.Reason = text
				}
			}
			if value, exists := actionObject["evidence"]; exists {
				list, ok := value.([]any)
				if !ok {
					schemaIssue(&issues, prefix+".evidence", "Invalid input: expected array")
					valid = false
				} else {
					evidence := make([]string, 0, len(list))
					for evidenceIndex, entry := range list {
						text, ok := entry.(string)
						if !ok {
							schemaIssue(&issues, fmt.Sprintf("%s.evidence.%d", prefix, evidenceIndex), "Invalid input: expected string")
							valid = false
							continue
						}
						evidence = append(evidence, text)
					}
					action.Evidence = evidence
				}
			}
			if valid {
				actions = append(actions, action)
			}
		}
		output.Actions = actions
	}

	if len(issues) > 0 {
		return ParseResult{
			OK:         false,
			Error:      "Schema validation failed: " + strings.Join(issues, "; "),
			RawSnippet: snippet(cleaned),
			Phase:      "schema",
		}
	}
	return ParseResult{OK: true, Data: output}
}

func jsonNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return typed, true
	case float32:
		return jsonNumber(float64(typed))
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// SanitizeStreamSummaryResponse normalizes a parsed or raw summary response:
// trims text, clamps confidence, drops empty evidence, caps highlights at 8
// and actions at maxActions (defaulting to STREAM_MEMORY_SUMMARY_MAX_ACTIONS).
func SanitizeStreamSummaryResponse(response any, defaultHeadline, defaultRecap string, maxActions int) SummaryOutput {
	if maxActions <= 0 {
		maxActions = DefaultSummaryMaxActions
	}
	fallbackOutput := SummaryOutput{
		Summary: SummaryText{
			Headline:   defaultHeadline,
			Recap:      defaultRecap,
			Highlights: []string{},
		},
		Actions: []MemoryAction{},
	}

	switch typed := response.(type) {
	case SummaryOutput:
		return sanitizeStructuredSummary(typed, defaultHeadline, defaultRecap, maxActions)
	case *SummaryOutput:
		if typed != nil {
			return sanitizeStructuredSummary(*typed, defaultHeadline, defaultRecap, maxActions)
		}
		return fallbackOutput
	}

	root := doc.Map(response)
	if root == nil {
		return fallbackOutput
	}
	summaryMap := doc.Map(root, "summary")
	output := SummaryOutput{
		Summary: SummaryText{
			Headline:   defaultHeadline,
			Recap:      defaultRecap,
			Highlights: []string{},
		},
		Actions: []MemoryAction{},
	}
	if summaryMap != nil {
		if headline := NormalizeText(doc.Get(summaryMap, "headline")); headline != "" {
			output.Summary.Headline = headline
		}
		if recap := NormalizeText(doc.Get(summaryMap, "recap")); recap != "" {
			output.Summary.Recap = recap
		}
		highlights := make([]string, 0)
		for _, item := range doc.Array(summaryMap, "highlights") {
			text := NormalizeText(item)
			if text == "" {
				continue
			}
			highlights = append(highlights, text)
			if len(highlights) == 8 {
				break
			}
		}
		output.Summary.Highlights = highlights
	}
	for _, item := range doc.Array(root, "actions") {
		actionMap := doc.Map(item)
		if actionMap == nil {
			continue
		}
		action := MemoryAction{
			Action:         NormalizeText(doc.Get(actionMap, "action")),
			Type:           NormalizeText(doc.Get(actionMap, "type")),
			TargetMemoryID: NormalizeText(doc.Get(actionMap, "targetMemoryId")),
			Summary:        NormalizeText(doc.Get(actionMap, "summary")),
			Content:        NormalizeText(doc.Get(actionMap, "content")),
			Confidence:     normalizeConfidence(doc.Get(actionMap, "confidence")),
			Risk:           NormalizeText(doc.Get(actionMap, "risk")),
			Reason:         NormalizeText(doc.Get(actionMap, "reason")),
			Evidence:       []string{},
		}
		if action.Risk == "" {
			action.Risk = MemoryRiskLow
		}
		for _, evidence := range doc.Array(actionMap, "evidence") {
			text := NormalizeText(evidence)
			if text == "" {
				continue
			}
			action.Evidence = append(action.Evidence, text)
			if len(action.Evidence) == 8 {
				break
			}
		}
		output.Actions = append(output.Actions, action)
		if len(output.Actions) == maxActions {
			break
		}
	}
	return output
}

func sanitizeStructuredSummary(response SummaryOutput, defaultHeadline, defaultRecap string, maxActions int) SummaryOutput {
	output := SummaryOutput{
		Summary: SummaryText{
			Headline:   NormalizeText(response.Summary.Headline),
			Recap:      NormalizeText(response.Summary.Recap),
			Highlights: []string{},
		},
		Actions: []MemoryAction{},
	}
	if output.Summary.Headline == "" {
		output.Summary.Headline = defaultHeadline
	}
	if output.Summary.Recap == "" {
		output.Summary.Recap = defaultRecap
	}
	for _, item := range response.Summary.Highlights {
		text := NormalizeText(item)
		if text == "" {
			continue
		}
		output.Summary.Highlights = append(output.Summary.Highlights, text)
		if len(output.Summary.Highlights) == 8 {
			break
		}
	}
	for _, input := range response.Actions {
		action := MemoryAction{
			Action:         input.Action,
			Type:           NormalizeText(input.Type),
			TargetMemoryID: NormalizeText(input.TargetMemoryID),
			Summary:        NormalizeText(input.Summary),
			Content:        NormalizeText(input.Content),
			Confidence:     normalizeConfidence(input.Confidence),
			Risk:           input.Risk,
			Reason:         NormalizeText(input.Reason),
			Evidence:       []string{},
		}
		if action.Risk == "" {
			action.Risk = MemoryRiskLow
		}
		for _, item := range input.Evidence {
			text := NormalizeText(item)
			if text == "" {
				continue
			}
			action.Evidence = append(action.Evidence, text)
			if len(action.Evidence) == 8 {
				break
			}
		}
		output.Actions = append(output.Actions, action)
		if len(output.Actions) == maxActions {
			break
		}
	}
	return output
}

// MaxSummaryActions resolves STREAM_MEMORY_SUMMARY_MAX_ACTIONS with the
// baseline Math.max(5, Number(env || 24)) clamp.
func MaxSummaryActions(vars interface{ Get(string) string }) int {
	raw := ""
	if vars != nil {
		raw = vars.Get("STREAM_MEMORY_SUMMARY_MAX_ACTIONS")
	}
	value := float64(DefaultSummaryMaxActions)
	if raw != "" {
		value = parseJSNumber(raw)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		value = DefaultSummaryMaxActions
	}
	if value < MinSummaryMaxActions {
		value = MinSummaryMaxActions
	}
	return int(value)
}
