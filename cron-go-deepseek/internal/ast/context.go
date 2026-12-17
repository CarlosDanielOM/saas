package ast

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// NewContext creates a Context with the baseline defaults.
func NewContext() *Context {
	return &Context{
		RandomUserState:            &RandomUserState{Selected: make(map[string]struct{})},
		SharedReads:                make(map[string]any),
		Variables:                  make(map[string]any),
		Arrays:                     make(map[string][]string),
		UserPlan:                   PlanFree,
		UserLevel:                  1,
		EnforceFunctionPermissions: true,
		Count:                      0,
		CountModified:              false,
		CommandReferences:          make([]CommandRef, 0),
		CommandRefBudget:           &RefBudget{Remaining: 50},
		Streamer:                   nil,
		Platform:                   "twitch",
		ScopeType:                  "command",
		ScopeName:                  "",
		ScopeAliases:               make([]string, 0),
		CommandName:                "",
		CommandID:                  "",
		LoopExit:                   LoopExitNone,
		LoopVars:                   make(map[string]string),
		LoopDepth:                  0,
		CommandResponses:           make([]string, 0),
		CommandVariables:           make(map[string]string),
		UserCommandVariables:       make(map[string]string),
		viewerMemo:                 make(map[string]viewerMemoEntry),
	}
}

type placeholderResolution struct {
	text      string
	variables map[string]string
	err       string
}

// ResolveArgumentPlaceholders expands &pN and &t placeholders exactly like the
// baseline parser. In literal mode each resolved value is bound to a seeded
// cmd_arg_* memory variable so it is never evaluated as AST syntax.
func ResolveArgumentPlaceholders(template, argument string, literal bool) (string, map[string]string, string) {
	input := template
	if !strings.Contains(input, "&p") && !strings.Contains(input, "&t") {
		return input, nil, ""
	}
	variables := make(map[string]string)
	prefix := "cmd_arg_" + randomHex(16)
	bind := func(value string) string {
		if !literal {
			return value
		}
		name := fmt.Sprintf("%s_%d", prefix, len(variables))
		variables[name] = value
		return "%(" + name + ")"
	}
	argumentText := strings.TrimSpace(argument)
	argTokens := strings.Fields(argumentText)
	createdPositions := make(map[int]bool)
	maxCreatedPosition := 0
	textModeStarted := false
	textTail := ""
	hasInvalidOrder := false

	var b strings.Builder
	for i := 0; i < len(input); i++ {
		ch := input[i]
		if ch != '&' || i+1 >= len(input) {
			b.WriteByte(ch)
			continue
		}
		next := input[i+1]
		if next == 't' {
			wordBoundary := i+2 >= len(input) || !isASCIIWord(input[i+2])
			if wordBoundary {
				if !textModeStarted {
					textModeStarted = true
					if maxCreatedPosition < len(argTokens) {
						textTail = strings.Join(argTokens[maxCreatedPosition:], " ")
					}
				}
				b.WriteString(bind(textTail))
				i++
				continue
			}
			b.WriteByte(ch)
			continue
		}
		if next == 'p' && i+2 < len(input) && isASCIIDigit(input[i+2]) {
			j := i + 2
			for j < len(input) && isASCIIDigit(input[j]) {
				j++
			}
			digits := input[i+2 : j]
			position := 0
			overflow := false
			for k := 0; k < len(digits); k++ {
				position = position*10 + int(digits[k]-'0')
				if position > 1_000_000_000 {
					overflow = true
					break
				}
			}
			if overflow || position < 1 {
				i = j - 1
				continue
			}
			alreadyCreated := createdPositions[position]
			if textModeStarted && !alreadyCreated {
				hasInvalidOrder = true
				i = j - 1
				continue
			}
			if !alreadyCreated {
				createdPositions[position] = true
				if position > maxCreatedPosition {
					maxCreatedPosition = position
				}
			}
			value := ""
			if position-1 < len(argTokens) {
				value = argTokens[position-1]
			}
			b.WriteString(bind(value))
			i = j - 1
			continue
		}
		b.WriteByte(ch)
	}
	if hasInvalidOrder {
		return b.String(), variables, "cannot create new &pN after &t"
	}
	return b.String(), variables, ""
}

func isASCIIWord(b byte) bool {
	return isIdentPart(b)
}

func randomBytes(n int) []byte {
	out := make([]byte, n)
	if _, err := rand.Read(out); err != nil {
		// crypto/rand failure is unrecoverable; fall back to time-based bytes
		// so callers still receive a bounded unique identifier.
		now := time.Now().UnixNano()
		for i := range out {
			out[i] = byte(now >> (8 * (i % 8)))
		}
	}
	return out
}

func randomHex(n int) string {
	return hex.EncodeToString(randomBytes(n))
}

func newUUID() string {
	b := randomBytes(16)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func normalizeScopeName(scopeName string) string {
	normalized := strings.Join(strings.Fields(strings.TrimSpace(scopeName)), "_")
	if normalized == "" {
		return "default"
	}
	return normalized
}

func normalizeScopeNames(scopeNames []string) []string {
	if len(scopeNames) == 0 {
		return []string{}
	}
	seen := make(map[string]bool)
	out := make([]string, 0, len(scopeNames))
	for _, name := range scopeNames {
		normalized := normalizeScopeName(name)
		if normalized == "default" || seen[normalized] {
			continue
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	return out
}

var moderatorBadgeIDs = map[string]bool{
	"moderator": true, "lead_mod": true, "lead_moderator": true, "mod": true,
}

func inferUserLevelFromBadges(eventData map[string]any) int {
	raw, ok := eventData["badges"]
	if !ok {
		return 1
	}
	var badges []any
	switch value := raw.(type) {
	case []any:
		badges = value
	case []map[string]any:
		badges = make([]any, len(value))
		for i := range value {
			badges[i] = value[i]
		}
	default:
		return 1
	}
	for _, rawBadge := range badges {
		badge, ok := mapValue(rawBadge)
		if !ok {
			continue
		}
		id := ""
		if setID, ok := stringValue(badge["set_id"]); ok && setID != "" {
			id = setID
		} else if rawID, ok := stringValue(badge["id"]); ok {
			id = rawID
		}
		if moderatorBadgeIDs[strings.ToLower(id)] {
			return 7
		}
	}
	return 1
}

func hasChatChatterIdentity(eventData map[string]any) bool {
	for _, key := range []string{"chatter_user_id", "chatter_user_login", "chatter_user_name"} {
		if raw, ok := eventData[key]; ok && isJSTruthy(raw) {
			return true
		}
	}
	return false
}

// ResolveAuthoredAstUserLevel mirrors special_parser.userlevel.ts.
func ResolveAuthoredAstUserLevel(eventData map[string]any, providedUserLevel *int) int {
	inferred := inferUserLevelFromBadges(eventData)
	if providedUserLevel != nil {
		if *providedUserLevel > inferred {
			return *providedUserLevel
		}
		return inferred
	}
	if !hasChatChatterIdentity(eventData) {
		return BroadcasterUserLevel
	}
	return inferred
}

func firstTruthyString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		raw, ok := values[key]
		if !ok || !isJSTruthy(raw) {
			continue
		}
		return jsString(raw)
	}
	return ""
}

func mapValue(value any) (map[string]any, bool) {
	switch v := value.(type) {
	case map[string]any:
		return v, true
	case map[string]string:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = item
		}
		return out, true
	}
	return nil, false
}

func stringValue(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func extractEventContext(eventData map[string]any, eventsubData map[string]any, extra map[string]any) (map[string]any, string, string, string) {
	userName := firstTruthyString(eventData, "chatter_user_name", "user_name", "from_broadcaster_user_name", "moderator_user_name")
	userLogin := firstTruthyString(eventData, "chatter_user_login", "user_login", "from_broadcaster_user_login", "moderator_user_login")
	userID := firstTruthyString(eventData, "chatter_user_id", "user_id", "from_broadcaster_user_id", "moderator_user_id")

	merged := make(map[string]any)
	if userName != "" {
		merged["userName"] = userName
	}
	if userLogin != "" {
		merged["userLogin"] = userLogin
	}
	if userID != "" {
		merged["userID"] = userID
	}
	if broadcasterName := firstTruthyString(eventData, "broadcaster_user_name", "to_broadcaster_user_name"); broadcasterName != "" {
		merged["broadcasterName"] = broadcasterName
	}
	if broadcasterLogin := firstTruthyString(eventData, "broadcaster_user_login", "to_broadcaster_user_login"); broadcasterLogin != "" {
		merged["broadcasterLogin"] = broadcasterLogin
	}
	if broadcasterID := firstTruthyString(eventData, "broadcaster_user_id", "to_broadcaster_user_id"); broadcasterID != "" {
		merged["broadcasterID"] = broadcasterID
	}

	var bitsRaw any
	hasBits := false
	if raw, ok := eventData["bits"]; ok && isJSTruthy(raw) {
		bitsRaw, hasBits = raw, true
	}
	if !hasBits {
		if cheer, ok := mapValue(eventData["cheer"]); ok {
			if raw, ok := cheer["bits"]; ok && isJSTruthy(raw) {
				bitsRaw, hasBits = raw, true
			}
		}
	}
	if hasBits {
		number, _ := jsNumber(bitsRaw)
		merged["bits"] = number
	}
	if raw, ok := eventData["viewers"]; ok && raw != nil {
		number, _ := jsNumber(raw)
		merged["viewers"] = number
	}
	for key, value := range extra {
		merged[key] = value
	}
	_ = eventsubData
	return merged, userID, userLogin, userName
}

func normalizePlan(value Plan) Plan {
	switch Plan(strings.ToLower(strings.TrimSpace(string(value)))) {
	case PlanPremium:
		return PlanPremium
	case PlanPro:
		return PlanPro
	case PlanFree:
		return PlanFree
	}
	return PlanFree
}

// CreateSpecialContext mirrors createSpecialExecutionContext. It loads the
// channel account for plan/streamer fallback, derives chatter and scope
// fields, seeds variables and literal placeholders, and produces the authored
// authorization context.
func CreateSpecialContext(ctx context.Context, accounts AccountLookup, spec ContextSpec, literalVariables map[string]string) (*Context, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var streamer *AccountInfo
	if accounts != nil && spec.ChannelID != "" {
		found, err := accounts.GetTwitchAccount(ctx, spec.ChannelID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Baseline account lookup swallows lookup failures and treats the
			// streamer as unavailable.
			found = nil
		}
		streamer = found
	}
	eventData := spec.EventData
	if eventData == nil {
		eventData = map[string]any{}
	}
	eventsubData := spec.EventsubData
	if eventsubData == nil {
		eventsubData = map[string]any{}
	}

	mergedExtra, userID, userLogin, userName := extractEventContext(eventData, eventsubData, spec.ExtraContext)
	variables := make(map[string]any)
	for key, value := range spec.Variables {
		variables[key] = value
	}
	for key, value := range literalVariables {
		variables[key] = value
	}

	effectiveLevel := ResolveAuthoredAstUserLevel(eventData, spec.UserLevel)

	scopeType := spec.ScopeType
	if scopeType == "" {
		scopeType = "command"
	}
	scopeSource := spec.ScopeName
	if scopeSource == "" {
		if name, ok := eventsubData["name"]; ok && jsTruthy(name) {
			scopeSource = jsString(name)
		}
	}
	if scopeSource == "" {
		if reward, ok := mapValue(eventData["reward"]); ok {
			if title, ok := reward["title"]; ok && jsTruthy(title) {
				scopeSource = jsString(title)
			}
		}
	}
	scopeName := normalizeScopeName(scopeSource)
	aliases := normalizeScopeNames(spec.ScopeAliases)
	filteredAliases := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		if alias != scopeName {
			filteredAliases = append(filteredAliases, alias)
		}
	}

	var userPlan Plan
	if spec.UserPlan != "" {
		userPlan = spec.UserPlan
	} else if streamer != nil && streamer.PlanTier != "" {
		userPlan = normalizePlan(streamer.PlanTier)
	} else {
		userPlan = PlanFree
	}

	authorizationTags := make([]string, 0)
	if effectiveLevel >= BroadcasterUserLevel {
		authorizationTags = append(authorizationTags, "broadcaster")
	}

	context := NewContext()
	context.BroadcasterID = spec.ChannelID
	context.Platform = spec.Platform
	if context.Platform == "" {
		context.Platform = "twitch"
	}
	context.EffectContext = spec.EffectContext
	context.UserID = userID
	context.UserLogin = userLogin
	context.UserDisplayName = userName
	context.UserPlan = userPlan
	context.UserLevel = effectiveLevel
	context.EnforceFunctionPermissions = false
	context.Authorization = &Authorization{
		Origin: "authored",
		Identity: &UserIdentity{
			Level: effectiveLevel,
			Tags:  authorizationTags,
		},
	}
	context.Argument = spec.Argument
	context.Count = spec.Count
	context.EventData = eventData
	context.EventsubData = eventsubData
	context.ExtraContext = mergedExtra
	if streamer != nil {
		context.Streamer = &StreamerData{ID: streamer.ID, Name: streamer.Name}
	}
	context.ScopeType = scopeType
	context.ScopeName = scopeName
	context.ScopeAliases = filteredAliases
	context.CommandName = scopeName
	context.Variables = variables

	if spec.RefState != nil {
		ref := spec.RefState.Clone()
		context.VisitedCommands = ref.VisitedCommands
		context.CommandRefDepth = ref.CommandRefDepth
		context.CommandRefBudget = ref.CommandRefBudget
		context.TimerDepth = ref.TimerDepth
	}
	return context, nil
}

// resolveCommandRefAuthorization mirrors evaluator.ts.
func resolveCommandRefAuthorization(context *Context) CommandExecutionAuthorization {
	if context.EnforceFunctionPermissions == false {
		return CommandExecutionAuthorization{Origin: "authored", Identity: CreateBroadcasterIdentity()}
	}
	fallbackLevel := 1
	if context.UserLevel >= 1 && context.UserLevel <= BroadcasterUserLevel {
		fallbackLevel = context.UserLevel
	} else if context.UserLevel > BroadcasterUserLevel {
		fallbackLevel = BroadcasterUserLevel
	}
	var identity UserIdentity
	if context.Authorization != nil && context.Authorization.Identity != nil {
		identity = ParseUserIdentity(context.Authorization.Identity, fallbackLevel)
	} else {
		identity = CreateUserIdentity(fallbackLevel, nil, "", "")
	}
	return CommandExecutionAuthorization{Origin: "llm", Identity: identity}
}

// resolveViewerID resolves and memoizes a login per run (cap 25).
func resolveViewerID(ctx context.Context, store interface {
	ResolveViewerID(context.Context, string) (string, bool, error)
}, context *Context, login string) (string, bool, error) {
	if context.viewerMemo == nil {
		context.viewerMemo = make(map[string]viewerMemoEntry)
	}
	if entry, ok := context.viewerMemo[login]; ok {
		return entry.id, entry.ok, nil
	}
	if context.viewerLookups >= 25 {
		return "", false, nil
	}
	context.viewerLookups++
	id, ok, err := store.ResolveViewerID(ctx, login)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		// Baseline resolves lookup failures to null and memoizes the failure.
		id, ok = "", false
	}
	context.viewerMemo[login] = viewerMemoEntry{id: id, ok: ok}
	return id, ok, nil
}
