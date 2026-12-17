package commandai

import (
	"context"
	"time"
)

// aiInlineFallbackTimeout bounds the rare inline fallback used when the shared
// environment lifecycle is already full or closed. It only limits how long a
// reply could block under saturation; the durable queue write is attempted
// once with a detached context instead of being dropped.
const aiInlineFallbackTimeout = 15 * time.Second

// dispatchAIWork runs best-effort AI side effects (billing queue writes and
// growth milestones) off the command response path when bound to a platform
// Env. The detached environment lifecycle context survives request
// cancellation so a paid provider call still reaches the durable queue, and
// Env.Close drains pending work before integration clients close. Standalone
// Deps without an Env run synchronously with a detached context so tests stay
// deterministic.
func dispatchAIWork(deps *Deps, parent context.Context, run func(context.Context)) {
	if run == nil {
		return
	}
	if deps != nil && deps.env != nil {
		if deps.env.RunAIDetached(parent, run) {
			return
		}
		// Closed or saturated lifecycle: attempt the effect once inline rather
		// than dropping it; bounded so shutdown saturation cannot hang forever.
		ctx, cancel := context.WithTimeout(detachAIContext(parent), aiInlineFallbackTimeout)
		defer cancel()
		run(ctx)
		return
	}
	run(detachAIContext(parent))
}

func detachAIContext(parent context.Context) context.Context {
	if parent == nil {
		return context.Background()
	}
	return context.WithoutCancel(parent)
}
