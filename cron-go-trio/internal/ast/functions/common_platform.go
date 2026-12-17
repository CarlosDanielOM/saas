package functions

import (
	"math/rand/v2"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/twitch"
)

// livePlatform resolves injected services on each call, including the
// clock and Twitch client fallbacks used by the live AST backends.
type livePlatform struct {
	deps Deps
}

func (b *livePlatform) Now() time.Time {
	if b.deps.Env != nil && b.deps.Env.Clock != nil {
		return b.deps.Env.Clock.Now()
	}
	return time.Now()
}

func (b *livePlatform) RandIntN(n int) int {
	if n <= 0 {
		return 0
	}
	if b.deps.Rand != nil {
		return b.deps.Rand(n)
	}
	return rand.IntN(n)
}

func (b *livePlatform) LogError(message string, fields core.Fields) {
	if b.deps.Env != nil && b.deps.Env.Log != nil {
		b.deps.Env.Log.Error(message, fields)
	}
}

func (b *livePlatform) twitchClient() *twitch.Client {
	if b.deps.Twitch != nil {
		return b.deps.Twitch
	}
	if b.deps.Env != nil {
		return twitch.New(b.deps.Env)
	}
	return nil
}
