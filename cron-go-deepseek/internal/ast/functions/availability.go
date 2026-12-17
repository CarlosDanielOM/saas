package functions

import (
	"context"
	"strconv"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	"dimacron/internal/timers"
)

type availabilitySetFunc func(ctx context.Context, env *platform.Env, kind, channelID, name string, enabled bool, seconds *float64) error

func availabilityDefaultSetter(ctx context.Context, env *platform.Env, kind, channelID, name string, enabled bool, seconds *float64) error {
	_, err := timers.SetAvailability(ctx, env, kind, channelID, name, enabled, seconds)
	return err
}

// registerOverlay calls this registration after the overlay queue controls.
func registerAvailabilityFunctions(r *ast.Registry, deps Adapters) error {
	return availabilityRegister(r, deps, availabilityDefaultSetter)
}

func availabilityRegister(r *ast.Registry, deps Adapters, setter availabilitySetFunc) error {
	if setter == nil {
		setter = availabilityDefaultSetter
	}
	service := timers.NewAvailabilityService(deps.Env)
	for _, adapter := range service.Adapters() {
		if adapter == nil {
			continue
		}
		targetName := adapter.Name()
		for _, enabled := range []bool{true, false} {
			name := "enable." + targetName
			if !enabled {
				name = "disable." + targetName
			}
			handler := func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
				env := deps.Env
				if call != nil && call.Env != nil {
					env = call.Env
				}
				return availabilityHandler(ctx, call, args, name, targetName, enabled, env, setter)
			}
			if err := r.Register(name, handler, availabilityMetadata(name, targetName, enabled)); err != nil {
				return err
			}
		}
	}
	return nil
}

func availabilityMetadata(name, targetName string, enabled bool) ast.FunctionMeta {
	verb := "Disables"
	if enabled {
		verb = "Enables"
	}
	exampleName := "\"Hydrate\""
	if targetName == "command" {
		exampleName = "discord"
	}
	enableLabel := "disable"
	spanishLabel := "desactivar"
	if enabled {
		enableLabel = "enable"
		spanishLabel = "activar"
	}
	return ast.FunctionMeta{
		Description: verb + " a " + targetName + " in this channel. Quote names containing spaces. Optional 1-" +
			strconv.Itoa(timers.MaxAvailabilitySeconds) +
			" seconds restores the previous state after the duration, including after restarts. Repeating the same timed change extends it; omitting duration cancels any pending restoration.",
		Syntax:       name + " \"name\" [seconds]",
		Category:     "availability",
		Examples:     []string{name + " " + exampleName, name + " " + exampleName + " 300"},
		MinUserLevel: 7,
		Destructive:  !enabled,
		Keywords:     []string{enableLabel, targetName, "temporary", "availability", spanishLabel},
	}
}

func availabilityHandler(ctx context.Context, call *ast.Call, args []ast.Value, name, targetName string, enabled bool, env *platform.Env, setter availabilitySetFunc) (ast.Value, error) {
	usage := "Usage: $(" + name + " \"name\" [seconds]) — quote names containing spaces"
	if len(args) < 1 || len(args) > 2 {
		return usage, nil
	}
	trimmedName := timers.TrimJSWhitespace(ValueString(args[0]))
	if trimmedName == "" {
		return usage, nil
	}
	var seconds *float64
	if len(args) == 2 {
		value, _ := ParseJavascriptNumber(args[1])
		seconds = &value
	}
	channelID := ""
	if call != nil && call.Context != nil {
		channelID = call.Context.BroadcasterID
	}
	if setter == nil {
		setter = availabilityDefaultSetter
	}
	if err := setter(ctx, env, targetName, channelID, trimmedName, enabled, seconds); err != nil {
		return name + ": " + err.Error(), nil
	}
	return "", nil
}
