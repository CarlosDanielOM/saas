package functions

import (
	"context"
	"errors"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

// overlayOwnerLookupFunc resolves the Global Overlay Studio owner account for
// the originating platform. It returns whether a matching user exists and,
// when found, the first linked Twitch account ID on that owner.
type overlayOwnerLookupFunc func(ctx context.Context, env *platform.Env, platformName, broadcasterID string) (bool, string, error)

// overlayTokenProvider is implemented by the shared Twitch integration client.
type overlayTokenProvider interface {
	GetAccountTokenByID(ctx context.Context, id, accountType, rejectedAccessToken string) (string, error)
}

func overlayActionList() []string {
	return []string{"skip", "pause", "resume", "clear"}
}

func overlayPlatformList() []string {
	return []string{"all", "twitch", "kick"}
}

func overlayBehavior(action string) string {
	switch action {
	case "skip":
		return "Stops current event playback and advances the queue"
	case "pause":
		return "Holds new playback while the current event finishes"
	case "resume":
		return "Continues held playback"
	case "clear":
		return "Removes pending events while current playback continues"
	default:
		return ""
	}
}

// registerOverlay registers both available AST groups in this domain:
// overlay queue controls and availability enable/disable actions.
func registerOverlay(r *ast.Registry, deps Adapters) error {
	if err := overlayRegister(r, deps, overlayFindLinkedOwner); err != nil {
		return err
	}
	return registerAvailabilityFunctions(r, deps)
}

func overlayRegister(r *ast.Registry, deps Adapters, lookup overlayOwnerLookupFunc) error {
	if lookup == nil {
		lookup = overlayFindLinkedOwner
	}
	for _, action := range overlayActionList() {
		behavior := overlayBehavior(action)
		for _, platformName := range overlayPlatformList() {
			name := "overlay." + action
			if platformName != "all" {
				name += "." + platformName
			}
			handler := func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
				env := deps.Env
				if call != nil && call.Env != nil {
					env = call.Env
				}
				return overlayHandler(ctx, call, args, name, action, platformName, env, lookup)
			}
			if err := r.Register(name, handler, overlayMetadata(name, behavior, action, platformName)); err != nil {
				return err
			}
		}
	}
	return nil
}

func overlayMetadata(name, behavior, action, platformName string) ast.FunctionMeta {
	scope := "all event origins"
	if platformName != "all" {
		scope = platformName + " events only"
	}
	return ast.FunctionMeta{
		Description:  behavior + ". Applies to " + scope + " across this owner’s Global Overlay scenes.",
		Syntax:       name,
		Category:     "overlay",
		Examples:     []string{name},
		MinUserLevel: 7,
		Destructive:  action == "skip" || action == "clear",
		PlanTier:     ast.PlanFree,
		Keywords:     []string{"overlay", action, platformName, "queue", "superposición", "cola"},
	}
}

func overlayHandler(ctx context.Context, call *ast.Call, args []ast.Value, name, action, platformName string, env *platform.Env, lookup overlayOwnerLookupFunc) (ast.Value, error) {
	if len(args) != 0 {
		return "Usage: $(" + name + ")", nil
	}
	if call == nil || call.Context == nil {
		return "Error: Overlay controls are temporarily unavailable", nil
	}
	contextState := call.Context
	if contextState.EnforceFunctionPermissions && contextState.UserLevel < 7 {
		return "Error: Moderator permission required", nil
	}
	if contextState.Platform != "twitch" && contextState.Platform != "kick" {
		return "Error: Unsupported originating platform", nil
	}
	result, err := overlayControlAction(ctx, env, lookup, action, platformName, contextState.Platform, contextState.BroadcasterID)
	if err != nil {
		return "Error: Overlay controls are temporarily unavailable", nil
	}
	return result, nil
}

func overlayControlAction(ctx context.Context, env *platform.Env, lookup overlayOwnerLookupFunc, action, platformName, originPlatform, broadcasterID string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if lookup == nil {
		lookup = overlayFindLinkedOwner
	}
	found, linkedTwitchID, err := lookup(ctx, env, originPlatform, broadcasterID)
	if err != nil {
		return "", err
	}
	if !found {
		return "Error: Overlay owner account unavailable", nil
	}
	channel := broadcasterID
	if originPlatform != "twitch" {
		channel = linkedTwitchID
	}
	if channel == "" {
		return "Error: No linked Global Overlay Studio account", nil
	}
	token, err := overlayAccountToken(ctx, env, channel)
	if err != nil {
		// TwitchStreamers.getAccountTokenById catches failures and returns null.
		token = ""
	}
	if token == "" {
		return "Error: Reconnect the overlay owner’s account in the dashboard", nil
	}
	return overlaySendQueueControl(ctx, env, channel, token, action, platformName)
}

func overlayAccountToken(ctx context.Context, env *platform.Env, channel string) (string, error) {
	if env != nil {
		if provider, ok := env.Twitch.(overlayTokenProvider); ok && provider != nil {
			return provider.GetAccountTokenByID(ctx, channel, "twitch", "")
		}
	}
	if env == nil || env.Cache == nil {
		return "", errors.New("overlay: cache client is not configured")
	}
	client := twitchint.New(env)
	return client.GetAccountTokenByID(ctx, channel, "twitch", "")
}
