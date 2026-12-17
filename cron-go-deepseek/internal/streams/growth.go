package streams

import (
	"context"
	"time"

	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"
)

type growthRecorder struct {
	client *growth.Client
}

// NewGrowthRecorder returns the production growth producer adapter. In a
// supervised cron child it uses the lazy CRON_SUPERVISOR + GROWTH_HMAC_KEY
// pseudonym path.
func NewGrowthRecorder(env *platform.Env) GrowthRecorder {
	return &growthRecorder{client: growth.New(env)}
}

func (g *growthRecorder) RecordStreamEnded(ctx context.Context, channelID string, session map[string]any, endedAt time.Time, platformName string) {
	if g == nil || g.client == nil {
		return
	}
	if platformName == "" {
		platformName = "twitch"
	}
	g.client.RecordStreamEnded(ctx, channelID, session, endedAt, platformName)
}

func (g *growthRecorder) RecordStreamObserved(ctx context.Context, channelID string, streamID any, observedAt time.Time, receipt string, platformName string) {
	if g == nil || g.client == nil {
		return
	}
	if platformName == "" {
		platformName = "twitch"
	}
	g.client.RecordStreamObserved(ctx, channelID, streamID, observedAt, receipt, platformName)
}

func (g *growthRecorder) RecordStreamConfirmed(ctx context.Context, channelID string, streamID any, capturedAt time.Time) {
	if g == nil || g.client == nil {
		return
	}
	g.client.RecordStreamConfirmed(ctx, channelID, streamID, capturedAt)
}

func (g *growthRecorder) RecordOnlineObserved(ctx context.Context, channelID string, event OnlineEvent) {
	if g == nil || g.client == nil {
		return
	}
	g.client.RecordOnlineObserved(ctx, channelID, growth.OnlineEnvelope{
		EventKey:                 event.EventKey,
		Source:                   event.Source,
		Type:                     event.Type,
		StreamID:                 event.StreamID,
		JournaledAt:              event.JournaledAt,
		PayloadID:                event.PayloadID,
		MetadataMessageTimestamp: event.MetadataMessageTimestamp,
		StaleRetry:               event.StaleRetry,
	})
}

func (g *growthRecorder) Close(ctx context.Context) error {
	if g == nil || g.client == nil {
		return nil
	}
	return g.client.Close(ctx)
}
