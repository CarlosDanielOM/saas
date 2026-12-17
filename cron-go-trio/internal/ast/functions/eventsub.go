package functions

import (
	"encoding/json"
	"math"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

type eventsubRead func(map[string]any) string

func registerEventsub(r *ast.Registry, _ Deps) error {
	entries := []struct {
		name        string
		read        eventsubRead
		description string
		keywords    []string
	}{
		{"ban.time", eventsubBanTime, "Timeout duration in seconds from a temporary ban event (banned_at and ends_at). Returns 0 for permanent bans or missing or invalid timestamps.", []string{"ban", "timeout", "duration", "seconds", "duracion", "segundos"}},
		{"twitch.modiversary", eventsubCount("modiversary.months"), "Number of months the viewer has been a moderator, from modiversary.months. Returns 0 when no valid moderator anniversary is present.", []string{"modiversary", "moderator anniversary", "moderator months", "aniversario de moderación", "meses de moderador"}},
		{"twitch.streak", eventsubCount("watch_streak.streak_count"), "Watch streak count from the current chat notification (watch_streak.streak_count). Returns 0 when no valid watch streak is present.", []string{"watch streak", "stream streak", "consecutive broadcasts", "racha", "racha de streams"}},
		{"raid.channel", eventsubRaid(true), "Display name of the channel raiding us (raid event data).", []string{"raid", "who raids", "quien raidea", "canal del raid"}},
		{"raid.login", eventsubRaid(false), "Login name of the channel raiding us (raid event data).", []string{"raid login", "login del raid"}},
		{"raid.viewers", eventsubNumber("viewers"), "Number of viewers brought by the incoming raid (raid event data).", []string{"raid viewers", "viewers del raid", "cuantos en el raid"}},
		{"cheer.amount", eventsubBits, "Bits amount of the current cheer event.", []string{"bits", "cheer", "cuantos bits"}},
		{"cheer.message", eventsubMessage, "Text message attached to the current cheer event.", []string{"cheer message", "mensaje del cheer"}},
		{"sub.tier", eventsubTier, "Subscription tier of the current sub event (Prime, Tier 1, Tier 2, Tier 3).", []string{"sub tier", "tier de sub", "nivel de suscripcion"}},
		{"sub.months", eventsubNumber("cumulative_months", "streak_months", "months"), "Cumulative subscription months of the current sub event.", []string{"sub months", "meses de sub", "antiguedad sub"}},
		{"gifted.user", eventsubText("unknown", "recipient_user_name", "recipient_user_login", "user_name", "user_login"), "Recipient username of a gifted subscription event.", []string{"gifted sub", "sub regalada", "quien recibio el gift"}},
		{"gift.count", eventsubGiftCount, "Number of subscriptions in one gift (a gift bomb of 5 subs is 5). 0 when the event is not a gift.", []string{"gift bomb", "gifted subs", "subs regaladas", "cuantas subs regalo"}},
		{"hypetrain.progress", eventsubNumber("progress", "total", "goal"), "Current hype train progress points.", []string{"hype train", "tren del hype", "progreso"}},
		{"hypetrain.level", eventsubNumber("level"), "Current hype train level.", []string{"hype train level", "nivel del hype train"}},
		{"hypetrain.end", eventsubText("unknown", "ends_at", "ended_at", "cooldown_ends_at"), "End time of the current hype train.", []string{"hype train end", "fin del hype train"}},
		{"shoutout.channel", eventsubText("unknown", "from_broadcaster_user_name", "from_broadcaster_user_login", "broadcaster_user_name", "broadcaster_user_login"), "Target channel of a shoutout event.", []string{"shoutout", "canal del shoutout"}},
		{"reward.input", eventsubText("", "user_input", "reward_input"), "User input text from a channel point reward redemption.", []string{"reward input", "user input", "texto del canje", "input de la recompensa"}},
	}
	for _, entry := range entries {
		meta := ast.Metadata{Description: entry.description, Syntax: entry.name, Category: "event-data", Examples: []string{entry.name}, Keywords: entry.keywords, Surfaces: []ast.Surface{ast.SurfaceAuthoring}}
		h := func(c *ast.Call) (ast.Value, error) { return entry.read(c.Exec.EventData), nil }
		if err := r.Register(entry.name, h, &meta); err != nil {
			return err
		}
		if entry.name == "reward.input" {
			meta.AliasOf = entry.name
			if err := r.Register("redemption.input", h, &meta); err != nil {
				return err
			}
		}
	}
	return nil
}

// Test trimmed text for presence but preserve the exact event value.
func eventsubText(fallback string, keys ...string) eventsubRead {
	return func(data map[string]any) string {
		for _, k := range keys {
			if s, ok := data[k].(string); ok && ast.Trim(s) != "" {
				return s
			}
		}
		return fallback
	}
}

func eventsubRaid(display bool) eventsubRead {
	return func(data map[string]any) string {
		prefix := "from_broadcaster_user_"
		if data["raid_direction"] == "outgoing" {
			prefix = "to_broadcaster_user_"
		}
		if display {
			return eventsubText("unknown", prefix+"name", prefix+"login")(data)
		}
		return eventsubText("unknown", prefix+"login")(data)
	}
}

// EventSub accepts numeric strings in flat fields only. Nested notices
// require a JSON number and must never coerce booleans or arrays.
func eventsubNumeric(v any) (float64, bool) {
	switch v.(type) {
	case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number:
		return doc.Float(v), true
	}
	return 0, false
}

func eventsubFirstNumber(data map[string]any, keys ...string) float64 {
	for _, k := range keys {
		n, ok := eventsubNumeric(data[k])
		if s, isText := data[k].(string); isText {
			n, ok = doc.StringToNumber(s), true
		}
		if ok && doc.IsFinite(n) {
			return n
		}
	}
	return 0
}

func eventsubNumber(keys ...string) eventsubRead {
	return func(data map[string]any) string { return doc.FormatNumber(eventsubFirstNumber(data, keys...)) }
}

func eventsubSafeCount(n float64) string {
	if n > 0 && n <= 9007199254740991 && n == math.Trunc(n) {
		return doc.FormatNumber(n)
	}
	return "0"
}

func eventsubCount(field string) eventsubRead {
	return func(data map[string]any) string {
		n, _ := eventsubNumeric(doc.Get(data, field))
		return eventsubSafeCount(n)
	}
}

func eventsubGiftCount(data map[string]any) string {
	return eventsubSafeCount(eventsubFirstNumber(data, "total"))
}

func eventsubBits(data map[string]any) string {
	if n, ok := eventsubNumeric(doc.Get(data, "cheer.bits")); ok {
		return doc.FormatNumber(n)
	}
	return doc.FormatNumber(eventsubFirstNumber(data, "bits"))
}

func eventsubMessage(data map[string]any) string {
	if s, ok := doc.Get(data, "message.text").(string); ok {
		return s
	}
	return eventsubText("", "message")(data)
}

func eventsubPrime(data map[string]any) bool {
	for _, key := range []string{"is_prime", "prime", "is_prime_sub"} {
		switch v := data[key].(type) {
		case bool:
			return v
		case string:
			switch ast.Lower(ast.Trim(v)) {
			case "true":
				return true
			case "false":
				return false
			}
		}
	}
	return false
}

func eventsubTier(data map[string]any) string {
	raw := eventsubText("unknown", "tier", "sub_tier", "subscription_tier")(data)
	tier := strings.Map(func(r rune) rune {
		if ast.IsSpace(r) || r == '_' || r == '-' {
			return -1
		}
		return r
	}, ast.Lower(raw))
	plan := eventsubText("", "sub_plan_name", "plan_name", "subscription_plan_name")(data)
	if eventsubPrime(data) || tier == "prime" || strings.Contains(ast.Lower(plan), "prime") {
		return "Prime"
	}
	switch tier {
	case "1000", "tier1":
		return "Tier 1"
	case "2000", "tier2":
		return "Tier 2"
	case "3000", "tier3":
		return "Tier 3"
	}
	return raw
}

func eventsubBanTime(data map[string]any) string {
	if data["is_permanent"] != false {
		return "0"
	}
	start, ok := doc.ParseISO(doc.String(data, "banned_at"))
	end, valid := doc.ParseISO(doc.String(data, "ends_at"))
	const maxMillis = 8640000000000000
	if !ok || !valid || start.UnixMilli() < -maxMillis || end.UnixMilli() > maxMillis || !end.After(start) {
		return "0"
	}
	return eventsubSafeCount(math.Round(float64(end.UnixMilli()-start.UnixMilli()) / 1000))
}
