package ast

import (
	"context"
	"math"
	"strings"
)

// SpecialContext is what a command, event, redemption, timer or worker
// renders with (TS ISpecialParserContext). Zero values mean "absent".
type SpecialContext struct {
	Effect         *Effect
	ReferenceState *ReferenceState
	ChannelID      string
	ScopeType      string
	ScopeName      string
	ScopeAliases   []string
	EventData      map[string]any
	EventsubData   map[string]any
	Argument       string
	// LiteralArguments keeps &pN/&t values literal inside AST functions.
	LiteralArguments bool
	Count            float64
	Variables        map[string]string
	UserPlan         Plan // "" uses the streamer's plan
	UserLevel        *int // nil: derived from the event (AuthoredUserLevel)
	ExtraContext     map[string]any
}

// SpecialDeps are the per-channel providers a special context needs.
type SpecialDeps struct {
	Streamer *Streamer     // nil when the channel is unknown
	Store    VariableStore // channel-scoped *x/**x store
	// SaveResponses persists %(responses[]) writes; nil is a no-op.
	SaveResponses func(ctx context.Context, responses []string) error
	// OnSpecial, when set, runs once per RenderSpecial right after &pN/&t
	// resolved successfully and before the context is built; it never runs
	// for a placeholder error (no side effects on invalid input).
	OnSpecial func(ctx context.Context)
	// LoadChannel supplies Streamer and Store after OnSpecial. Leave it nil
	// when the caller already loaded them to build the special context.
	LoadChannel func(ctx context.Context, channelID string, plan Plan) (*Streamer, VariableStore, error)
}

// SpecialResult is a rendered authored template (TS ISpecialParserResult).
type SpecialResult struct {
	ParsedText    string
	Count         float64
	CountModified bool
	References    []CommandReferenceRequest
}

// Level returns a pointer for SpecialContext.UserLevel.
func Level(n int) *int { return &n }

func normalizeScopeName(name string) string {
	n := strings.Join(SplitSpace(Trim(name)), "_")
	if n == "" {
		return "default"
	}
	return n
}

func normalizeScopeNames(names []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, n := range names {
		norm := normalizeScopeName(n)
		if norm == "default" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

// eventNumber is Number(value) for decoded event fields, where a JSON null
// decodes to nil.
func eventNumber(v any) float64 {
	if v == nil {
		return 0
	}
	return ToNumber(v)
}

// NewSpecialContext builds the trusted streamer-authored context: functions
// are not level-gated (the command level or event ownership already was),
// references run as the broadcaster, variables are channel-global.
func NewSpecialContext(sc SpecialContext, deps SpecialDeps, literalVariables map[string]string) *ExecutionContext {
	event := sc.EventData
	if event == nil {
		event = map[string]any{}
	}
	eventsub := sc.EventsubData
	if eventsub == nil {
		eventsub = map[string]any{}
	}

	extra := map[string]any{}
	set := func(key string, value string) {
		if value != "" {
			extra[key] = value
		}
	}
	set("userName", firstText(event["chatter_user_name"], event["user_name"], event["from_broadcaster_user_name"], event["moderator_user_name"]))
	set("userLogin", firstText(event["chatter_user_login"], event["user_login"], event["from_broadcaster_user_login"], event["moderator_user_login"]))
	set("userID", firstText(event["chatter_user_id"], event["user_id"], event["from_broadcaster_user_id"], event["moderator_user_id"]))
	set("broadcasterName", firstText(event["broadcaster_user_name"], event["to_broadcaster_user_name"]))
	set("broadcasterLogin", firstText(event["broadcaster_user_login"], event["to_broadcaster_user_login"]))
	set("broadcasterID", firstText(event["broadcaster_user_id"], event["to_broadcaster_user_id"]))
	// bits = eventData.bits || cheer?.bits; a present null counts as 0.
	bits, hasBits := event["bits"], true
	if !truthy(bits) {
		bits, hasBits = nil, false
		if cheer, ok := event["cheer"].(map[string]any); ok {
			bits, hasBits = cheer["bits"]
		}
	}
	if hasBits {
		extra["bits"] = eventNumber(bits)
	}
	if viewers, ok := event["viewers"]; ok {
		extra["viewers"] = eventNumber(viewers)
	}
	for k, v := range sc.ExtraContext {
		extra[k] = v
	}

	level := AuthoredUserLevel(event, sc.UserLevel)
	scopeType := sc.ScopeType
	if scopeType == "" {
		scopeType = "command"
	}
	rawScope := sc.ScopeName
	if rawScope == "" {
		rawScope = firstText(eventsub["name"])
	}
	if rawScope == "" {
		if reward, ok := event["reward"].(map[string]any); ok {
			rawScope = firstText(reward["title"])
		}
	}
	scopeName := normalizeScopeName(rawScope)
	aliases := []string{}
	for _, a := range normalizeScopeNames(sc.ScopeAliases) {
		if a != scopeName {
			aliases = append(aliases, a)
		}
	}
	plan := sc.UserPlan
	if plan == "" && deps.Streamer != nil {
		plan = deps.Streamer.Plan
	}
	plan = ParsePlan(string(plan))

	tags := []string{}
	if level >= LevelBroadcaster {
		tags = []string{"broadcaster"}
	}
	ec := NewExecutionContext()
	ec.BroadcasterID = sc.ChannelID
	if sc.ReferenceState != nil {
		ec.ApplyReferenceState(*sc.ReferenceState)
	}
	ec.Effect = sc.Effect
	ec.Store = deps.Store
	ec.Run.SaveResponses = deps.SaveResponses
	ec.UserID, _ = extra["userID"].(string)
	ec.UserLogin, _ = extra["userLogin"].(string)
	ec.UserDisplayName, _ = extra["userName"].(string)
	ec.UserPlan = plan
	ec.UserLevel = level
	ec.SkipFunctionPermissions = true
	ec.Authorization = &Authorization{Origin: "authored", Identity: &AuthorizationIdentity{Level: float64(level), Tags: tags}}
	ec.Argument = sc.Argument
	if !math.IsNaN(sc.Count) {
		ec.Count = sc.Count
	}
	ec.EventData = event
	ec.EventsubData = eventsub
	ec.ExtraContext = extra
	if deps.Streamer != nil {
		s := *deps.Streamer
		ec.Streamer = &s
	}
	ec.ScopeType = scopeType
	ec.ScopeName = scopeName
	ec.ScopeAliases = aliases
	ec.CommandName = scopeName
	for k, v := range sc.Variables {
		ec.Variables[k] = v
	}
	for k, v := range literalVariables {
		ec.Variables[k] = v
	}
	return ec
}

// RenderSpecial resolves &pN/&t, builds the authored context, renders and
// unescapes the text (TS parseSpecialCommands). The caller trims and
// delivers ParsedText with References.
func (e *Engine) RenderSpecial(ctx context.Context, text string, sc SpecialContext, deps SpecialDeps) (SpecialResult, error) {
	ph := ResolveArgumentPlaceholders(text, sc.Argument, sc.LiteralArguments, nil)
	if ph.Error != "" {
		return SpecialResult{ParsedText: "[Parser error: " + ph.Error + "]", Count: sc.Count}, nil
	}
	if deps.OnSpecial != nil {
		deps.OnSpecial(ctx)
	}
	if deps.LoadChannel != nil {
		streamer, store, err := deps.LoadChannel(ctx, sc.ChannelID, sc.UserPlan)
		if err != nil {
			return SpecialResult{}, err
		}
		deps.Streamer, deps.Store = streamer, store
	}
	ec := NewSpecialContext(sc, deps, ph.Variables)
	rendered, err := e.Render(ctx, ph.Text, ec)
	if err != nil {
		return SpecialResult{}, err
	}
	out := rendered.Context
	return SpecialResult{
		ParsedText:    UnescapeRenderedText(rendered.Text),
		Count:         out.Count,
		CountModified: out.CountModified,
		References:    out.Run.TakeReferences(),
	}, nil
}
