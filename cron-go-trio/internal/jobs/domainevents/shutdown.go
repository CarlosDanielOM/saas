package domainevents

import (
	"context"

	"dimacron/internal/announcements"
	"dimacron/internal/core"
	"dimacron/internal/growth"
)

// Capture the process-local producer before any deliveries. Analytics binds
// this same instance via growth.New(env) on every call. Both announcement
// handlers acquire their commands client lazily, keyed by the same Env.
func consumerCloser(env *core.Env, id string) func(context.Context) error {
	switch id {
	case "stream-analytics-v1":
		return growth.New(env).Close
	case "chat-announcements-v1", "account-health-notifications-v1":
		return func(ctx context.Context) error { return announcements.Close(ctx, env) }
	default:
		return nil
	}
}

func closeConsumer(stop context.Context, env *core.Env, c config, closeFn func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(stop), min(core.CloseTimeout, c.grace))
	defer cancel()
	if err := closeFn(ctx); err != nil {
		env.Log.Warn("Domain event consumer close failed", core.Fields{"consumer": c.consumer, "function": "closeConsumer"})
	}
}
