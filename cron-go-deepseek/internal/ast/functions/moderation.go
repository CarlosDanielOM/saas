package functions

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

var moderationWarnPattern = regexp.MustCompile(`(?s)^@?([a-zA-Z0-9_]{1,25})\s+([\s\S]+)$`)

func moderationArgOrFallback(args []ast.Value, index int, fallback string) string {
	if index >= 0 && index < len(args) && Truthy(args[index]) {
		return ValueString(args[index])
	}
	if Truthy(fallback) {
		return fallback
	}
	return ""
}

func moderationAllDigits(text string) bool {
	if text == "" {
		return false
	}
	for index := 0; index < len(text); index++ {
		if text[index] < '0' || text[index] > '9' {
			return false
		}
	}
	return true
}

func warnHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "Usage: $(warn username reason)", nil
	}
	astContext := call.Context
	raw := strings.TrimSpace(JoinArgs(args, 0))
	match := moderationWarnPattern.FindStringSubmatch(raw)
	if len(match) != 3 || strings.TrimSpace(match[2]) == "" {
		return "Usage: $(warn username reason)", nil
	}
	reason := strings.TrimSpace(match[2])
	if RuneLength(reason) > 500 {
		return moderationWarnReasonError(), nil
	}
	target := moderationGetUserByLogin(ctx, call.Env, strings.ToLower(match[1]))
	if target.Error || target.Data == nil || target.Data.ID == "" {
		message := target.Message
		if message == "" {
			message = moderationUserNotFound
		}
		return fmt.Sprintf("warn: %s", message), nil
	}
	result := moderationWarnUser(ctx, call.Env, astContext.BroadcasterID, target.Data.ID, reason)
	if result.Error {
		return fmt.Sprintf("warn: %s", result.Message), nil
	}
	return "", nil
}

func vipHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "Usage: $(add.vip user [days])", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("vip", astContext); denied != "" {
		return denied, nil
	}
	user, daysRaw := moderationParseTargetAndDays(args, astContext.Argument)
	if user == "" {
		return "Usage: $(add.vip user [days])", nil
	}
	userResult := moderationGetUserByLogin(ctx, call.Env, user)
	if userResult.Error || userResult.Data == nil {
		message := userResult.Message
		if message == "" {
			message = moderationUserNotFound
		}
		return message, nil
	}
	result := moderationAddChannelVIP(ctx, call.Env, astContext.BroadcasterID, userResult.Data.ID)
	if result.Error {
		message := result.Message
		if message == "" {
			message = "Error adding VIP"
		}
		return message, nil
	}
	if daysRaw == nil || *daysRaw == "" || !moderationCanUseTemporaryRoles(astContext.UserPlan) {
		return "", nil
	}
	days, daysState := moderationParseDurationDays(daysRaw)
	if daysState == moderationDaysInvalid {
		return fmt.Sprintf("Invalid days value. Days must be between 1 and %d.", moderationMaxTempRoleDays), nil
	}
	if daysState != moderationDaysValid {
		return "", nil
	}
	now := moderationNow(call.Env)
	channelName := moderationChannelName(ctx, call.Env, astContext)
	if err := moderationSaveVIP(ctx, call.Env, astContext.BroadcasterID, userResult.Data.ID, userResult.Data.Login, channelName, days, now); err != nil {
		return nil, err
	}
	return "", nil
}

func unvipHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("unvip", astContext); denied != "" {
		return denied, nil
	}
	user := moderationArgsOrArgument(args, astContext.Argument)
	if user == "" {
		return "", nil
	}
	userResult := moderationGetUserByLogin(ctx, call.Env, strings.ToLower(user))
	if userResult.Error || userResult.Data == nil {
		return "", nil
	}
	result := moderationRemoveChannelVIP(ctx, call.Env, astContext.BroadcasterID, userResult.Data.ID)
	if result.Error {
		return result.Message, nil
	}
	return "", nil
}

func banHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("ban", astContext); denied != "" {
		return denied, nil
	}
	user := moderationArgOrFallback(args, 0, astContext.Argument)
	if user == "" {
		return "", nil
	}
	var duration *int64
	if len(args) > 1 && Truthy(args[1]) {
		if parsed, ok := ParseIntPrefix(ValueString(args[1])); ok {
			duration = moderationInt64Pointer(parsed)
		}
	}
	userResult := moderationGetUserByLogin(ctx, call.Env, strings.ToLower(user))
	if userResult.Error || userResult.Data == nil {
		return "", nil
	}
	result := moderationBan(ctx, call.Env, astContext.BroadcasterID, userResult.Data.ID, moderationBotAccountID, duration, "Special command timeout")
	if result.Error {
		return result.Message, nil
	}
	return "", nil
}

func banSelfHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "Error: self moderation requires a verified non-moderator chat message", nil
	}
	astContext := call.Context
	if astContext.Authorization == nil || astContext.Authorization.Origin != "llm" ||
		!astContext.EnforceFunctionPermissions ||
		!moderationAllDigits(astContext.UserID) ||
		astContext.UserID == astContext.BroadcasterID ||
		astContext.UserID == moderationBotAccountID ||
		astContext.UserLevel >= 7 {
		return "Error: self moderation requires a verified non-moderator chat message", nil
	}
	if len(args) > 1 {
		return "Usage: $(ban.self [seconds])", nil
	}
	var raw any
	if len(args) == 1 {
		raw = args[0]
	}
	seconds, timeoutState := moderationParseTimeoutSeconds(raw)
	if timeoutState == moderationTimeoutInvalid {
		return fmt.Sprintf("Error: seconds must be an integer between 1 and %d", moderationMaxTimeoutSeconds), nil
	}
	var duration *int64
	if timeoutState == moderationTimeoutValid {
		duration = moderationInt64Pointer(seconds)
	}
	result := moderationBan(ctx, call.Env, astContext.BroadcasterID, astContext.UserID, moderationBotAccountID, duration, "DimaBot AI channel rule violation")
	if result.Error {
		return fmt.Sprintf("Error: %s", result.Message), nil
	}
	return "", nil
}

func banModHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return moderationUsageError("Missing target user"), nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("ban", astContext); denied != "" {
		return denied, nil
	}
	rawUser := moderationArgOrFallback(args, 0, astContext.Argument)
	user := strings.TrimSpace(rawUser)
	if strings.HasPrefix(user, "@") {
		user = user[1:]
	}
	user = strings.ToLower(user)
	if user == "" {
		return moderationUsageError("Missing target user"), nil
	}
	var secondsArg any
	if len(args) > 1 {
		secondsArg = args[1]
	}
	parsedDuration, timeoutState := moderationParseTimeoutSeconds(secondsArg)
	if timeoutState == moderationTimeoutInvalid {
		moderationLog(ctx, call.Env, platform.LogLevelError, "ban.mod", "ban.mod validation failed: invalid seconds", map[string]any{
			"channelID": astContext.BroadcasterID,
			"user":      user,
			"seconds":   secondsArg,
		}, platform.LogDestinationConsole, astContext.BroadcasterID)
		return moderationUsageError("Invalid seconds value"), nil
	}
	var parsedReturnMod *bool
	if len(args) > 2 {
		parsedReturnMod = moderationParseBooleanFlag(args[2])
		if parsedReturnMod == nil {
			moderationLog(ctx, call.Env, platform.LogLevelError, "ban.mod", "ban.mod validation failed: invalid return_mod", map[string]any{
				"channelID": astContext.BroadcasterID,
				"user":      user,
				"returnMod": args[2],
			}, platform.LogDestinationConsole, astContext.BroadcasterID)
			return moderationUsageError("return_mod must be true or false"), nil
		}
	}
	returnMod := parsedReturnMod != nil && *parsedReturnMod
	if returnMod && timeoutState != moderationTimeoutValid {
		moderationLog(ctx, call.Env, platform.LogLevelError, "ban.mod", "ban.mod validation failed: return_mod without valid timeout", map[string]any{
			"channelID": astContext.BroadcasterID,
			"user":      user,
			"seconds":   secondsArg,
			"returnMod": args[2],
		}, platform.LogDestinationConsole, astContext.BroadcasterID)
		return moderationUsageError("return_mod=true requires a valid timeout seconds value"), nil
	}
	userResult := moderationGetUserByLogin(ctx, call.Env, user)
	if userResult.Error || userResult.Data == nil {
		return moderationUserNotFound, nil
	}
	targetUserID := userResult.Data.ID
	targetUserLogin := userResult.Data.Login
	if targetUserLogin == "" {
		targetUserLogin = user
	}
	modStatus := moderationIsTwitchModeratorByID(ctx, call.Env, astContext.BroadcasterID, targetUserID)
	if modStatus.Error {
		message := modStatus.Message
		if message == "" {
			message = "Unable to determine whether the user is a moderator"
		}
		return message, nil
	}
	wasModerator := moderationShouldRemoveModerator(modStatus)
	if wasModerator {
		removeResult := moderationRemoveChannelModerator(ctx, call.Env, astContext.BroadcasterID, targetUserID)
		if removeResult.Error {
			message := removeResult.Message
			if message == "" {
				message = "Unable to remove moderator status before banning"
			}
			return message, nil
		}
	}
	var banDuration *int64
	if timeoutState == moderationTimeoutValid {
		banDuration = moderationInt64Pointer(parsedDuration)
	}
	banResult := moderationBan(ctx, call.Env, astContext.BroadcasterID, targetUserID, moderationBotAccountID, banDuration, "Special command timeout")
	if banResult.Error {
		message := banResult.Message
		if message == "" {
			message = "Error applying ban/timeout"
		}
		return message, nil
	}
	if !returnMod || timeoutState != moderationTimeoutValid || !wasModerator {
		return "", nil
	}
	restoreAt := moderationNowMs(call.Env) + (parsedDuration+5)*1000
	if !moderationScheduleRestoreModerator(ctx, call.Env, astContext.BroadcasterID, targetUserID, targetUserLogin, restoreAt) {
		moderationLog(ctx, call.Env, platform.LogLevelError, "ban.mod", "Failed to schedule restore mod job after timeout", map[string]any{
			"channelID": astContext.BroadcasterID,
			"userID":    targetUserID,
			"userLogin": targetUserLogin,
			"duration":  parsedDuration,
			"restoreAt": restoreAt,
		}, platform.LogDestinationConsole, astContext.BroadcasterID)
		return "Timeout applied, but failed to schedule moderator restore", nil
	}
	return "", nil
}

func modHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "Usage: $(add.mod user [days])", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("mod", astContext); denied != "" {
		return denied, nil
	}
	user, daysRaw := moderationParseTargetAndDays(args, astContext.Argument)
	if user == "" {
		return "Usage: $(add.mod user [days])", nil
	}
	userResult := moderationGetUserByLogin(ctx, call.Env, user)
	if userResult.Error || userResult.Data == nil {
		message := userResult.Message
		if message == "" {
			message = moderationUserNotFound
		}
		return message, nil
	}
	result := moderationAddModerator(ctx, call.Env, astContext.BroadcasterID, userResult.Data.ID)
	if result.Error != "" || result.Status != 200 {
		message := result.Message
		if message == "" {
			message = "Error adding moderator"
		}
		return message, nil
	}
	if daysRaw == nil || *daysRaw == "" || !moderationCanUseTemporaryRoles(astContext.UserPlan) {
		return "", nil
	}
	days, daysState := moderationParseDurationDays(daysRaw)
	if daysState == moderationDaysInvalid {
		return fmt.Sprintf("Invalid days value. Days must be between 1 and %d.", moderationMaxTempRoleDays), nil
	}
	if daysState != moderationDaysValid {
		return "", nil
	}
	now := moderationNow(call.Env)
	expireTimestamp, _, _ := moderationRoleExpiration(now, days)
	channelName := moderationChannelName(ctx, call.Env, astContext)
	if err := moderationSaveTemporaryModerator(ctx, call.Env, astContext.BroadcasterID, userResult.Data.ID, userResult.Data.Login, channelName, days, expireTimestamp, now); err != nil {
		return nil, err
	}
	return "", nil
}

func unmodHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("unmod", astContext); denied != "" {
		return denied, nil
	}
	user := moderationArgsOrArgument(args, astContext.Argument)
	if user == "" {
		return "", nil
	}
	userResult := moderationGetUserByLogin(ctx, call.Env, strings.ToLower(user))
	if userResult.Error || userResult.Data == nil {
		return "", nil
	}
	result := moderationRemoveChannelModerator(ctx, call.Env, astContext.BroadcasterID, userResult.Data.ID)
	if result.Error {
		return result.Message, nil
	}
	return "", nil
}

func clearChatHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("clear.chat", astContext); denied != "" {
		return denied, nil
	}
	result := moderationClearChat(ctx, call.Env, astContext.BroadcasterID)
	if result.Error {
		return result.Message, nil
	}
	return "", nil
}

func emoteonlyHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("emoteonly", astContext); denied != "" {
		return denied, nil
	}
	var durationRaw any
	if len(args) > 0 {
		durationRaw = args[0]
	}
	delay, hasDuration := moderationEmoteDisableDelay(durationRaw)
	current := moderationGetOnlyEmotes(ctx, call.Env, astContext.BroadcasterID)
	if current.Error {
		return "", nil
	}
	newMode := !current.Data
	setResult := moderationSetOnlyEmotes(ctx, call.Env, astContext.BroadcasterID, newMode)
	if setResult.Error {
		return "", nil
	}
	if hasDuration && newMode {
		moderationScheduleEmoteDisable(ctx, call.Env, astContext.BroadcasterID, delay)
	}
	return "", nil
}

func permitHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "", nil
	}
	astContext := call.Context
	if denied := moderationDenyIfBelowLevel("permit", astContext); denied != "" {
		return denied, nil
	}
	var rawArgs []string
	if len(args) > 0 {
		rawArgs = make([]string, len(args))
		for index, arg := range args {
			rawArgs[index] = ValueString(arg)
		}
	} else {
		rawArgs = strings.Fields(strings.TrimSpace(astContext.Argument))
	}
	target, parseError := moderationParsePermitArgs(rawArgs)
	if parseError != "" {
		return parseError, nil
	}
	if err := moderationGrantPermit(ctx, call.Env, astContext.BroadcasterID, target.Seconds, target.Login); err != nil {
		moderationLog(ctx, call.Env, platform.LogLevelError, "permit", "Error granting moderation permit", map[string]any{
			"channelID": astContext.BroadcasterID,
			"login":     target.Login,
			"seconds":   target.Seconds,
			"error":     err.Error(),
		}, platform.LogDestinationConsole, astContext.BroadcasterID)
		return "Failed to grant permit", nil
	}
	if target.Login != nil && *target.Login != "" {
		return fmt.Sprintf("@%s has been permitted to bypass moderation filters for %d seconds", *target.Login, target.Seconds), nil
	}
	return fmt.Sprintf("Everyone has been permitted to bypass moderation filters for %d seconds", target.Seconds), nil
}

func registerModeration(r *ast.Registry, deps Adapters) error {
	_ = deps
	warnMetadata := ast.FunctionMeta{
		Description:  "Issues an official Twitch warning to a user with a required reason (1-500 characters).",
		Syntax:       "warn username reason",
		Category:     "moderation",
		Examples:     []string{"warn someuser Please stop posting spoilers"},
		MinUserLevel: 7,
		Destructive:  true,
		Keywords:     []string{"warn", "warning", "advertir", "advertencia"},
	}
	if err := r.Register("warn", warnHandler, warnMetadata); err != nil {
		return err
	}

	vipMetadata := ast.FunctionMeta{
		Description:  "Grants VIP to a user. Optional days makes it temporary (premium/pro plans only, 1-365 days).",
		Syntax:       "add.vip username [days]",
		Category:     "moderation",
		Examples:     []string{"add.vip gooduser", "add.vip gooduser 7"},
		MinUserLevel: 7,
		Keywords:     []string{"vip", "grant vip", "dar vip", "agregar vip"},
	}
	vipAlias := vipMetadata
	vipAlias.AliasOf = "add.vip"
	if err := r.Register("vip", vipHandler, vipAlias); err != nil {
		return err
	}
	if err := r.Register("add.vip", vipHandler, vipMetadata); err != nil {
		return err
	}
	vipChannelAlias := vipMetadata
	vipChannelAlias.AliasOf = "add.vip"
	if err := r.Register("channel.add.vip", vipHandler, vipChannelAlias); err != nil {
		return err
	}
	vipTwitchAlias := vipMetadata
	vipTwitchAlias.AliasOf = "add.vip"
	if err := r.Register("twitch.add.vip", vipHandler, vipTwitchAlias); err != nil {
		return err
	}
	if err := r.Register("unvip", unvipHandler, ast.FunctionMeta{
		Description:  "Removes VIP from a user.",
		Syntax:       "unvip username",
		Category:     "moderation",
		Examples:     []string{"unvip someuser"},
		MinUserLevel: 7,
		Destructive:  true,
		Keywords:     []string{"remove vip", "quitar vip", "revocar vip"},
	}); err != nil {
		return err
	}
	if err := r.Register("ban", banHandler, ast.FunctionMeta{
		Description:  "Bans or times out a user. Provide seconds for a timeout, omit it for a permanent ban.",
		Syntax:       "ban username [seconds]",
		Category:     "moderation",
		Examples:     []string{"ban trolluser", "ban trolluser 600"},
		MinUserLevel: 7,
		Destructive:  true,
		Keywords:     []string{"ban", "timeout", "temporal", "banear", "suspender", "castigar", "silenciar"},
	}); err != nil {
		return err
	}
	if err := r.Register("ban.self", banSelfHandler, ast.FunctionMeta{
		Description:  "AI chat only: bans or times out the verified chatter whose current message broke channel rules. Takes no username. Provide seconds for a timeout; omit for a permanent ban. Cannot affect anyone else.",
		Syntax:       "ban.self [seconds]",
		Category:     "moderation",
		Examples:     []string{"ban.self 600", "ban.self"},
		MinUserLevel: 1,
		Destructive:  true,
		Surfaces:     []string{"action"},
		Keywords:     []string{"self moderation", "timeout current chatter", "ban current chatter", "moderar usuario actual"},
	}); err != nil {
		return err
	}
	if err := r.Register("ban.mod", banModHandler, ast.FunctionMeta{
		Description:  "Bans/times out a moderator: removes their mod status first, then applies the ban/timeout. With return_mod=true the mod status is restored after the timeout ends (requires a valid timeout). Seconds must be 1-604800. Level 8 applies to bot-driven (AST_PARSER) use; inside streamer-authored commands the command permission level controls who can trigger it.",
		Syntax:       "ban.mod username seconds [true|false]",
		Category:     "moderation",
		Examples:     []string{"ban.mod badmod 300", "ban.mod badmod 300 true"},
		MinUserLevel: 8,
		Destructive:  true,
		Keywords:     []string{"ban moderator", "timeout mod", "banear mod", "castigar moderador"},
	}); err != nil {
		return err
	}
	modMetadata := ast.FunctionMeta{
		Description:  "Grants moderator to a user. Optional days makes it temporary (premium/pro plans only, 1-365 days).",
		Syntax:       "add.mod username [days]",
		Category:     "moderation",
		Examples:     []string{"add.mod trusteduser", "add.mod trusteduser 30"},
		MinUserLevel: 8,
		Keywords:     []string{"moderator", "grant mod", "dar mod", "agregar moderador"},
	}
	modAlias := modMetadata
	modAlias.AliasOf = "add.mod"
	if err := r.Register("mod", modHandler, modAlias); err != nil {
		return err
	}
	if err := r.Register("add.mod", modHandler, modMetadata); err != nil {
		return err
	}
	modChannelAlias := modMetadata
	modChannelAlias.AliasOf = "add.mod"
	if err := r.Register("channel.add.mod", modHandler, modChannelAlias); err != nil {
		return err
	}
	modTwitchAlias := modMetadata
	modTwitchAlias.AliasOf = "add.mod"
	if err := r.Register("twitch.add.mod", modHandler, modTwitchAlias); err != nil {
		return err
	}
	if err := r.Register("unmod", unmodHandler, ast.FunctionMeta{
		Description:  "Removes moderator from a user.",
		Syntax:       "unmod username",
		Category:     "moderation",
		Examples:     []string{"unmod someuser"},
		MinUserLevel: 8,
		Destructive:  true,
		Keywords:     []string{"remove mod", "demod", "quitar mod", "revocar moderador"},
	}); err != nil {
		return err
	}
	if err := r.Register("permit", permitHandler, ast.FunctionMeta{
		Description:  "Grants a temporary bypass of the channel moderation filters (caps, links, emote spam, blacklist). With a username only that user is permitted; with only a number everyone is permitted for that many seconds; with no arguments everyone is permitted for 60 seconds.",
		Syntax:       "permit [username] [seconds]",
		Category:     "moderation",
		Examples:     []string{"permit", "permit gooduser", "permit 120", "permit gooduser 120"},
		MinUserLevel: 7,
		Keywords:     []string{"permit", "allow link", "bypass filter", "permitir", "permitir enlace", "excepcion"},
	}); err != nil {
		return err
	}
	if err := r.Register("clear.chat", clearChatHandler, ast.FunctionMeta{
		Description:  "Clears the entire chat history.",
		Syntax:       "clear.chat",
		Category:     "moderation",
		Examples:     []string{"clear.chat"},
		MinUserLevel: 7,
		Destructive:  true,
		Keywords:     []string{"clear chat", "purge chat", "limpiar chat", "borrar chat"},
	}); err != nil {
		return err
	}
	if err := r.Register("emoteonly", emoteonlyHandler, ast.FunctionMeta{
		Description:  "Toggles emote-only mode on/off. Optional seconds auto-disables it after the duration when enabling.",
		Syntax:       "emoteonly [seconds]",
		Category:     "moderation",
		Examples:     []string{"emoteonly", "emoteonly 600"},
		MinUserLevel: 7,
		Keywords:     []string{"emote only", "solo emotes", "modo emotes"},
	}); err != nil {
		return err
	}
	if err := moderationRegisterDefenseFunctions(r); err != nil {
		return err
	}
	return moderationRegisterPinFunctions(r)
}
