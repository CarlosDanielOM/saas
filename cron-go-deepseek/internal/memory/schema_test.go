package memory

import (
	"strings"
	"testing"

	"dimacron/internal/platform"
)

func TestParseStreamSummaryMultibyteAndMarkdownFences(t *testing.T) {
	raw := "```json\n" + `{
		"summary": {
			"headline": "¡Resumen del stream 🎬 — 日本語",
			"recap": "Chat lleno de café, música y emojis 🚀✨",
			"highlights": ["Café ☕", "日本語のリマインダー", "emoji 🎉"]
		},
		"actions": [
			{"action":"create","type":"channel_lore","targetMemoryId":"","summary":"☕ tradición","content":"El chat siempre pide café ☕","confidence":0.85,"risk":"low","reason":"repetido","evidence":["uno 🎬","dos ñ"]}
		]
	}` + "\n```"
	result := ParseStreamSummaryResponse(raw)
	if !result.OK {
		t.Fatalf("expected valid parse, got %+v", result)
	}
	if result.Data.Summary.Headline != "¡Resumen del stream 🎬 — 日本語" {
		t.Fatalf("headline = %q", result.Data.Summary.Headline)
	}
	if len(result.Data.Actions) != 1 || result.Data.Actions[0].Confidence != 0.85 {
		t.Fatalf("actions = %+v", result.Data.Actions)
	}
	if got := result.Data.Actions[0].Evidence[0]; got != "uno 🎬" {
		t.Fatalf("evidence = %q", got)
	}
}

func TestParseStreamSummaryRejectsSchemaAndJson(t *testing.T) {
	empty := ParseStreamSummaryResponse("")
	if empty.OK || empty.Phase != "empty" {
		t.Fatalf("empty = %+v", empty)
	}
	malformed := ParseStreamSummaryResponse("{\"summary\":")
	if malformed.OK || malformed.Phase != "json" || malformed.RawSnippet == "" {
		t.Fatalf("malformed = %+v", malformed)
	}
	array := ParseStreamSummaryResponse("[]")
	if array.OK || array.Phase != "json" {
		t.Fatalf("array = %+v", array)
	}
	badAction := ParseStreamSummaryResponse(`{"summary":{"headline":"h","recap":"r","highlights":[]},"actions":[{"action":"merge"}]}`)
	if badAction.OK || badAction.Phase != "schema" || !strings.Contains(badAction.Error, "action") {
		t.Fatalf("badAction = %+v", badAction)
	}
	tooConfident := ParseStreamSummaryResponse(`{"summary":{"headline":"h","recap":"r","highlights":[]},"actions":[{"action":"create","confidence":1.5}]}`)
	if tooConfident.OK || tooConfident.Phase != "schema" || !strings.Contains(tooConfident.Error, "confidence") {
		t.Fatalf("bad confidence = %+v", tooConfident)
	}
	tooLongHeadline := ParseStreamSummaryResponse(`{"summary":{"headline":"` + strings.Repeat("あ", 121) + `","recap":"r","highlights":[]},"actions":[]}`)
	if tooLongHeadline.OK || tooLongHeadline.Phase != "schema" {
		t.Fatalf("rune max should reject 121 chars: %+v", tooLongHeadline)
	}
	atLimitHeadline := ParseStreamSummaryResponse(`{"summary":{"headline":"` + strings.Repeat("あ", 120) + `","recap":"r","highlights":[]},"actions":[]}`)
	if !atLimitHeadline.OK {
		t.Fatalf("120 multibyte runes should pass rune bound: %+v", atLimitHeadline)
	}
}

func TestSanitizeStreamSummaryBoundsAndDefaults(t *testing.T) {
	output := SanitizeStreamSummaryResponse(map[string]any{
		"summary": map[string]any{
			"headline":   "  ",
			"recap":      "",
			"highlights": []any{" uno ", "", "dos 🎬", "tres", "cuatro", "cinco", "seis", "siete", "ocho", "nueve"},
		},
		"actions": []any{
			map[string]any{"action": "create", "type": " channel_lore ", "confidence": 5, "risk": "", "evidence": []any{" a ", "", "b🎬"}},
			map[string]any{"action": "noop", "confidence": -2},
		},
	}, "HEADLINE", "RECAP", 1)
	if output.Summary.Headline != "HEADLINE" || output.Summary.Recap != "RECAP" {
		t.Fatalf("defaults = %+v", output.Summary)
	}
	if len(output.Summary.Highlights) != 8 || output.Summary.Highlights[1] != "dos 🎬" {
		t.Fatalf("highlights = %+v", output.Summary.Highlights)
	}
	if len(output.Actions) != 1 {
		t.Fatalf("maxActions cap = %d", len(output.Actions))
	}
	action := output.Actions[0]
	if action.Type != "channel_lore" || action.Confidence != 1 || action.Risk != "low" {
		t.Fatalf("action = %+v", action)
	}
	if len(action.Evidence) != 2 || action.Evidence[1] != "b🎬" {
		t.Fatalf("evidence = %+v", action.Evidence)
	}
	if got := MaxSummaryActions(platform.MapVars{}); got != 24 {
		t.Fatalf("default max actions = %d", got)
	}
	if got := MaxSummaryActions(platform.MapVars{"STREAM_MEMORY_SUMMARY_MAX_ACTIONS": "2"}); got != 5 {
		t.Fatalf("clamped max actions = %d", got)
	}
}

func TestStreamSummaryJSONSchemaShape(t *testing.T) {
	if StreamSummaryJSONSchema["name"] != "stream_summary_decision" || StreamSummaryJSONSchema["strict"] != true {
		t.Fatalf("schema root = %#v", StreamSummaryJSONSchema)
	}
	root := StreamSummaryJSONSchema["schema"].(map[string]any)
	properties := root["properties"].(map[string]any)
	actions := properties["actions"].(map[string]any)
	items := actions["items"].(map[string]any)
	actionProperties := items["properties"].(map[string]any)
	enum := actionProperties["action"].(map[string]any)["enum"].([]string)
	if strings.Join(enum, ",") != "create,edit,archive,delete,noop" {
		t.Fatalf("action enum = %v", enum)
	}
}
