package functions

import (
	"context"
	"math"
	"strconv"
	"strings"

	"dimacron/internal/ast"
)

func twitchIsDigitsDots(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch < '0' || ch > '9') && ch != '.' {
			return false
		}
	}
	return true
}

func twitchIsPositiveIntegerString(value string) bool {
	if value == "" || value[0] < '1' || value[0] > '9' {
		return false
	}
	for i := 1; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func twitchRaidHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	raw := twitchRawArgument(args, call.Context.Argument)
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", nil
	}
	target := strings.ToLower(strings.TrimPrefix(fields[0], "@"))
	if target == "" {
		return "", nil
	}
	userResult := twitchGetUserByLogin(ctx, call.Env, target)
	targetUserID := ""
	if !userResult.Err && userResult.Data != nil {
		targetUserID = twitchStringField(userResult.Data, "id")
	}
	if targetUserID == "" {
		if account := twitchGetTwitchAccountByID(ctx, call.Env, target); account != nil && account.ID != "" {
			targetUserID = account.ID
		}
	}
	if targetUserID == "" {
		return "User not found", nil
	}
	result := twitchRaid(ctx, call.Env, call.Context.BroadcasterID, targetUserID)
	if result.Err {
		return result.Message, nil
	}
	if Truthy(twitchErrorField(result.Data)) {
		message := twitchMessageField(result.Data)
		if message == "" {
			message = "Error raiding channel"
		}
		return message, nil
	}
	if status, ok := twitchStatusField(result.Data); ok && status >= 400 {
		message := twitchMessageField(result.Data)
		if message == "" {
			message = "Error raiding channel"
		}
		return message, nil
	}
	return "", nil
}

func twitchUnraidHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	result := twitchUnraid(ctx, call.Env, call.Context.BroadcasterID)
	if result.Err {
		return "Error cancelling raid: " + result.Message, nil
	}
	_, _ = twitchSendChatMessage(ctx, call.Env, call.Context.BroadcasterID, "Raid cancelled!")
	return "", nil
}

func twitchSetTitleHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	newTitle := twitchRawArgument(args, call.Context.Argument)
	if newTitle == "" {
		return "Usage: $(set.title new title)", nil
	}
	result := twitchSetChannelInformation(ctx, call.Env, call.Context.BroadcasterID, map[string]any{"title": newTitle})
	if result.Err {
		return "Error setting title: " + result.Message, nil
	}
	_, _ = twitchSendChatMessage(ctx, call.Env, call.Context.BroadcasterID, "Title updated to: "+newTitle)
	return "", nil
}

func twitchSetGameHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	gameQuery := twitchRawArgument(args, call.Context.Argument)
	if gameQuery == "" {
		return "Usage: $(set.game game name)", nil
	}
	searchResult := twitchSearchCategories(ctx, call.Env, gameQuery)
	if searchResult.Err || len(searchResult.Items) == 0 {
		message := searchResult.Message
		if message == "" {
			message = "Game not found"
		}
		return "Error finding game: " + message, nil
	}
	selected := searchResult.Items[0]
	lowerQuery := strings.ToLower(gameQuery)
	for _, category := range searchResult.Items {
		if strings.ToLower(twitchStringField(category, "name")) == lowerQuery {
			selected = category
			break
		}
	}
	result := twitchSetChannelInformation(ctx, call.Env, call.Context.BroadcasterID, map[string]any{"game_id": selected["id"]})
	if result.Err {
		return "Error setting game: " + result.Message, nil
	}
	_, _ = twitchSendChatMessage(ctx, call.Env, call.Context.BroadcasterID, "Game updated to: "+twitchStringField(selected, "name"))
	return "", nil
}

func twitchStartPredictionHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	rawInput := twitchRawArgument(args, call.Context.Argument)
	if rawInput == "" {
		return "Usage: $(start.prediction \"title;option1/option2;seconds\") — the whole argument must be wrapped in double quotes because ; is reserved syntax", nil
	}
	parts := strings.Split(rawInput, ";")
	title := ""
	optionsRaw := ""
	durationRaw := ""
	if len(parts) > 0 {
		title = strings.TrimSpace(parts[0])
	}
	if len(parts) > 1 {
		optionsRaw = strings.TrimSpace(parts[1])
	}
	if len(parts) > 2 {
		durationRaw = strings.TrimSpace(parts[2])
	}
	options := make([]map[string]any, 0)
	for _, option := range strings.Split(optionsRaw, "/") {
		trimmed := strings.TrimSpace(option)
		if trimmed != "" {
			options = append(options, map[string]any{"title": trimmed})
		}
	}
	duration, numberOK := ParseJavascriptNumber(durationRaw)
	if title == "" || len(options) < 2 || !numberOK || math.IsNaN(duration) || duration <= 0 {
		return "Invalid prediction format. Use: $(start.prediction \"title;option1/option2;seconds\") — the whole argument must be wrapped in double quotes because ; is reserved syntax", nil
	}
	result := twitchCreatePrediction(ctx, call.Env, call.Context.BroadcasterID, title, options, duration)
	if result.Err {
		return "Error starting prediction: " + result.Message, nil
	}
	return "", nil
}

func twitchGetPredictionHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	current := twitchGetPrediction(ctx, call.Env, call.Context.BroadcasterID, "")
	if current.Err {
		return "Error getting prediction: " + current.Message, nil
	}
	if current.Data == nil || twitchStringField(current.Data, "id") == "" {
		return "Error getting prediction: there is no active prediction.", nil
	}
	status := twitchStringField(current.Data, "status")
	if status != "ACTIVE" && status != "LOCKED" {
		return "Error getting prediction: there is no active prediction.", nil
	}
	outcomes := twitchArrayField(current.Data, "outcomes")
	if len(outcomes) == 0 {
		return "Error getting prediction: Twitch returned no outcomes.", nil
	}
	lines := make([]string, 0, len(outcomes))
	for index, item := range outcomes {
		outcome, _ := item.(map[string]any)
		lines = append(lines, strconv.Itoa(index+1)+": "+twitchStringField(outcome, "title"))
	}
	return "Question: " + twitchStringField(current.Data, "title") +
		"\nStatus: " + status +
		"\nOptions:\n" + strings.Join(lines, "\n"), nil
}

func twitchLockPredictionHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	current := twitchGetPrediction(ctx, call.Env, call.Context.BroadcasterID, "")
	if current.Err {
		return "Error locking prediction: " + current.Message, nil
	}
	if current.Data == nil || twitchStringField(current.Data, "id") == "" {
		return "Error locking prediction: there is no active prediction.", nil
	}
	status := twitchStringField(current.Data, "status")
	if status != "ACTIVE" && status != "LOCKED" {
		return "Error locking prediction: there is no active prediction.", nil
	}
	if status == "LOCKED" {
		return "", nil
	}
	result := twitchEndPrediction(ctx, call.Env, call.Context.BroadcasterID, twitchStringField(current.Data, "id"), "LOCKED", "")
	if result.Err {
		return "Error locking prediction: " + result.Message, nil
	}
	return "", nil
}

func twitchEndPredictionHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	rawOption := twitchRawArgument(args, call.Context.Argument)
	if rawOption == "" {
		return "Usage: $(end.prediction \"exact option title\") or $(end.prediction option_number)", nil
	}
	if twitchIsDigitsDots(rawOption) && !twitchIsPositiveIntegerString(rawOption) {
		return "Error ending prediction: provide a valid option number.", nil
	}
	current := twitchGetPrediction(ctx, call.Env, call.Context.BroadcasterID, "")
	if current.Err {
		return "Error ending prediction: " + current.Message, nil
	}
	if current.Data == nil || twitchStringField(current.Data, "id") == "" {
		return "Error ending prediction: there is no active prediction.", nil
	}
	status := twitchStringField(current.Data, "status")
	if status != "ACTIVE" && status != "LOCKED" {
		return "Error ending prediction: there is no active prediction.", nil
	}
	outcomes := twitchArrayField(current.Data, "outcomes")
	var winner map[string]any
	if twitchIsPositiveIntegerString(rawOption) {
		index, err := strconv.Atoi(rawOption)
		if err != nil || index < 1 || index > len(outcomes) {
			return "Error ending prediction: option number must be between 1 and " + strconv.Itoa(len(outcomes)) + ".", nil
		}
		candidate, _ := outcomes[index-1].(map[string]any)
		winner = candidate
		if twitchStringField(winner, "id") == "" {
			return "Error ending prediction: option number must be between 1 and " + strconv.Itoa(len(outcomes)) + ".", nil
		}
	} else {
		matches := make([]map[string]any, 0)
		wanted := strings.ToLower(rawOption)
		for _, item := range outcomes {
			outcome, _ := item.(map[string]any)
			if strings.ToLower(strings.TrimSpace(twitchStringField(outcome, "title"))) == wanted {
				matches = append(matches, outcome)
			}
		}
		if len(matches) > 1 {
			return "Error ending prediction: ambiguous option title; use the option number shown by get.prediction.", nil
		}
		if len(matches) == 0 {
			winner = nil
		} else {
			winner = matches[0]
		}
		if winner == nil || twitchStringField(winner, "id") == "" {
			return "Error ending prediction: use an exact option title shown by get.prediction.", nil
		}
	}
	result := twitchEndPrediction(ctx, call.Env, call.Context.BroadcasterID, twitchStringField(current.Data, "id"), "RESOLVED", twitchStringField(winner, "id"))
	if result.Err {
		return "Error ending prediction: " + result.Message, nil
	}
	return "", nil
}

func twitchCancelPredictionHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	current := twitchGetPrediction(ctx, call.Env, call.Context.BroadcasterID, "")
	if current.Err {
		return "Error cancelling prediction: " + current.Message, nil
	}
	if current.Data == nil || twitchStringField(current.Data, "id") == "" {
		return "Error cancelling prediction: there is no active prediction.", nil
	}
	status := twitchStringField(current.Data, "status")
	if status != "ACTIVE" && status != "LOCKED" {
		return "Error cancelling prediction: there is no active prediction.", nil
	}
	result := twitchEndPrediction(ctx, call.Env, call.Context.BroadcasterID, twitchStringField(current.Data, "id"), "CANCELED", "")
	if result.Err {
		return "Error cancelling prediction: " + result.Message, nil
	}
	return "", nil
}

func twitchStartPollHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	rawInput := twitchRawArgument(args, call.Context.Argument)
	if rawInput == "" {
		return "Usage: $(start.poll \"title;option1/option2;seconds\") — the whole argument must be wrapped in double quotes because ; is reserved syntax", nil
	}
	rawParts := strings.Split(rawInput, ";")
	parts := make([]string, len(rawParts))
	for i, part := range rawParts {
		parts[i] = strings.TrimSpace(part)
	}
	title := ""
	optionsRaw := ""
	durationRaw := ""
	pointsRaw := "0"
	if len(parts) > 0 {
		title = parts[0]
	}
	if len(parts) > 1 {
		optionsRaw = parts[1]
	}
	if len(parts) > 2 {
		durationRaw = parts[2]
	}
	if len(parts) > 3 {
		pointsRaw = parts[3]
	}
	options := make([]map[string]any, 0)
	for _, option := range strings.Split(optionsRaw, "/") {
		trimmed := strings.TrimSpace(option)
		if trimmed != "" {
			options = append(options, map[string]any{"title": trimmed})
		}
	}
	duration, numberOK := ParseJavascriptNumber(durationRaw)
	if len(parts) < 3 || len(parts) > 4 || title == "" || len(options) < 2 || !numberOK || math.IsNaN(duration) || duration <= 0 {
		return "Invalid poll format. Use: $(start.poll \"title;option1/option2;seconds\") — the whole argument must be wrapped in double quotes because ; is reserved syntax", nil
	}
	pointsNumber, pointsOK := ParseJavascriptNumber(pointsRaw)
	if !twitchAsciiDigits(pointsRaw) || !pointsOK || math.IsNaN(pointsNumber) || math.Trunc(pointsNumber) != pointsNumber || pointsNumber < 0 || pointsNumber > 1000000 {
		return "Channel Points per vote must be a whole number from 0 to 1000000. Use 0 or omit the fourth part to disable extra votes.", nil
	}
	result := twitchCreatePoll(ctx, call.Env, call.Context.BroadcasterID, title, options, duration, int64(pointsNumber))
	if result.Err {
		return "Error starting poll: " + result.Message, nil
	}
	return "", nil
}

func twitchGetPollHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	current := twitchGetPoll(ctx, call.Env, call.Context.BroadcasterID, "")
	if current.Err {
		return "Error getting poll: " + current.Message, nil
	}
	if current.Data == nil || twitchStringField(current.Data, "id") == "" {
		return "Error getting poll: there is no poll.", nil
	}
	choices := twitchArrayField(current.Data, "choices")
	if len(choices) == 0 {
		return "Error getting poll: Twitch returned no choices.", nil
	}
	parts := make([]string, 0, len(choices))
	for index, item := range choices {
		choice, _ := item.(map[string]any)
		votes := "0"
		if value, exists := choice["votes"]; exists && value != nil {
			votes = ValueString(value)
		}
		parts = append(parts, strconv.Itoa(index+1)+": "+twitchStringField(choice, "title")+" ("+votes+" votes)")
	}
	return "Question: " + twitchStringField(current.Data, "title") +
		" | Status: " + twitchStringField(current.Data, "status") +
		" | Choices: " + strings.Join(parts, " | "), nil
}

func twitchEndPollHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	current := twitchGetPoll(ctx, call.Env, call.Context.BroadcasterID, "")
	if current.Err {
		return "Error ending poll: " + current.Message, nil
	}
	if current.Data == nil || twitchStringField(current.Data, "id") == "" || twitchStringField(current.Data, "status") != "ACTIVE" {
		return "Error ending poll: there is no active poll.", nil
	}
	result := twitchEndPoll(ctx, call.Env, call.Context.BroadcasterID, twitchStringField(current.Data, "id"), "ARCHIVED")
	if result.Err {
		return "Error ending poll: " + result.Message, nil
	}
	return "", nil
}

func twitchCancelPollHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	current := twitchGetPoll(ctx, call.Env, call.Context.BroadcasterID, "")
	if current.Err {
		return "Error cancelling poll: " + current.Message, nil
	}
	if current.Data == nil || twitchStringField(current.Data, "id") == "" || twitchStringField(current.Data, "status") != "ACTIVE" {
		return "Error cancelling poll: there is no active poll.", nil
	}
	pollID := twitchStringField(current.Data, "id")
	twitchMarkPollCanceled(ctx, call.Env, call.Context.BroadcasterID, pollID)
	claimed := twitchClaimInteraction(ctx, call.Env, call.Context.BroadcasterID, "poll", pollID, "canceled")
	result := twitchEndPoll(ctx, call.Env, call.Context.BroadcasterID, pollID, "TERMINATED")
	if result.Err && result.Status >= 400 && result.Status < 500 {
		twitchUnmarkPollCanceled(ctx, call.Env, call.Context.BroadcasterID, pollID)
		if claimed {
			twitchReleaseInteraction(ctx, call.Env, call.Context.BroadcasterID, "poll", pollID, "canceled")
		}
	}
	if result.Err {
		return "Error cancelling poll: " + result.Message, nil
	}
	return "", nil
}

func twitchADHandler(_ context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	if call.Context.EventData != nil {
		if value, ok := call.Context.EventData["duration_seconds"]; ok && Truthy(value) {
			return ValueString(value), nil
		}
	}
	return "0", nil
}

func registerChannelFunctions(r *ast.Registry, _ Adapters) error {
	adMetadata := ast.FunctionMeta{
		Description: "Returns the duration in seconds of the current ad break (event data).",
		Syntax:      "ad.time",
		Category:    "event-data",
		Examples:    []string{"ad.time"},
		Keywords:    []string{"ad", "commercial", "anuncio", "publicidad"},
		Surfaces:    []string{"authoring"},
	}
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "raid",
			handler: twitchRaidHandler,
			meta: ast.FunctionMeta{
				Description:  "Starts a raid to another channel.",
				Syntax:       "raid channel",
				Category:     "channel",
				Examples:     []string{"raid friendlystreamer"},
				MinUserLevel: 7,
				Keywords:     []string{"raid", "raidear", "raid to channel"},
			},
		},
		{
			name:    "unraid",
			handler: twitchUnraidHandler,
			meta: ast.FunctionMeta{
				Description:  "Cancels an active raid.",
				Syntax:       "unraid",
				Category:     "channel",
				Examples:     []string{"unraid"},
				MinUserLevel: 7,
				Keywords:     []string{"cancel raid", "unraid", "cancelar raid"},
			},
		},
		{
			name:    "set.title",
			handler: twitchSetTitleHandler,
			meta: ast.FunctionMeta{
				Description:  "Changes the stream title.",
				Syntax:       "set.title new title text",
				Category:     "channel",
				Examples:     []string{"set.title Cozy late night stream"},
				MinUserLevel: 7,
				Keywords:     []string{"title", "stream title", "titulo", "cambiar titulo"},
			},
		},
		{
			name:    "set.game",
			handler: twitchSetGameHandler,
			meta: ast.FunctionMeta{
				Description:  "Changes the stream category. Searches Twitch categories by name and picks the best match.",
				Syntax:       "set.game game name",
				Category:     "channel",
				Examples:     []string{"set.game Just Chatting"},
				MinUserLevel: 7,
				Keywords:     []string{"game", "category", "juego", "categoria", "cambiar juego"},
			},
		},
		{
			name:    "set.voice",
			handler: twitchSetVoiceHandler,
			meta: ast.FunctionMeta{
				Description:  "Changes the channel default AI voice to one of the four built-in voices or a saved favorite. Also selects AI Voices as the TTS tier. A voice outside this account is rejected.",
				Syntax:       "set.voice voice_name",
				Category:     "tts",
				Examples:     []string{"set.voice gojo", "set.voice rias_gremory", "set.voice favorite_alias"},
				MinUserLevel: 7,
				Keywords:     []string{"voice", "tts voice", "ai voice", "change voice", "cambiar voz", "voz favorita", "voz ia"},
			},
		},
		{
			name:    "start.prediction",
			handler: twitchStartPredictionHandler,
			meta: ast.FunctionMeta{
				Description:  "Starts a channel points prediction (betting with points). Options are separated by / and the three parts (title, options, seconds) by ;. Requires 2-10 options. The whole argument must be wrapped in double quotes because ; is reserved syntax.",
				Syntax:       "start.prediction \"title;option1/option2;seconds\"",
				Category:     "channel",
				Examples:     []string{"start.prediction \"Will we win?;Yes/No;120\""},
				MinUserLevel: 7,
				Keywords:     []string{"prediction", "prediccion", "bet", "apuesta"},
			},
		},
		{
			name:    "get.prediction",
			handler: twitchGetPredictionHandler,
			meta: ast.FunctionMeta{
				Description:  "Reads the current active or locked prediction from Twitch and returns its question and numbered option titles. Call this before end.prediction so the winner matches the question and actual option order.",
				Syntax:       "get.prediction",
				Category:     "channel",
				Examples:     []string{"get.prediction"},
				MinUserLevel: 7,
				Keywords:     []string{"current prediction", "prediction options", "read prediction", "opciones prediccion"},
			},
		},
		{
			name:    "lock.prediction",
			handler: twitchLockPredictionHandler,
			meta: ast.FunctionMeta{
				Description:  "Closes betting on the current prediction without choosing a winner. Already locked predictions are left unchanged.",
				Syntax:       "lock.prediction",
				Category:     "channel",
				Examples:     []string{"lock.prediction"},
				MinUserLevel: 7,
				Keywords:     []string{"lock prediction", "close betting", "cerrar prediccion"},
			},
		},
		{
			name:    "end.prediction",
			handler: twitchEndPredictionHandler,
			meta: ast.FunctionMeta{
				Description:  "Resolves the current active or locked prediction with the exact winning option title or its number (starting at 1). Call get.prediction first to inspect the question and actual option order. The current prediction is fetched again before resolving.",
				Syntax:       "end.prediction \"exact option title\"",
				Category:     "channel",
				Examples:     []string{"end.prediction \"No\"", "end.prediction 1"},
				MinUserLevel: 7,
				Destructive:  true,
				Keywords:     []string{"end prediction", "resolve prediction", "terminar prediccion", "resolver prediccion"},
			},
		},
		{
			name:    "cancel.prediction",
			handler: twitchCancelPredictionHandler,
			meta: ast.FunctionMeta{
				Description:  "Cancels the current active or locked channel points prediction without choosing a winner. Fetches the current prediction from Twitch.",
				Syntax:       "cancel.prediction",
				Category:     "channel",
				Examples:     []string{"cancel.prediction"},
				MinUserLevel: 7,
				Destructive:  true,
				Keywords:     []string{"cancel prediction", "refund prediction", "cancelar prediccion"},
			},
		},
		{
			name:    "start.poll",
			handler: twitchStartPollHandler,
			meta: ast.FunctionMeta{
				Description:  "Starts a native Twitch poll with 2-5 slash-separated options. Separate title, options, seconds, and optional Channel Points cost by semicolons inside double quotes. Omit the cost or use 0 for one free vote per viewer; 1-1000000 enables paid extra votes.",
				Syntax:       "start.poll \"title;option1/option2;seconds[;channelPointsPerVote]\"",
				Category:     "channel",
				Examples:     []string{"start.poll \"Best map?;Nuke/Mirage/Inferno;120\"", "start.poll \"Choose a card;Card 1/Card 2/Card 3/Card 4/Card 5;30;100\""},
				MinUserLevel: 7,
				Keywords:     []string{"poll", "encuesta", "vote", "votar", "votacion"},
			},
		},
		{
			name:    "get.poll",
			handler: twitchGetPollHandler,
			meta: ast.FunctionMeta{
				Description:  "Reads the active poll, or the latest poll when none is active, including its question, status, numbered choices and vote totals.",
				Syntax:       "get.poll",
				Category:     "channel",
				Examples:     []string{"get.poll"},
				MinUserLevel: 7,
				Keywords:     []string{"read poll", "poll results", "votes", "resultados encuesta"},
			},
		},
		{
			name:    "end.poll",
			handler: twitchEndPollHandler,
			meta: ast.FunctionMeta{
				Description:  "Ends the current active poll now and archives it on Twitch. Its result stays readable with poll.result and poll.tied. Fetches the current poll from Twitch.",
				Syntax:       "end.poll",
				Category:     "channel",
				Examples:     []string{"end.poll"},
				MinUserLevel: 7,
				Destructive:  true,
				Keywords:     []string{"end poll", "archive poll", "terminar encuesta", "archivar encuesta"},
			},
		},
		{
			name:    "cancel.poll",
			handler: twitchCancelPollHandler,
			meta: ast.FunctionMeta{
				Description:  "Cancels the current active poll: it stops on Twitch and counts as canceled here, so poll.result stays empty and the \"Poll ended\" chat event does not run. Use end.poll to finish a poll and keep its result. Fetches the current poll from Twitch.",
				Syntax:       "cancel.poll",
				Category:     "channel",
				Examples:     []string{"cancel.poll"},
				MinUserLevel: 7,
				Destructive:  true,
				Keywords:     []string{"cancel poll", "terminate poll", "cancelar encuesta"},
			},
		},
		{
			name:    "ad",
			handler: twitchADHandler,
			meta: func() ast.FunctionMeta {
				meta := adMetadata
				meta.AliasOf = "ad.time"
				return meta
			}(),
		},
		{
			name:    "ad.time",
			handler: twitchADHandler,
			meta:    adMetadata,
		},
		{
			name:    "ai",
			handler: twitchAIHandler,
			meta: ast.FunctionMeta{
				Description: "Generates an AI response for the given prompt using the channel AI personality.",
				Syntax:      "ai prompt",
				Category:    "ai",
				Examples:    []string{"ai tell me a joke"},
				Keywords:    []string{"ai", "ask ai", "preguntar a la ia", "generar respuesta"},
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
