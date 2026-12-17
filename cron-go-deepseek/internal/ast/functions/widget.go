package functions

import (
	"context"
	"regexp"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	widgetsint "dimacron/internal/widgets"
)

var communityWidgetDottedStartPattern = regexp.MustCompile(`(?i)^[a-z0-9_]`)

func communityWidgetSignalHandler(targeted bool) ast.Handler {
	return func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
		if call == nil || call.Context == nil {
			return "Error: widget_signal_context_required", nil
		}
		c := call.Context
		if c.EnforceFunctionPermissions != false || c.Authorization == nil || c.Authorization.Origin != "authored" ||
			c.TimerDepth > 0 || c.Platform != "twitch" {
			return "Error: widget_signal_context_required", nil
		}
		values := make([]string, len(args))
		for index, arg := range args {
			values[index] = ValueString(arg)
		}
		var target *string
		if targeted {
			first := ""
			if len(values) > 0 {
				first = values[0]
				values = values[1:]
			}
			trimmed := strings.TrimSpace(first)
			target = &trimmed
		}
		name := ""
		if len(values) > 0 {
			name = values[0]
			values = values[1:]
		}
		name = strings.ToLower(strings.TrimSpace(name))
		if len(values) > 1 && values[0] == "." && communityWidgetDottedStartPattern.MatchString(values[1]) {
			return "Error: invalid_widget_signal_name", nil
		}
		value := strings.TrimSpace(strings.Join(values, " "))
		if invalid := widgetsint.SignalError(name, value, target); invalid != "" {
			return "Error: " + invalid, nil
		}
		identity, status := ast.NextWidgetSignal(c.EffectContext, c.BroadcasterID)
		if status == "limit" {
			widgetsint.CountSkippedSignal(ctx, call.Env, c.BroadcasterID)
			return "", nil
		}
		if status != "" || identity == nil {
			return "Error: widget_signal_context_required", nil
		}
		keyword := strings.HasPrefix(c.ScopeName, "keyword:")
		kind := "event"
		if identity.Origin.Kind == "chat-command" {
			if keyword {
				kind = "keyword"
			} else {
				kind = "command"
			}
		}
		sourceName := ""
		if keyword {
			if len(c.ScopeAliases) > 0 {
				sourceName = c.ScopeAliases[0]
			}
		} else if c.CommandName != "" {
			sourceName = c.CommandName
		} else {
			sourceName = c.ScopeName
		}
		actor := widgetsint.SignalActor{
			UserID:      identity.Actor.UserID,
			DisplayName: identity.Actor.DisplayName,
		}
		if identity.Actor.Chat != nil {
			actor.HasChat = true
			actor.ChatLogin = identity.Actor.Chat.Login
			actor.BadgeSetIDs = make([]string, 0, len(identity.Actor.Chat.Badges))
			for _, badge := range identity.Actor.Chat.Badges {
				actor.BadgeSetIDs = append(actor.BadgeSetIDs, badge.SetID)
			}
		}
		at := platform.Now(call.Env).UnixMilli()
		signal := widgetsint.BuildSignal(widgetsint.BuildSignalInput{
			Name:   name,
			Value:  value,
			User:   widgetsint.SignalUserFromActor(c.BroadcasterID, actor),
			Source: widgetsint.SignalSource{Kind: kind, Name: communityTruncateRunes(sourceName, 80)},
			Target: target,
			At:     &at,
		})
		widgetsint.PublishSignal(ctx, call.Env, c.BroadcasterID, signal, identity.ActionKey)
		return "", nil
	}
}

func communityWidgetCommonKeywords() []string {
	return []string{"widget", "custom widget", "overlay", "overlay studio", "signal", "señal", "widget personalizado", "mascota", "pet", "comando"}
}

func communityWidgetWhereText() string {
	return "Works in Twitch chat commands, keywords and event actions (not timers, channel-point rewards or AI requests). Widgets receive it when their widget.json uses \"signals\". Silent in chat."
}

func communityRegisterWidget(r *ast.Registry, _ Adapters) error {
	if err := r.Register("widget.signal", communityWidgetSignalHandler(false), ast.FunctionMeta{
		Description: "Sends a named signal with an optional value to the channel's Overlay Studio custom widgets; the widget's code decides what it does (a pet eats, a wheel spins, colours change). " +
			communityWidgetWhereText() + " Names: letters, digits and _ (max 40); value up to 500 characters.",
		Syntax:   "widget.signal name value",
		Category: "overlay",
		PlanTier: ast.PlanFree,
		Surfaces: []string{"authoring"},
		Examples: []string{"widget.signal hype", "widget.signal feed &p1", "widget.signal theme night"},
		Keywords: communityWidgetCommonKeywords(),
	}); err != nil {
		return err
	}
	return r.Register("widget.signal.to", communityWidgetSignalHandler(true), ast.FunctionMeta{
		Description: "Like widget.signal, but only custom widget layers with this name react (quote names with spaces; published names count). " + communityWidgetWhereText(),
		Syntax:      "widget.signal.to \"layer name\" name value",
		Category:    "overlay",
		PlanTier:    ast.PlanFree,
		Surfaces:    []string{"authoring"},
		Examples:    []string{"widget.signal.to \"Chat box\" focus on", "widget.signal.to Wheel spin"},
		Keywords:    communityWidgetCommonKeywords(),
	})
}
