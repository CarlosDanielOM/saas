package functions

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

const (
	moderationPermitMinSeconds     = 1
	moderationPermitMaxSeconds     = 600
	moderationPermitDefaultSeconds = 60
	moderationPermitUsage          = "Usage: $(permit [user] [seconds]). No arguments permits everyone for 60s; a number permits everyone for that many seconds (1-600); a username permits only that user."
)

var (
	moderationDigitsPattern = regexp.MustCompile(`^[0-9]+$`)
	moderationLoginPattern  = regexp.MustCompile(`^[a-z0-9_]{1,25}$`)
)

var moderationLevelRequirements = map[string]int{
	"ban":        7,
	"vip":        7,
	"unvip":      7,
	"mod":        8,
	"unmod":      8,
	"clear.chat": 7,
	"emoteonly":  7,
	"permit":     7,
}

func registerModeration(r *ast.Registry, d Deps) error {
	return registerModerationWithBackend(r, newModerationLiveBackend(d))
}

// registerModerationWithBackend registers all moderation AST functions without
// starting any background goroutines or opening network/storage connections.
func registerModerationWithBackend(r *ast.Registry, b moderationBackend) error {
	m := &moderationHandlers{backend: b}

	if err := r.Register("warn", m.warn, &ast.Metadata{
		Description:  "Issues an official Twitch warning to a user with a required reason (1-500 characters).",
		Syntax:       "warn username reason",
		Category:     "moderation",
		Examples:     []string{"warn someuser Please stop posting spoilers"},
		MinUserLevel: 7,
		Destructive:  true,
		Keywords:     []string{"warn", "warning", "advertir", "advertencia"},
	}); err != nil {
		return err
	}

	vipMeta := ast.Metadata{
		Description:  "Grants VIP to a user. Optional days makes it temporary (premium/pro plans only, 1-365 days).",
		Syntax:       "add.vip username [days]",
		Category:     "moderation",
		Examples:     []string{"add.vip gooduser", "add.vip gooduser 7"},
		MinUserLevel: 7,
		Keywords:     []string{"vip", "grant vip", "dar vip", "agregar vip"},
	}
	vipAlias := vipMeta
	vipAlias.AliasOf = "add.vip"
	for _, entry := range []struct {
		name string
		meta ast.Metadata
	}{
		{"vip", vipAlias},
		{"add.vip", vipMeta},
		{"channel.add.vip", vipAlias},
		{"twitch.add.vip", vipAlias},
	} {
		meta := entry.meta
		if err := r.Register(entry.name, m.vip, &meta); err != nil {
			return err
		}
	}

	if err := r.Register("unvip", m.unvip, &ast.Metadata{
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

	if err := r.Register("ban", m.ban, &ast.Metadata{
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

	if err := r.Register("ban.self", m.banSelf, &ast.Metadata{
		Description:  "AI chat only: bans or times out the verified chatter whose current message broke channel rules. Takes no username. Provide seconds for a timeout; omit for a permanent ban. Cannot affect anyone else.",
		Syntax:       "ban.self [seconds]",
		Category:     "moderation",
		Examples:     []string{"ban.self 600", "ban.self"},
		MinUserLevel: 1,
		Destructive:  true,
		Surfaces:     []ast.Surface{ast.SurfaceAction},
		Keywords:     []string{"self moderation", "timeout current chatter", "ban current chatter", "moderar usuario actual"},
	}); err != nil {
		return err
	}

	if err := r.Register("ban.mod", m.banMod, &ast.Metadata{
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

	modMeta := ast.Metadata{
		Description:  "Grants moderator to a user. Optional days makes it temporary (premium/pro plans only, 1-365 days).",
		Syntax:       "add.mod username [days]",
		Category:     "moderation",
		Examples:     []string{"add.mod trusteduser", "add.mod trusteduser 30"},
		MinUserLevel: 8,
		Keywords:     []string{"moderator", "grant mod", "dar mod", "agregar moderador"},
	}
	modAlias := modMeta
	modAlias.AliasOf = "add.mod"
	for _, entry := range []struct {
		name string
		meta ast.Metadata
	}{
		{"mod", modAlias},
		{"add.mod", modMeta},
		{"channel.add.mod", modAlias},
		{"twitch.add.mod", modAlias},
	} {
		meta := entry.meta
		if err := r.Register(entry.name, m.mod, &meta); err != nil {
			return err
		}
	}

	if err := r.Register("unmod", m.unmod, &ast.Metadata{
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

	if err := r.Register("permit", m.permit, &ast.Metadata{
		Description:  "Grants a temporary bypass of the channel moderation filters (caps, links, emote spam, blacklist). With a username only that user is permitted; with only a number everyone is permitted for that many seconds; with no arguments everyone is permitted for 60 seconds.",
		Syntax:       "permit [username] [seconds]",
		Category:     "moderation",
		Examples:     []string{"permit", "permit gooduser", "permit 120", "permit gooduser 120"},
		MinUserLevel: 7,
		Keywords:     []string{"permit", "allow link", "bypass filter", "permitir", "permitir enlace", "excepcion"},
	}); err != nil {
		return err
	}

	if err := r.Register("clear.chat", m.clearChat, &ast.Metadata{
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

	return r.Register("emoteonly", m.emoteonly, &ast.Metadata{
		Description:  "Toggles emote-only mode on/off. Optional seconds auto-disables it after the duration when enabling.",
		Syntax:       "emoteonly [seconds]",
		Category:     "moderation",
		Examples:     []string{"emoteonly", "emoteonly 600"},
		MinUserLevel: 7,
		Keywords:     []string{"emote only", "solo emotes", "modo emotes"},
	})
}

type moderationHandlers struct {
	backend moderationBackend
}

func moderationShouldRemoveModerator(status moderationModStatus) bool {
	return !status.Error && status.IsModerator
}

func moderationDenyIfBelowLevel(commandName string, ec *ast.ExecutionContext) (string, bool) {
	if ec.SkipFunctionPermissions {
		return "", false
	}
	required, ok := moderationLevelRequirements[commandName]
	if !ok {
		return "", false
	}
	actual := ec.UserLevel
	if actual >= required {
		return "", false
	}
	if actual == 0 {
		actual = 1
	}
	return ast.PermissionDeniedMessage(commandName, required, actual), true
}

func moderationParseTimeoutSeconds(raw ast.Value) (seconds int, hasValue bool, valid bool) {
	if raw == nil {
		return 0, false, true
	}
	switch raw.(type) {
	case ast.Null, *ast.Null:
		return 0, false, true
	}
	if doc.TrimSpace(ast.JSString(raw)) == "" {
		return 0, false, true
	}
	parsed := ast.ToNumber(raw)
	if !doc.IsFinite(parsed) || math.Trunc(parsed) != parsed || parsed <= 0 || parsed > moderationMaxTimeoutSeconds {
		return 0, true, false
	}
	return int(parsed), true, true
}

func moderationParseBooleanFlag(raw ast.Value) (val bool, ok bool) {
	if raw == nil {
		return false, false
	}
	switch raw.(type) {
	case ast.Null, *ast.Null:
		return false, false
	}
	normalized := ast.Lower(doc.TrimSpace(ast.JSString(raw)))
	if normalized == "true" {
		return true, true
	}
	if normalized == "false" {
		return false, true
	}
	return false, false
}

func moderationUsageError(reason string) string {
	return fmt.Sprintf("Usage error: %s. Use $(ban.mod user seconds true|false). Seconds must be a positive integer between 1 and %d.", reason, moderationMaxTimeoutSeconds)
}

func moderationNormalizeLogin(value ast.Value) string {
	if !argumentTruthy(value) {
		return ""
	}
	trimmed := doc.TrimSpace(ast.JSString(value))
	return ast.Lower(strings.TrimLeft(trimmed, "@"))
}

func moderationParseJSInt10(raw string) (int, bool) {
	s := doc.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	i := 0
	if s[0] == '+' || s[0] == '-' {
		i = 1
	}
	startDigits := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == startDigits {
		return 0, false
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

func moderationParseTargetAndDays(args []ast.Value, fallback string) (user string, daysRaw string) {
	if len(args) > 0 {
		user = moderationNormalizeLogin(args[0])
		if len(args) > 1 && args[1] != nil {
			switch args[1].(type) {
			case ast.Null, *ast.Null:
			default:
				daysRaw = doc.TrimSpace(ast.JSString(args[1]))
			}
		}
		return user, daysRaw
	}
	parts := ast.SplitSpace(fallback)
	if len(parts) > 0 {
		user = moderationNormalizeLogin(parts[0])
	}
	if len(parts) > 1 {
		daysRaw = parts[1]
	}
	return user, daysRaw
}

func moderationParseDurationDays(raw string) (days int, present bool, valid bool) {
	if raw == "" {
		return 0, false, true
	}
	parsed, ok := moderationParseJSInt10(raw)
	if !ok || parsed < 1 || parsed > moderationMaxTempRoleDays {
		return 0, true, false
	}
	return parsed, true, true
}

func moderationChannelName(ctx context.Context, ec *ast.ExecutionContext, b moderationBackend) string {
	if ec.Streamer != nil && ec.Streamer.Name != "" {
		return ec.Streamer.Name
	}
	return b.GetChannelName(ctx, ec.BroadcasterID)
}

func moderationParseWarnArgs(raw string) (login, reason string, ok bool) {
	s := doc.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	if s[0] == '@' {
		s = s[1:]
	}
	i := 0
	for i < len(s) && i < 25 && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '_') {
		i++
	}
	if i == 0 || i >= len(s) {
		return "", "", false
	}
	r, size := utf8.DecodeRuneInString(s[i:])
	if r == utf8.RuneError && size == 1 || !doc.IsJSSpace(r) {
		return "", "", false
	}
	login = strings.ToLower(s[:i])
	reason = doc.TrimSpace(s[i+size:])
	if reason == "" {
		return "", "", false
	}
	return login, reason, true
}

type moderationPermitTarget struct {
	Login   string
	Seconds int
	Error   string
}

func moderationParsePermitSeconds(raw string) (seconds int, isNumeric bool, valid bool) {
	if !moderationDigitsPattern.MatchString(raw) {
		return 0, false, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < moderationPermitMinSeconds || n > moderationPermitMaxSeconds {
		return 0, true, false
	}
	return n, true, true
}

func moderationParsePermitArgs(rawArgs []string) moderationPermitTarget {
	args := make([]string, 0, len(rawArgs))
	for _, a := range rawArgs {
		if trimmed := doc.TrimSpace(a); trimmed != "" {
			args = append(args, trimmed)
		}
	}
	if len(args) == 0 {
		return moderationPermitTarget{Seconds: moderationPermitDefaultSeconds}
	}
	if len(args) > 2 {
		return moderationPermitTarget{Error: moderationPermitUsage}
	}

	first := args[0]
	firstSeconds, firstIsNum, firstValid := moderationParsePermitSeconds(first)

	if len(args) == 1 {
		if firstIsNum && firstValid {
			return moderationPermitTarget{Seconds: firstSeconds}
		}
		if firstIsNum && !firstValid {
			return moderationPermitTarget{Error: fmt.Sprintf("Duration must be between %d and %d seconds.", moderationPermitMinSeconds, moderationPermitMaxSeconds)}
		}
		login := ast.Lower(strings.TrimLeft(doc.TrimSpace(first), "@"))
		if !moderationLoginPattern.MatchString(login) {
			return moderationPermitTarget{Error: moderationPermitUsage}
		}
		return moderationPermitTarget{Login: login, Seconds: moderationPermitDefaultSeconds}
	}

	login := ast.Lower(strings.TrimLeft(doc.TrimSpace(first), "@"))
	if firstIsNum || !moderationLoginPattern.MatchString(login) {
		return moderationPermitTarget{Error: moderationPermitUsage}
	}

	seconds, isNum, valid := moderationParsePermitSeconds(args[1])
	if !isNum || !valid {
		return moderationPermitTarget{Error: fmt.Sprintf("Duration must be a number between %d and %d seconds.", moderationPermitMinSeconds, moderationPermitMaxSeconds)}
	}
	return moderationPermitTarget{Login: login, Seconds: seconds}
}

func (m *moderationHandlers) warn(c *ast.Call) (ast.Value, error) {
	raw := doc.TrimSpace(ast.JoinArgs(c.Args, " "))
	login, reason, ok := moderationParseWarnArgs(raw)
	if !ok {
		return "Usage: $(warn username reason)", nil
	}
	if doc.RuneCount(reason) > 500 {
		return "warn: reason must be at most 500 characters", nil
	}
	target := m.backend.GetUserByLogin(c.Ctx, login)
	if target.Error || target.Data == nil || target.Data.ID == "" {
		msg := target.Message
		if msg == "" {
			msg = "User not found"
		}
		return "warn: " + msg, nil
	}
	res := m.backend.WarnUser(c.Ctx, c.Exec.BroadcasterID, target.Data.ID, reason)
	if res.Error {
		return "warn: " + res.Message, nil
	}
	return "", nil
}

func (m *moderationHandlers) vip(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("vip", c.Exec); ok {
		return denied, nil
	}
	user, daysRaw := moderationParseTargetAndDays(c.Args, c.Exec.Argument)
	if user == "" {
		return "Usage: $(add.vip user [days])", nil
	}
	userRes := m.backend.GetUserByLogin(c.Ctx, user)
	if userRes.Error || userRes.Data == nil {
		if userRes.Message != "" {
			return userRes.Message, nil
		}
		return "User not found", nil
	}
	addRes := m.backend.AddChannelVIP(c.Ctx, c.Exec.BroadcasterID, userRes.Data.ID)
	if addRes.Error {
		if addRes.Message != "" {
			return addRes.Message, nil
		}
		return "Error adding VIP", nil
	}
	if daysRaw == "" || !c.Exec.UserPlan.Paid() {
		return "", nil
	}
	days, present, valid := moderationParseDurationDays(daysRaw)
	if !valid {
		return fmt.Sprintf("Invalid days value. Days must be between 1 and %d.", moderationMaxTempRoleDays), nil
	}
	if !present || days == 0 {
		return "", nil
	}
	now := doc.JSTime(m.backend.Now())
	expireTimestamp := now.Add(time.Duration(days) * 24 * time.Hour)
	channelName := moderationChannelName(c.Ctx, c.Exec, m.backend)
	if err := m.backend.UpsertTempVIP(c.Ctx, moderationTempVIPRecord{
		ChannelID:       c.Exec.BroadcasterID,
		UserID:          userRes.Data.ID,
		Username:        userRes.Data.Login,
		Channel:         channelName,
		DurationDays:    days,
		Now:             now,
		ExpireTimestamp: expireTimestamp,
	}); err != nil {
		return nil, err
	}
	return "", nil
}

func (m *moderationHandlers) unvip(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("unvip", c.Exec); ok {
		return denied, nil
	}
	user := ast.JoinArgs(c.Args, " ")
	if user == "" {
		user = c.Exec.Argument
	}
	if user == "" {
		return "", nil
	}
	userRes := m.backend.GetUserByLogin(c.Ctx, ast.Lower(user))
	if userRes.Error || userRes.Data == nil {
		return "", nil
	}
	res := m.backend.RemoveChannelVIP(c.Ctx, c.Exec.BroadcasterID, userRes.Data.ID)
	if res.Error {
		return res.Message, nil
	}
	return "", nil
}

func (m *moderationHandlers) ban(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("ban", c.Exec); ok {
		return denied, nil
	}
	user := c.Exec.Argument
	if argumentTruthy(arg(c, 0)) {
		user = ast.JSString(arg(c, 0))
	}
	var duration *int
	if argumentTruthy(arg(c, 1)) {
		if parsed, ok := moderationParseJSInt10(ast.JSString(arg(c, 1))); ok && parsed != 0 {
			duration = &parsed
		}
	}
	if user == "" {
		return "", nil
	}
	userRes := m.backend.GetUserByLogin(c.Ctx, ast.Lower(user))
	if userRes.Error || userRes.Data == nil {
		return "", nil
	}
	res := m.backend.Ban(c.Ctx, c.Exec.BroadcasterID, userRes.Data.ID, twitch.BotAccountID, duration, "Special command timeout")
	if res.Error {
		return res.Message, nil
	}
	return "", nil
}

func (m *moderationHandlers) banSelf(c *ast.Call) (ast.Value, error) {
	ec := c.Exec
	if ec.Authorization == nil || ec.Authorization.Origin != "llm" || ec.SkipFunctionPermissions ||
		!moderationDigitsPattern.MatchString(ec.UserID) || ec.UserID == ec.BroadcasterID ||
		ec.UserID == twitch.BotAccountID || ec.UserLevel >= 7 {
		return "Error: self moderation requires a verified non-moderator chat message", nil
	}
	if len(c.Args) > 1 {
		return "Usage: $(ban.self [seconds])", nil
	}
	seconds, hasDuration, valid := moderationParseTimeoutSeconds(arg(c, 0))
	if !valid {
		return fmt.Sprintf("Error: seconds must be an integer between 1 and %d", moderationMaxTimeoutSeconds), nil
	}
	var duration *int
	if hasDuration {
		duration = &seconds
	}
	res := m.backend.Ban(c.Ctx, ec.BroadcasterID, ec.UserID, twitch.BotAccountID, duration, "DimaBot AI channel rule violation")
	if res.Error {
		return "Error: " + res.Message, nil
	}
	return "", nil
}

func (m *moderationHandlers) banMod(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("ban", c.Exec); ok {
		return denied, nil
	}
	rawUser := c.Exec.Argument
	if argumentTruthy(arg(c, 0)) {
		rawUser = ast.JSString(arg(c, 0))
	}
	user := ast.Lower(strings.TrimPrefix(doc.TrimSpace(rawUser), "@"))
	argStrings := make([]string, len(c.Args))
	for i, a := range c.Args {
		argStrings[i] = ast.JSString(a)
	}
	m.backend.LogInfo("Executing ban.mod special function", core.Fields{
		"channelID": c.Exec.BroadcasterID,
		"args":      argStrings,
		"user":      user,
		"userLevel": c.Exec.UserLevel,
		"timestamp": doc.ISOTime(m.backend.Now()),
	})

	if user == "" {
		return moderationUsageError("Missing target user"), nil
	}

	seconds, hasDuration, validDuration := moderationParseTimeoutSeconds(arg(c, 1))
	if !validDuration {
		m.backend.LogError("ban.mod validation failed: invalid seconds", core.Fields{
			"channelID": c.Exec.BroadcasterID,
			"user":      user,
			"seconds":   arg(c, 1),
			"timestamp": doc.ISOTime(m.backend.Now()),
		})
		return moderationUsageError("Invalid seconds value"), nil
	}

	returnModVal, hasReturnMod := moderationParseBooleanFlag(arg(c, 2))
	if len(c.Args) > 2 && c.Args[2] != nil && !hasReturnMod {
		m.backend.LogError("ban.mod validation failed: invalid return_mod", core.Fields{
			"channelID": c.Exec.BroadcasterID,
			"user":      user,
			"returnMod": arg(c, 2),
			"timestamp": doc.ISOTime(m.backend.Now()),
		})
		return moderationUsageError("return_mod must be true or false"), nil
	}

	returnMod := hasReturnMod && returnModVal
	if returnMod && !hasDuration {
		m.backend.LogError("ban.mod validation failed: return_mod without valid timeout", core.Fields{
			"channelID": c.Exec.BroadcasterID,
			"user":      user,
			"seconds":   arg(c, 1),
			"returnMod": arg(c, 2),
			"timestamp": doc.ISOTime(m.backend.Now()),
		})
		return moderationUsageError("return_mod=true requires a valid timeout seconds value"), nil
	}

	userRes := m.backend.GetUserByLogin(c.Ctx, user)
	if userRes.Error || userRes.Data == nil {
		return "User not found", nil
	}
	targetUserID := userRes.Data.ID
	targetUserLogin := userRes.Data.Login
	if targetUserLogin == "" {
		targetUserLogin = user
	}

	modStatus := m.backend.IsModeratorByID(c.Ctx, c.Exec.BroadcasterID, targetUserID)
	if modStatus.Error {
		if modStatus.Message != "" {
			return modStatus.Message, nil
		}
		return "Unable to determine whether the user is a moderator", nil
	}

	wasModerator := moderationShouldRemoveModerator(modStatus)
	if wasModerator {
		removeRes := m.backend.RemoveChannelModerator(c.Ctx, c.Exec.BroadcasterID, targetUserID)
		if removeRes.Error {
			if removeRes.Message != "" {
				return removeRes.Message, nil
			}
			return "Unable to remove moderator status before banning", nil
		}
	}

	var durationPtr *int
	if hasDuration {
		durationPtr = &seconds
	}
	banRes := m.backend.Ban(c.Ctx, c.Exec.BroadcasterID, targetUserID, twitch.BotAccountID, durationPtr, "Special command timeout")
	if banRes.Error {
		if banRes.Message != "" {
			return banRes.Message, nil
		}
		return "Error applying ban/timeout", nil
	}

	// Restoration must use the role observed before unmod/timeout. A viewer
	// opting into return_mod must never receive a new moderator grant.
	if !returnMod || !hasDuration || !wasModerator {
		return "", nil
	}

	nowMs := m.backend.Now().UnixMilli()
	restoreAt := nowMs + int64(seconds+5)*1000
	job := moderationRestoreJob{
		JobID:     moderationCreateRestoreJobID(c.Exec.BroadcasterID, targetUserID, nowMs, m.backend.RandIntN),
		ChannelID: c.Exec.BroadcasterID,
		UserID:    targetUserID,
		UserLogin: targetUserLogin,
		Attempts:  0,
		ExecuteAt: restoreAt,
	}
	if err := m.backend.ScheduleRestoreModerator(c.Ctx, job); err != nil {
		m.backend.LogError("Failed to schedule restore mod job after timeout", core.Fields{
			"channelID": c.Exec.BroadcasterID,
			"userID":    targetUserID,
			"userLogin": targetUserLogin,
			"duration":  seconds,
			"restoreAt": restoreAt,
			"error":     err.Error(),
			"timestamp": doc.ISOTime(m.backend.Now()),
		})
		return "Timeout applied, but failed to schedule moderator restore", nil
	}
	return "", nil
}

func (m *moderationHandlers) mod(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("mod", c.Exec); ok {
		return denied, nil
	}
	user, daysRaw := moderationParseTargetAndDays(c.Args, c.Exec.Argument)
	if user == "" {
		return "Usage: $(add.mod user [days])", nil
	}
	userRes := m.backend.GetUserByLogin(c.Ctx, ast.Lower(user))
	if userRes.Error || userRes.Data == nil {
		if userRes.Message != "" {
			return userRes.Message, nil
		}
		return "User not found", nil
	}
	addRes := m.backend.AddModerator(c.Ctx, c.Exec.BroadcasterID, userRes.Data.ID)
	if addRes.Error || addRes.Status != http.StatusOK {
		if addRes.Message != "" {
			return addRes.Message, nil
		}
		return "Error adding moderator", nil
	}
	if daysRaw == "" || !c.Exec.UserPlan.Paid() {
		return "", nil
	}
	days, present, valid := moderationParseDurationDays(daysRaw)
	if !valid {
		return fmt.Sprintf("Invalid days value. Days must be between 1 and %d.", moderationMaxTempRoleDays), nil
	}
	if !present || days == 0 {
		return "", nil
	}
	now := doc.JSTime(m.backend.Now())
	expireTimestamp := now.Add(time.Duration(days) * 24 * time.Hour)
	channelName := moderationChannelName(c.Ctx, c.Exec, m.backend)
	if err := m.backend.UpsertTempMod(c.Ctx, moderationTempModRecord{
		ChannelID:       c.Exec.BroadcasterID,
		UserID:          userRes.Data.ID,
		Username:        userRes.Data.Login,
		Channel:         channelName,
		DurationDays:    days,
		Now:             now,
		ExpireTimestamp: expireTimestamp,
	}); err != nil {
		return nil, err
	}
	return "", nil
}

func (m *moderationHandlers) unmod(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("unmod", c.Exec); ok {
		return denied, nil
	}
	user := ast.JoinArgs(c.Args, " ")
	if user == "" {
		user = c.Exec.Argument
	}
	if user == "" {
		return "", nil
	}
	userRes := m.backend.GetUserByLogin(c.Ctx, ast.Lower(user))
	if userRes.Error || userRes.Data == nil {
		return "", nil
	}
	res := m.backend.RemoveChannelModerator(c.Ctx, c.Exec.BroadcasterID, userRes.Data.ID)
	if res.Error {
		return res.Message, nil
	}
	return "", nil
}

func (m *moderationHandlers) clearChat(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("clear.chat", c.Exec); ok {
		return denied, nil
	}
	res := m.backend.ClearChat(c.Ctx, c.Exec.BroadcasterID, twitch.BotAccountID)
	if res.Error {
		return res.Message, nil
	}
	return "", nil
}

func (m *moderationHandlers) emoteonly(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("emoteonly", c.Exec); ok {
		return denied, nil
	}
	var duration int
	var hasDuration bool
	if argumentTruthy(arg(c, 0)) {
		if parsed, ok := moderationParseJSInt10(ast.JSString(arg(c, 0))); ok && parsed != 0 {
			duration = parsed
			hasDuration = true
		}
	}
	current := m.backend.GetOnlyEmotes(c.Ctx, c.Exec.BroadcasterID, twitch.BotAccountID)
	if current.Error {
		return "", nil
	}
	newMode := !current.Enabled
	res := m.backend.SetOnlyEmotes(c.Ctx, c.Exec.BroadcasterID, newMode, twitch.BotAccountID)
	if res.Error {
		return "", nil
	}
	if hasDuration && newMode {
		channelID := c.Exec.BroadcasterID
		delay := time.Duration(duration) * time.Second
		m.backend.ScheduleTimer(c.Ctx, delay, func(runCtx context.Context) {
			_ = m.backend.SetOnlyEmotes(runCtx, channelID, false, twitch.BotAccountID)
		})
	}
	return "", nil
}

func (m *moderationHandlers) permit(c *ast.Call) (ast.Value, error) {
	if denied, ok := moderationDenyIfBelowLevel("permit", c.Exec); ok {
		return denied, nil
	}
	var rawArgs []string
	if len(c.Args) > 0 {
		rawArgs = make([]string, len(c.Args))
		for i, a := range c.Args {
			rawArgs[i] = ast.JSString(a)
		}
	} else {
		rawArgs = ast.SplitSpace(c.Exec.Argument)
	}
	parsed := moderationParsePermitArgs(rawArgs)
	if parsed.Error != "" {
		return parsed.Error, nil
	}
	if err := m.backend.GrantPermit(c.Ctx, c.Exec.BroadcasterID, parsed.Seconds, parsed.Login); err != nil {
		m.backend.LogError("Error granting moderation permit", core.Fields{
			"channelID": c.Exec.BroadcasterID,
			"login":     parsed.Login,
			"seconds":   parsed.Seconds,
			"error":     err.Error(),
			"timestamp": doc.ISOTime(m.backend.Now()),
		})
		return "Failed to grant permit", nil
	}
	if parsed.Login != "" {
		return fmt.Sprintf("@%s has been permitted to bypass moderation filters for %d seconds", parsed.Login, parsed.Seconds), nil
	}
	return fmt.Sprintf("Everyone has been permitted to bypass moderation filters for %d seconds", parsed.Seconds), nil
}
