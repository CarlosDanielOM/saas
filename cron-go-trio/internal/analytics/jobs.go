package analytics

import (
	"context"
	"errors"
	"math"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/queue"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func (s *Service) unixSeconds() float64 {
	return math.Floor(float64(s.env.Clock.Now().UnixMilli()) / 1000)
}

// producerFailure is `if (!result.enqueued && !result.dedupeKey) throw`.
func producerFailure(result queue.ProducerResult) error {
	if !result.Enqueued && result.DedupeKey == "" {
		return errors.New(result.Message)
	}
	return nil
}

type summaryInput struct {
	channelID, sessionID, streamID, reason, requestedBy string
	propagate                                           bool
}

// enqueuePostStreamSummary is enqueuePostStreamSummaryJob: a duplicate is
// success, other failures are logged unless the caller needs them.
func (s *Service) enqueuePostStreamSummary(ctx context.Context, in summaryInput) error {
	err := func() error {
		result, err := s.deps.Summary(ctx, queue.SummaryInput{ChannelID: in.channelID, SessionID: in.sessionID, StreamID: in.streamID,
			Reason: in.reason, Source: "stream_offline", RequestedBy: in.requestedBy, NotBeforeUnix: s.unixSeconds() + 120})
		if err != nil {
			return err
		}
		return producerFailure(result)
	}()
	if err == nil || in.propagate {
		return err
	}
	s.logError("enqueuePostStreamSummaryJob", core.Fields{"reason": in.reason, "caller": in.requestedBy})
	return nil
}

type clipInput struct {
	channelID, channel, sessionID, streamID string
	durationMinutes                         float64
	propagate                               bool
}

// enqueueAutomaticClip queues a Pro channel's automatic clip analysis.
func (s *Service) enqueueAutomaticClip(ctx context.Context, in clipInput) error {
	err := func() error {
		db, err := s.env.Mongo.Database(ctx, "stream-analytics")
		if err != nil {
			return err
		}
		var config struct {
			AutoAnalyzeEnabled bool `bson:"autoAnalyzeEnabled"`
		}
		var user struct {
			PlanTier string `bson:"plan_tier"`
		}
		configErr, userErr := make(chan error, 1), make(chan error, 1)
		go func() {
			configErr <- ignoreMissing(db.Collection(activity.CollClipConfig).FindOne(ctx, bson.D{{Key: "channelID", Value: in.channelID}}).Decode(&config))
		}()
		go func() {
			userErr <- ignoreMissing(db.Collection(activity.CollUsers).FindOne(ctx, bson.D{{Key: "accounts.id", Value: in.channelID}, {Key: "accounts.type", Value: "twitch"}},
				options.FindOne().SetProjection(bson.D{{Key: "plan_tier", Value: 1}})).Decode(&user))
		}()
		if err := errors.Join(<-configErr, <-userErr); err != nil {
			return err
		}
		if !config.AutoAnalyzeEnabled || user.PlanTier != "pro" {
			return nil
		}
		minutes := in.durationMinutes
		if minutes == 0 || math.IsNaN(minutes) {
			minutes = 60
		}
		result, err := s.deps.Clip(ctx, queue.ClipInput{ChannelID: in.channelID, Channel: in.channel, SessionID: in.sessionID,
			StreamID: in.streamID, VodURL: "twitch-latest:" + in.channelID, Source: "stream_offline",
			RequestedBy: "recordStreamOfflineEvent", VodDurationMinutes: minutes, NotBeforeUnix: s.unixSeconds() + 300})
		if err != nil {
			return err
		}
		if err := producerFailure(result); err != nil {
			return err
		}
		s.env.Log.Info(result.Message, core.Fields{"function": "enqueueAutomaticClipRecommendationJob", "enqueued": result.Enqueued})
		return nil
	}()
	if err == nil || in.propagate {
		return err
	}
	s.logError("enqueueAutomaticClipRecommendationJob", nil)
	return nil
}

func ignoreMissing(err error) error {
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil
	}
	return err
}
