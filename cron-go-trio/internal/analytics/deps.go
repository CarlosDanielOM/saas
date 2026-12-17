package analytics

import (
	"context"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/growth"
	"dimacron/internal/queue"
	"dimacron/internal/twitch"
	"dimacron/internal/widgetfeed"
)

// sharedTwitch adapts the shared Twitch client. The shared methods log their
// own failures (TwitchStreamers.*), so callers must not log them again.
type sharedTwitch struct {
	activity.Helix
	client *twitch.Client
}

func (t sharedTwitch) LoadAccounts(ctx context.Context) error {
	_, err := t.client.SyncAccountsFromDB(ctx)
	return err
}

func (t sharedTwitch) Streamers(ctx context.Context) ([]string, error) {
	return t.client.StreamerIDs(ctx)
}

// defaultDeps is the only place the shared feature packages are named.
func defaultDeps(env *core.Env) Deps {
	q := queue.FromEnv(env, "StreamAnalytics")
	client := twitch.New(env).WithCaller("stream-analytics")
	return Deps{
		Twitch:  sharedTwitch{Helix: activity.AppHelix(client), client: client},
		Growth:  growth.New(env),
		Summary: q.EnqueueStreamMemorySummary,
		Clip:    q.EnqueueClipRecommendation,
		Publish: widgetfeed.Redis(env.Redis, "PubSubManager"),
	}
}
