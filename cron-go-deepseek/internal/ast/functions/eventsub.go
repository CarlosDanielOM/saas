package functions

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
)

func chatEventsubEventData(call *ast.Call) map[string]any {
	if call == nil || call.Context == nil || call.Context.EventData == nil {
		return map[string]any{}
	}
	return call.Context.EventData
}

func chatEventsubStringField(eventData map[string]any, keys ...string) string {
	for _, key := range keys {
		value, exists := eventData[key]
		if !exists {
			continue
		}
		text, ok := value.(string)
		if ok && chatTrimJS(text) != "" {
			return text
		}
	}
	return ""
}

func chatEventsubNumberField(eventData map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		value, exists := eventData[key]
		if !exists {
			continue
		}
		if number, ok := chatNumberValue(value); ok && !math.IsNaN(number) && !math.IsInf(number, 0) {
			return number, true
		}
		if text, ok := value.(string); ok {
			parsed, okParse := ParseJavascriptNumber(text)
			if okParse && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
				return parsed, true
			}
		}
	}
	return 0, false
}

func chatEventsubBooleanField(eventData map[string]any, keys ...string) bool {
	for _, key := range keys {
		value, exists := eventData[key]
		if !exists {
			continue
		}
		if flag, ok := value.(bool); ok {
			return flag
		}
		if text, ok := value.(string); ok {
			normalized := strings.ToLower(chatTrimJS(text))
			if normalized == "true" {
				return true
			}
			if normalized == "false" {
				return false
			}
		}
	}
	return false
}

func chatEventsubObjectMap(value any) (map[string]any, bool) {
	switch object := value.(type) {
	case map[string]any:
		if object == nil {
			return nil, false
		}
		return object, true
	case map[string]string:
		if object == nil {
			return nil, false
		}
		out := make(map[string]any, len(object))
		for key, item := range object {
			out[key] = item
		}
		return out, true
	case bson.M:
		if object == nil {
			return nil, false
		}
		return map[string]any(object), true
	default:
		return nil, false
	}
}

func chatEventsubStripTierWhitespace(value string) string {
	var builder strings.Builder
	builder.Grow(len(value))
	for _, r := range strings.ToLower(value) {
		if chatJSSpace(r) || r == '_' || r == '-' {
			continue
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

func chatEventsubFormatSubscriptionTier(eventData map[string]any) string {
	rawTier := chatEventsubStringField(eventData, "tier", "sub_tier", "subscription_tier")
	normalizedTier := chatEventsubStripTierWhitespace(chatTrimJS(rawTier))
	planName := strings.ToLower(chatTrimJS(chatEventsubStringField(eventData, "sub_plan_name", "plan_name", "subscription_plan_name")))
	isPrime := chatEventsubBooleanField(eventData, "is_prime", "prime", "is_prime_sub") ||
		normalizedTier == "prime" ||
		strings.Contains(planName, "prime")
	if isPrime {
		return "Prime"
	}
	switch normalizedTier {
	case "1000", "tier1":
		return "Tier 1"
	case "2000", "tier2":
		return "Tier 2"
	case "3000", "tier3":
		return "Tier 3"
	default:
		if rawTier != "" {
			return rawTier
		}
		return "unknown"
	}
}

func chatEventsubSafeInteger(value any) (int64, bool) {
	number, ok := chatNumberValue(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	if math.Trunc(number) != number || number < 0 || number > 9007199254740991 {
		return 0, false
	}
	return int64(number), true
}

func chatEventsubSafeIntegerString(value any) string {
	number, ok := chatEventsubSafeInteger(value)
	if !ok {
		return "0"
	}
	return strconv.FormatInt(number, 10)
}

func chatEventsubRaidViewersHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	viewers, ok := chatEventsubNumberField(chatEventsubEventData(call), "viewers")
	if !ok {
		return "0", nil
	}
	return chatFormatNumber(viewers), nil
}

func chatEventsubRaidChannelHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	eventData := chatEventsubEventData(call)
	keys := []string{"from_broadcaster_user_name", "from_broadcaster_user_login"}
	if direction, ok := eventData["raid_direction"].(string); ok && direction == "outgoing" {
		keys = []string{"to_broadcaster_user_name", "to_broadcaster_user_login"}
	}
	if channelName := chatEventsubStringField(eventData, keys...); channelName != "" {
		return channelName, nil
	}
	return "unknown", nil
}

func chatEventsubRaidLoginHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	eventData := chatEventsubEventData(call)
	if direction, ok := eventData["raid_direction"].(string); ok && direction == "outgoing" {
		if login := chatEventsubStringField(eventData, "to_broadcaster_user_login"); login != "" {
			return login, nil
		}
		return "unknown", nil
	}
	if login := chatEventsubStringField(eventData, "from_broadcaster_user_login"); login != "" {
		return login, nil
	}
	return "unknown", nil
}

func chatEventsubCheerAmountHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	eventData := chatEventsubEventData(call)
	if cheerRaw, exists := eventData["cheer"]; exists {
		if cheer, ok := chatEventsubObjectMap(cheerRaw); ok {
			if bitsRaw, hasBits := cheer["bits"]; hasBits {
				if bits, okNumber := chatNumberValue(bitsRaw); okNumber {
					return ValueString(bits), nil
				}
			}
		}
	}
	if bits, ok := chatEventsubNumberField(eventData, "bits"); ok {
		return chatFormatNumber(bits), nil
	}
	return "0", nil
}

func chatEventsubCheerMessageHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	eventData := chatEventsubEventData(call)
	if messageRaw, exists := eventData["message"]; exists {
		if messageData, ok := chatEventsubObjectMap(messageRaw); ok {
			if text, okText := messageData["text"].(string); okText {
				return text, nil
			}
		}
	}
	return chatEventsubStringField(eventData, "message"), nil
}

func chatEventsubSubTierHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	return chatEventsubFormatSubscriptionTier(chatEventsubEventData(call)), nil
}

func chatEventsubSubMonthsHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	months, ok := chatEventsubNumberField(chatEventsubEventData(call), "cumulative_months", "streak_months", "months")
	if !ok {
		return "0", nil
	}
	return chatFormatNumber(months), nil
}

func chatEventsubWatchStreakHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	raw, exists := chatEventsubEventData(call)["watch_streak"]
	if !exists {
		return "0", nil
	}
	watchStreak, ok := chatEventsubObjectMap(raw)
	if !ok {
		return "0", nil
	}
	return chatEventsubSafeIntegerString(watchStreak["streak_count"]), nil
}

func chatEventsubModiversaryHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	raw, exists := chatEventsubEventData(call)["modiversary"]
	if !exists {
		return "0", nil
	}
	modiversary, ok := chatEventsubObjectMap(raw)
	if !ok {
		return "0", nil
	}
	return chatEventsubSafeIntegerString(modiversary["months"]), nil
}

func chatEventsubParseTimeMillis(value string) (int64, bool) {
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		time.RFC1123,
		time.RFC1123Z,
		time.RFC822,
		time.RFC822Z,
		time.ANSIC,
		"2006-01-02",
	}
	for _, layout := range layouts {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

func chatEventsubBanTimeHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	eventData := chatEventsubEventData(call)
	permanentRaw, hasPermanent := eventData["is_permanent"]
	if !hasPermanent {
		return "0", nil
	}
	permanent, isBool := permanentRaw.(bool)
	if !isBool || permanent {
		return "0", nil
	}
	start := chatEventsubStringField(eventData, "banned_at")
	end := chatEventsubStringField(eventData, "ends_at")
	if start == "" || end == "" {
		return "0", nil
	}
	startMillis, okStart := chatEventsubParseTimeMillis(start)
	endMillis, okEnd := chatEventsubParseTimeMillis(end)
	if !okStart || !okEnd || endMillis <= startMillis {
		return "0", nil
	}
	milliseconds := endMillis - startMillis
	seconds := int64(math.Floor(float64(milliseconds)/1000 + 0.5))
	if seconds < 0 || float64(seconds) > 9007199254740991 {
		return "0", nil
	}
	return strconv.FormatInt(seconds, 10), nil
}

func chatEventsubGiftCountHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	total, ok := chatEventsubNumberField(chatEventsubEventData(call), "total")
	if !ok {
		return "0", nil
	}
	integer, okInteger := chatEventsubSafeInteger(total)
	if !okInteger || integer <= 0 {
		return "0", nil
	}
	return strconv.FormatInt(integer, 10), nil
}

func chatEventsubGiftedUserHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	user := chatEventsubStringField(chatEventsubEventData(call),
		"recipient_user_name", "recipient_user_login", "user_name", "user_login")
	if user != "" {
		return user, nil
	}
	return "unknown", nil
}

func chatEventsubHypeTrainProgressHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	progress, ok := chatEventsubNumberField(chatEventsubEventData(call), "progress", "total", "goal")
	if !ok {
		return "0", nil
	}
	return chatFormatNumber(progress), nil
}

func chatEventsubHypeTrainLevelHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	level, ok := chatEventsubNumberField(chatEventsubEventData(call), "level")
	if !ok {
		return "0", nil
	}
	return chatFormatNumber(level), nil
}

func chatEventsubHypeTrainEndHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	endAt := chatEventsubStringField(chatEventsubEventData(call), "ends_at", "ended_at", "cooldown_ends_at")
	if endAt != "" {
		return endAt, nil
	}
	return "unknown", nil
}

func chatEventsubShoutoutChannelHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	channelName := chatEventsubStringField(chatEventsubEventData(call),
		"from_broadcaster_user_name", "from_broadcaster_user_login", "broadcaster_user_name", "broadcaster_user_login")
	if channelName != "" {
		return channelName, nil
	}
	return "unknown", nil
}

func chatEventsubRewardInputHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	return chatEventsubStringField(chatEventsubEventData(call), "user_input", "reward_input"), nil
}

func chatRegisterEventsubFunctions(r *ast.Registry, _ Adapters) error {
	authoring := []string{"authoring"}
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "ban.time",
			handler: chatEventsubBanTimeHandler,
			meta: ast.FunctionMeta{
				Description: "Timeout duration in seconds from a temporary ban event (banned_at and ends_at). Returns 0 for permanent bans or missing or invalid timestamps.",
				Syntax:      "ban.time",
				Category:    "event-data",
				Examples:    []string{"ban.time"},
				Keywords:    []string{"ban", "timeout", "duration", "seconds", "duracion", "segundos"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "twitch.modiversary",
			handler: chatEventsubModiversaryHandler,
			meta: ast.FunctionMeta{
				Description: "Number of months the viewer has been a moderator, from modiversary.months. Returns 0 when no valid moderator anniversary is present.",
				Syntax:      "twitch.modiversary",
				Category:    "event-data",
				Examples:    []string{"twitch.modiversary"},
				Keywords:    []string{"modiversary", "moderator anniversary", "moderator months", "aniversario de moderación", "meses de moderador"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "twitch.streak",
			handler: chatEventsubWatchStreakHandler,
			meta: ast.FunctionMeta{
				Description: "Watch streak count from the current chat notification (watch_streak.streak_count). Returns 0 when no valid watch streak is present.",
				Syntax:      "twitch.streak",
				Category:    "event-data",
				Examples:    []string{"twitch.streak"},
				Keywords:    []string{"watch streak", "stream streak", "consecutive broadcasts", "racha", "racha de streams"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "raid.channel",
			handler: chatEventsubRaidChannelHandler,
			meta: ast.FunctionMeta{
				Description: "Display name of the channel raiding us (raid event data).",
				Syntax:      "raid.channel",
				Category:    "event-data",
				Examples:    []string{"raid.channel"},
				Keywords:    []string{"raid", "who raids", "quien raidea", "canal del raid"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "raid.login",
			handler: chatEventsubRaidLoginHandler,
			meta: ast.FunctionMeta{
				Description: "Login name of the channel raiding us (raid event data).",
				Syntax:      "raid.login",
				Category:    "event-data",
				Examples:    []string{"raid.login"},
				Keywords:    []string{"raid login", "login del raid"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "raid.viewers",
			handler: chatEventsubRaidViewersHandler,
			meta: ast.FunctionMeta{
				Description: "Number of viewers brought by the incoming raid (raid event data).",
				Syntax:      "raid.viewers",
				Category:    "event-data",
				Examples:    []string{"raid.viewers"},
				Keywords:    []string{"raid viewers", "viewers del raid", "cuantos en el raid"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "cheer.amount",
			handler: chatEventsubCheerAmountHandler,
			meta: ast.FunctionMeta{
				Description: "Bits amount of the current cheer event.",
				Syntax:      "cheer.amount",
				Category:    "event-data",
				Examples:    []string{"cheer.amount"},
				Keywords:    []string{"bits", "cheer", "cuantos bits"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "cheer.message",
			handler: chatEventsubCheerMessageHandler,
			meta: ast.FunctionMeta{
				Description: "Text message attached to the current cheer event.",
				Syntax:      "cheer.message",
				Category:    "event-data",
				Examples:    []string{"cheer.message"},
				Keywords:    []string{"cheer message", "mensaje del cheer"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "sub.tier",
			handler: chatEventsubSubTierHandler,
			meta: ast.FunctionMeta{
				Description: "Subscription tier of the current sub event (Prime, Tier 1, Tier 2, Tier 3).",
				Syntax:      "sub.tier",
				Category:    "event-data",
				Examples:    []string{"sub.tier"},
				Keywords:    []string{"sub tier", "tier de sub", "nivel de suscripcion"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "sub.months",
			handler: chatEventsubSubMonthsHandler,
			meta: ast.FunctionMeta{
				Description: "Cumulative subscription months of the current sub event.",
				Syntax:      "sub.months",
				Category:    "event-data",
				Examples:    []string{"sub.months"},
				Keywords:    []string{"sub months", "meses de sub", "antiguedad sub"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "gifted.user",
			handler: chatEventsubGiftedUserHandler,
			meta: ast.FunctionMeta{
				Description: "Recipient username of a gifted subscription event.",
				Syntax:      "gifted.user",
				Category:    "event-data",
				Examples:    []string{"gifted.user"},
				Keywords:    []string{"gifted sub", "sub regalada", "quien recibio el gift"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "gift.count",
			handler: chatEventsubGiftCountHandler,
			meta: ast.FunctionMeta{
				Description: "Number of subscriptions in one gift (a gift bomb of 5 subs is 5). 0 when the event is not a gift.",
				Syntax:      "gift.count",
				Category:    "event-data",
				Examples:    []string{"gift.count"},
				Keywords:    []string{"gift bomb", "gifted subs", "subs regaladas", "cuantas subs regalo"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "hypetrain.progress",
			handler: chatEventsubHypeTrainProgressHandler,
			meta: ast.FunctionMeta{
				Description: "Current hype train progress points.",
				Syntax:      "hypetrain.progress",
				Category:    "event-data",
				Examples:    []string{"hypetrain.progress"},
				Keywords:    []string{"hype train", "tren del hype", "progreso"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "hypetrain.level",
			handler: chatEventsubHypeTrainLevelHandler,
			meta: ast.FunctionMeta{
				Description: "Current hype train level.",
				Syntax:      "hypetrain.level",
				Category:    "event-data",
				Examples:    []string{"hypetrain.level"},
				Keywords:    []string{"hype train level", "nivel del hype train"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "hypetrain.end",
			handler: chatEventsubHypeTrainEndHandler,
			meta: ast.FunctionMeta{
				Description: "End time of the current hype train.",
				Syntax:      "hypetrain.end",
				Category:    "event-data",
				Examples:    []string{"hypetrain.end"},
				Keywords:    []string{"hype train end", "fin del hype train"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "shoutout.channel",
			handler: chatEventsubShoutoutChannelHandler,
			meta: ast.FunctionMeta{
				Description: "Target channel of a shoutout event.",
				Syntax:      "shoutout.channel",
				Category:    "event-data",
				Examples:    []string{"shoutout.channel"},
				Keywords:    []string{"shoutout", "canal del shoutout"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "reward.input",
			handler: chatEventsubRewardInputHandler,
			meta: ast.FunctionMeta{
				Description: "User input text from a channel point reward redemption.",
				Syntax:      "reward.input",
				Category:    "event-data",
				Examples:    []string{"reward.input"},
				Keywords:    []string{"reward input", "user input", "texto del canje", "input de la recompensa"},
				Surfaces:    authoring,
			},
		},
		{
			name:    "redemption.input",
			handler: chatEventsubRewardInputHandler,
			meta: ast.FunctionMeta{
				Description: "User input text from a channel point reward redemption.",
				Syntax:      "reward.input",
				Category:    "event-data",
				Examples:    []string{"reward.input"},
				Keywords:    []string{"reward input", "user input", "texto del canje", "input de la recompensa"},
				AliasOf:     "reward.input",
				Surfaces:    authoring,
			},
		},
	}
	for _, fn := range functions {
		if err := r.Register(fn.name, fn.handler, fn.meta); err != nil {
			return err
		}
	}
	return nil
}
