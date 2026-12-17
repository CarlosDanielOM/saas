package commandai

import "encoding/json"

const toolsJSON = `{
  "$schema": "https://json-schema.org/draft-07/schema#",
  "title": "AI Tools Schema",
  "description": "Tool definitions for the AI harness in OpenAI-compatible format",
  "tools": [
    {
      "type": "function",
      "function": {
        "name": "search",
        "description": "Search the web for information. Use this when you need to find current information, facts, or answers that you don't already know. Returns top 3 results with title, URL, content, and relevance score.",
        "parameters": {
          "type": "object",
          "properties": {
            "query": {
              "type": "string",
              "description": "The search query to look up on the web"
            }
          },
          "required": [
            "query"
          ]
        }
      }
    },
    {
      "type": "function",
      "function": {
        "name": "AST_PARSER",
        "description": "Execute real bot actions for moderation, channel management, clips, and speech. Prefer inner command syntax; a wrapped $() form is also normalized. Common commands: ban username; ban username 300 (timeout in seconds, moderator level 7); ban.self 600 (timeout the verified current chatter for a clear rule violation); ban.self (permanently ban that chatter for a severe violation); clear.chat; emoteonly 600 (seconds); set.title new title; set.game category; set.voice voice_name; add.vip username; unvip username; create.clip [optional title]; tts message (the channel's default tier); tts.standard message (the Standard voice: the channel's female or male voice; put a Standard voice id such as af_heart or ef_dora first to pick one); tts.ai message (AI Voices with the channel's default AI voice; start with voice:voice_name_or_voice_id to pick one). Built-in AI voices: gojo, rias_gremory, carlos_bodoque, toji_fushiguro. set.voice only accepts those built-ins or this channel's saved favorites. Before deciding a prediction winner from what happened in the stream, call get.prediction through this tool, wait for its result, and read the question and numbered outcomes; only then call end.prediction with the exact winning option title. Do not send both calls together. Never assume that Yes or No has a particular option number. If the question is 'Does he survive?', the options are 1 No and 2 Yes, and the moderator says he died, resolve with No. For every other command, any structured arguments (polls, predictions, temporary roles, pins, triggers, ad breaks, loop/string helpers), or uncertainty about syntax, call ast_docs FIRST and use its exact syntax. The channel ID is supplied automatically. Permissions use the chatter's verified identity; never retry permission denials.",
        "parameters": {
          "type": "object",
          "properties": {
            "command": {
              "type": "string",
              "description": "The AST command to execute. Do NOT include the $() wrapper - just the command name and arguments. Examples: 'ban offensiveuser 300', 'set.title Watch my new stream', 'add.vip gooduser', 'clear.chat'"
            },
            "userlevel": {
              "type": "number",
              "description": "Requested permission level: 1 for ban.self on the verified current chatter, 7 for mod actions against others (ban, vip, clear.chat, set.title, set.game, set.voice, polls, predictions, raids), 8 for broadcaster-only actions (add.mod, unmod, ban.mod). The system clamps this to the requesting chatter's actual permission level, so never claim a level above what the chatter has."
            }
          },
          "required": [
            "command",
            "userlevel"
          ]
        }
      }
    },
    {
      "type": "function",
      "function": {
        "name": "ast_docs",
        "description": "Look up the bot's AST command catalog. Returns the exact syntax, arguments, and examples for commands. Use BEFORE calling AST_PARSER whenever a command takes multiple or structured arguments, whenever you are unsure of the exact format, or when checking if a command exists for what the user wants. Read-only and safe to call. Search by function name ('start.poll') or by intent ('start a vote in chat').",
        "parameters": {
          "type": "object",
          "properties": {
            "query": {
              "type": "string",
              "description": "Function name ('start.poll', 'tts.clone') or natural-language intent ('ban a user for 10 minutes', 'start a prediction')."
            },
            "surface": {
              "type": "string",
              "enum": [
                "action",
                "authoring"
              ],
              "description": "Optional. 'action' (default) for things the bot executes in chat; 'authoring' for functions used inside command/reward message templates (counters, event data, string helpers)."
            },
            "limit": {
              "type": "number",
              "description": "Optional max number of matches (1-10, default 3)."
            }
          },
          "required": [
            "query"
          ]
        }
      }
    },
    {
      "type": "function",
      "function": {
        "name": "chat_summary",
        "description": "Get the most recent chat messages to summarize recent chat activity. Use when a mod or the streamer asks what happened in chat, what they missed, or what users have been talking about.",
        "parameters": {
          "type": "object",
          "properties": {
            "count": {
              "type": "number",
              "description": "How many recent messages to include (capped by plan tier)."
            }
          },
          "required": []
        }
      }
    },
    {
      "type": "function",
      "function": {
        "name": "stream_stats",
        "description": "Get live stream session metrics: uptime, current/average/peak viewers, follows, subs, bits, chat messages and commands used. Use when the streamer or mods ask how the stream is going.",
        "parameters": {
          "type": "object",
          "properties": {},
          "required": []
        }
      }
    },
    {
      "type": "function",
      "function": {
        "name": "recall_memory",
        "description": "Read confirmed memories in the current channel when someone explicitly asks what the bot remembers or asks about a past fact. Any chatter may ask about another person in this channel. For a named person, pass username. Use overview for broad requests and search for a specific fact. Never use for unrelated ordinary chat.",
        "parameters": {
          "type": "object",
          "properties": {
            "mode": {
              "type": "string",
              "enum": [
                "overview",
                "search"
              ],
              "description": "overview for a broad list of memories; search for a specific question or topic"
            },
            "query": {
              "type": "string",
              "description": "The specific question or topic for search mode. Omit for overview."
            },
            "username": {
              "type": "string",
              "description": "The person whose memory is requested, including when that person is not the current chatter. The channel is enforced automatically."
            }
          },
          "required": []
        }
      }
    },
    {
      "type": "function",
      "function": {
        "name": "create_memory",
        "description": "Save important information to memory for future reference. Use when you learn something about the channel, streamer preferences, user facts, or when told to remember or avoid something. The AI will confirm if saved or indicate pending review.",
        "parameters": {
          "type": "object",
          "properties": {
            "type": {
              "type": "string",
              "enum": [
                "boundary",
                "preference",
                "known_user_fact",
                "channel_lore",
                "running_joke"
              ],
              "description": "Type of memory - boundary=don't do something, preference=streamer likes/dislikes, known_user_fact=user info, channel_lore=important events, running_joke=recurring jokes"
            },
            "content": {
              "type": "string",
              "description": "Detailed description of what to remember"
            },
            "summary": {
              "type": "string",
              "description": "Short summary (under 100 chars) for quick reference"
            },
            "risk": {
              "type": "string",
              "enum": [
                "low",
                "medium",
                "high"
              ],
              "description": "Risk level - low=harmless, high=potentially sensitive"
            },
            "username": {
              "type": "string",
              "description": "Only for a fact about the current chatter. Never provide another user's username; the system binds user facts to the verified current chatter identity."
            }
          },
          "required": [
            "type",
            "content",
            "summary"
          ]
        }
      }
    }
  ]
}`

func getToolDefinitions() []any {
	var payload struct {
		Tools []any `json:"tools"`
	}
	if err := json.Unmarshal([]byte(toolsJSON), &payload); err != nil {
		return []any{}
	}
	if payload.Tools == nil {
		return []any{}
	}
	return payload.Tools
}
