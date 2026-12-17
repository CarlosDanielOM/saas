package functions

import (
	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

// Adapters carries the narrow dependencies available to every function group.
type Adapters struct {
	Env *platform.Env
}

// RegisterAll registers every baseline AST function on r. Registration stops at
// the first error. Group functions are supplied by their owning files:
//
//	registerTwitch     -> channel, twitch, interaction, clip, followage
//	registerModeration -> moderation, defense, pin
//	registerCommunity  -> goals, pet, widget, roulette
//	registerChat       -> chat, trigger, eventsub, tts
//	registerOverlay    -> overlay, availability
//
// The string, counter, flow/delay, random and user groups live in this
// package's own files.
func RegisterAll(r *ast.Registry, deps Adapters) error {
	groups := []func(*ast.Registry, Adapters) error{
		registerOverlay,
		registerCommunity,
		registerModeration,
		registerTwitch,
		registerChat,
		registerUserFunctions,
		registerRandomFunctions,
		registerCountFunctions,
		registerDelayFunctions,
		registerStringFunctions,
	}
	for _, register := range groups {
		if err := register(r, deps); err != nil {
			return err
		}
	}
	return nil
}
