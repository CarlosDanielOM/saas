package functions

import "dimacron/internal/ast"

// Groups returns the registration order from functions/index.ts.
// Registration has no side effects outside the supplied registry.
func Groups(d Deps) []ast.Group {
	group := func(name string, fn func(*ast.Registry, Deps) error) ast.Group {
		return ast.Group{Name: name, Register: func(r *ast.Registry) error { return fn(r, d) }}
	}
	return []ast.Group{
		group("overlay", registerOverlay),
		group("availability", registerAvailability),
		group("roulette", registerRoulette),
		group("user", registerUser),
		group("random", registerRandom),
		group("moderation", registerModeration),
		group("twitch", registerTwitch),
		group("count", registerCount),
		group("channel", registerChannel),
		group("interaction", registerInteraction),
		group("clip", registerClip),
		group("followage", registerFollowage),
		group("eventsub", registerEventsub),
		group("tts", registerTts),
		group("pet", registerPet),
		group("widget", registerWidget),
		group("goals", registerGoals),
		group("trigger", registerTrigger),
		group("delay", registerDelay),
		group("chat", registerChat),
		group("defense", registerDefense),
		group("pin", registerPin),
		group("string", registerString),
	}
}
