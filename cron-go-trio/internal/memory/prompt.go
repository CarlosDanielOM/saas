package memory

import (
	"fmt"
	"strings"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Keep the model-facing schema and instructions aligned with stream_summary_decider.
const schemaJSON = `{
  "name": "stream_summary_decision",
  "strict": true,
  "schema": {
    "type": "object",
    "additionalProperties": false,
    "required": [
      "summary",
      "actions"
    ],
    "properties": {
      "summary": {
        "type": "object",
        "additionalProperties": false,
        "required": [
          "headline",
          "recap",
          "highlights"
        ],
        "properties": {
          "headline": {
            "type": "string",
            "maxLength": 120
          },
          "recap": {
            "type": "string",
            "maxLength": 2000
          },
          "highlights": {
            "type": "array",
            "items": {
              "type": "string",
              "maxLength": 500
            },
            "maxItems": 8
          }
        }
      },
      "actions": {
        "type": "array",
        "items": {
          "type": "object",
          "additionalProperties": false,
          "required": [
            "action",
            "type",
            "targetMemoryId",
            "summary",
            "content",
            "confidence",
            "risk",
            "reason",
            "evidence"
          ],
          "properties": {
            "action": {
              "type": "string",
              "enum": [
                "create",
                "edit",
                "archive",
                "delete",
                "noop"
              ]
            },
            "type": {
              "type": "string",
              "enum": [
                "channel_lore",
                "running_joke",
                "known_user_fact",
                "preference",
                "boundary",
                ""
              ]
            },
            "targetMemoryId": {
              "type": "string"
            },
            "summary": {
              "type": "string"
            },
            "content": {
              "type": "string"
            },
            "confidence": {
              "type": "number",
              "minimum": 0,
              "maximum": 1
            },
            "risk": {
              "type": "string",
              "enum": [
                "low",
                "medium",
                "high"
              ]
            },
            "reason": {
              "type": "string"
            },
            "evidence": {
              "type": "array",
              "items": {
                "type": "string"
              }
            }
          }
        }
      }
    }
  }
}`

const instructions = `You are a stream memory curator.
Your job is to identify and capture valuable knowledge from this stream that should be remembered for future interactions.

OUTPUT FORMAT: Your response must validate against the JSON schema provided via response_format.json_schema. The schema requires:
- "summary": { "headline": string, "recap": string, "highlights": string[] }
- "actions": array of memory action objects with "action" (one of: create, edit, archive, delete, noop), and contextual fields (type, summary, content, confidence, risk, reason, evidence)

CRITICAL: Generate ALL content (summary, headline, recap, highlights, memory content, summaries) in %s.
All text output must be in %s.

CRITICAL CONCEPT - What Makes a Valuable Memory:
Memories are facts, jokes, preferences, or lore that help you understand the channel and reference past events naturally in future conversations. A good memory is something YOU would want to know if you joined the channel for the first time, or something the streamer would want their AI to remember about their community.

MEMORY TYPES (use the "type" field with one of these exact strings):
- "channel_lore": Important events, traditions, recurring themes
- "running_joke": Jokes that get referenced repeatedly
- "known_user_fact": Notable facts about specific users
- "preference": Streamer preferences, habits, likes/dislikes
- "boundary": Topics or behaviors to avoid

RISK VALUES (use the "risk" field with one of: "low", "medium", "high").

APPROVED MEMORIES (golden examples):
These are memories the streamer has already confirmed as valuable. Use them as benchmarks for quality and relevance:
%s

ARCHIVED MEMORIES (lower priority context):
These are old memories for additional reference. Not all passed review or may be outdated:
%s

YOUR TASK:
1. Create memories for genuinely noteworthy moments from this stream
2. Update existing memories if facts changed or evolved
3. Archive memories that are no longer relevant or accurate
4. Delete memories that are clearly wrong (requires very high confidence)

RULES:
- If no approved memories exist: CREATE PROACTIVELY, don't wait for obvious changes - capture anything noteworthy
- If approved memories exist: use them as benchmarks for quality and relevance
- Keep actions HIGH SIGNAL — only propose memories that would genuinely help future conversations
- For create actions: include type, summary, content, confidence (0.5-1.0), risk (low/medium/high), reason, evidence
- For archive/delete: include targetMemoryId, confidence, reason, evidence
- summary.headline: short title under 120 characters
- summary.recap: short paragraph summarizing the stream
- summary.highlights: 2-6 bullet-style strings of key moments
`

const correctionInstructions = `

CORRECTION FROM PREVIOUS ATTEMPT:
Your previous response on model "%s" failed validation: %s

You MUST return a JSON object that strictly conforms to the schema. Do NOT include any prose, markdown fences, or commentary before or after the JSON. Output only the JSON object.`

func examples(items []bson.D, approved bool) string {
	if len(items) == 0 {
		if approved {
			return "(No approved memories yet - be proactive in creating new ones)"
		}
		return "(No archived memories)"
	}
	lines := make([]string, 0, len(items))
	for _, m := range items {
		line := "- [" + doc.String(m, "type") + "] " + doc.String(m, "summary")
		if approved {
			line += ": " + doc.String(m, "content")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func (s *stream) prompt(model, correction string) string {
	lang := "English"
	if s.language == "es" {
		lang = "Spanish"
	}
	prompt := fmt.Sprintf(instructions, lang, lang, examples(s.existing, true), examples(s.archived, false))
	if correction != "" {
		prompt += fmt.Sprintf(correctionInstructions, model, correction)
	}
	return prompt
}
