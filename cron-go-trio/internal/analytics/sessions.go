package analytics

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	offlineCheckThreshold = 2
	// Snapshot polling and EventSub can observe one shutdown a few seconds apart.
	snapshotOfflineMatchWindow = time.Minute
	maxSessionCreateRetries    = 2
)

type sessionDoc struct {
	ID                       bson.ObjectID `bson:"_id"`
	ChannelID                string        `bson:"channelID"`
	Channel                  string        `bson:"channel"`
	StreamID                 string        `bson:"stream_id"`
	StartedAt                time.Time     `bson:"started_at"`
	EndedAt                  *time.Time    `bson:"ended_at"`
	Status                   string        `bson:"status"`
	ClosureSource            *string       `bson:"closure_source"`
	ConsecutiveOfflineChecks float64       `bson:"consecutive_offline_checks"`
	OfflineSummaryEnqueuedAt *time.Time    `bson:"offline_summary_enqueued_at"`
	OfflineClipsCompletedAt  *time.Time    `bson:"offline_clips_completed_at"`
	SampleCount              float64       `bson:"sample_count"`
	SampleTotalViewers       float64       `bson:"sample_total_viewers"`
	PeakViewers              float64       `bson:"peak_viewers"`
	Messages                 float64       `bson:"messages"`
	Commands                 float64       `bson:"commands"`
}

// The receipt list is select:false in Mongoose; never load it.
var withoutReceipts = bson.D{{Key: "applied_domain_event_keys", Value: 0}}

func (d *sessionDoc) endedAt() any {
	if d.EndedAt == nil {
		return nil
	}
	return *d.EndedAt
}

func (d *sessionDoc) closure() any {
	if d.ClosureSource == nil || *d.ClosureSource == "" {
		return nil
	}
	return *d.ClosureSource
}

func (s *Service) sessions(ctx context.Context) (*mongo.Collection, *mongo.Collection, error) {
	db, err := s.env.Mongo.Database(ctx, "stream-analytics")
	if err != nil {
		return nil, nil, err
	}
	return db.Collection(activity.CollSessions), activity.JournaledCollection(db, activity.CollSessions), nil
}

// updated adds the Mongoose updated_at timestamp to a $set document.
func (s *Service) updated(set bson.D) bson.D {
	return append(set, bson.E{Key: "updated_at", Value: s.now()})
}

func findSession(ctx context.Context, c *mongo.Collection, filter any, opts *options.FindOneOptionsBuilder) (*sessionDoc, error) {
	var doc sessionDoc
	err := c.FindOne(ctx, filter, opts).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

func hasReceipt(ctx context.Context, c *mongo.Collection, filter bson.D) (bool, error) {
	return activity.Exists(ctx, c, filter, 0)
}

// retry is executeWithRetry: retries+1 attempts, 100 ms × attempt apart.
func retry[T any](ctx context.Context, s *Service, label, operation string, retries int, run func() (T, error)) (T, error) {
	var last error
	var zero T
	for attempt := 1; attempt <= retries+1; attempt++ {
		v, err := run()
		if err == nil {
			return v, nil
		}
		last = err
		s.env.Log.Error(label+": "+operation+" failed", core.Fields{"operation": operation, "attempt": attempt, "attempts": retries + 1})
		if attempt <= retries {
			if err := s.env.Clock.Sleep(ctx, time.Duration(100*attempt)*time.Millisecond); err != nil {
				return zero, err
			}
		}
	}
	return zero, last
}

// OnlineInput is recordStreamOnlineEvent's input. A zero StartedAt means now.
type OnlineInput struct {
	ChannelID, Channel, StreamID, EventKey string
	StartedAt                              time.Time
	// ReopenClosed nil keeps the source's undefined (reopen a snapshot closure).
	ReopenClosed *bool
}

// RecordStreamOnline applies a stream start. It is true only when this call
// applied it and left that stream's session live.
func (s *Service) RecordStreamOnline(ctx context.Context, in OnlineInput) (bool, error) {
	if in.ChannelID == "" {
		s.env.Log.Warn("recordStreamOnlineEvent: channelID is empty, returning early", nil)
		return false, nil
	}
	startedAt := in.StartedAt
	if startedAt.IsZero() {
		startedAt = s.now()
	}
	startedAt = activity.Millis(startedAt)
	streamID := in.StreamID
	if streamID == "" {
		streamID = "stream-" + in.ChannelID + "-" + strconv.FormatInt(startedAt.UnixMilli(), 10)
	}
	s.env.Log.Info("recordStreamOnlineEvent: Starting", nil)
	live, err := s.recordOnline(ctx, in, startedAt, streamID)
	if err != nil {
		s.env.Log.Error("recordStreamOnlineEvent: All retries exhausted, session creation failed", core.Fields{"function": "recordStreamOnlineEvent"})
	}
	return live, err
}

func (s *Service) recordOnline(ctx context.Context, in OnlineInput, startedAt time.Time, streamID string) (bool, error) {
	plain, journaled, err := s.sessions(ctx)
	if err != nil {
		return false, err
	}
	channelID := in.ChannelID
	if in.EventKey != "" {
		applied, err := hasReceipt(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "applied_domain_event_keys", Value: in.EventKey}})
		if err != nil || applied {
			return false, err
		}
	}
	existingStream, err := findSession(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "stream_id", Value: streamID}},
		options.FindOne().SetProjection(bson.D{{Key: "status", Value: 1}, {Key: "ended_at", Value: 1}, {Key: "started_at", Value: 1}, {Key: "closure_source", Value: 1},
			{Key: "consecutive_offline_checks", Value: 1}, {Key: "offline_summary_enqueued_at", Value: 1}, {Key: "offline_clips_completed_at", Value: 1}}))
	if err != nil {
		return false, err
	}
	existingLive, err := retry(ctx, s, "recordStreamOnlineEvent", "findExistingLiveSession", maxSessionCreateRetries, func() (*sessionDoc, error) {
		return findSession(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}},
			options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetProjection(withoutReceipts))
	})
	if err != nil {
		return false, err
	}
	// Superseding sessions remain authoritative even after they have gone offline.
	since := startedAt
	if existingStream != nil {
		since = existingStream.StartedAt
	}
	newerSession, err := findSession(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "stream_id", Value: bson.D{{Key: "$ne", Value: streamID}}},
		{Key: "started_at", Value: bson.D{{Key: "$gte", Value: since}}}},
		options.FindOne().SetSort(bson.D{{Key: "started_at", Value: 1}}).SetProjection(bson.D{{Key: "started_at", Value: 1}}))
	if err != nil {
		return false, err
	}
	now := s.now()
	if existingStream != nil && existingStream.Status != "live" {
		// Only a previously unapplied durable online can repair a provisional snapshot end.
		recoverSnapshot := in.EventKey != "" && in.StreamID != "" && existingStream.Status == "orphaned" &&
			(existingStream.closure() == nil || existingStream.closure() == "snapshot") &&
			existingStream.ConsecutiveOfflineChecks >= offlineCheckThreshold &&
			existingStream.OfflineSummaryEnqueuedAt == nil && existingStream.OfflineClipsCompletedAt == nil &&
			existingLive == nil && newerSession == nil
		if recoverSnapshot || (in.ReopenClosed != nil && !*in.ReopenClosed) || existingStream.Status == "offline" {
			if in.EventKey != "" {
				filter := bson.D{{Key: "_id", Value: existingStream.ID}, {Key: "status", Value: existingStream.Status}, {Key: "ended_at", Value: existingStream.endedAt()}}
				var set bson.D
				if recoverSnapshot {
					filter = append(filter, bson.E{Key: "consecutive_offline_checks", Value: bson.D{{Key: "$gte", Value: int32(offlineCheckThreshold)}}},
						bson.E{Key: "closure_source", Value: existingStream.closure()}, bson.E{Key: "offline_summary_enqueued_at", Value: nil},
						bson.E{Key: "offline_clips_completed_at", Value: nil})
					set = bson.D{{Key: "channel", Value: in.Channel}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil},
						{Key: "last_seen_live_at", Value: now}, {Key: "consecutive_offline_checks", Value: int32(0)}}
				}
				filter = append(filter, bson.E{Key: "applied_domain_event_keys", Value: bson.D{{Key: "$ne", Value: in.EventKey}}})
				update := bson.D{{Key: "$set", Value: s.updated(set)}}
				if recoverSnapshot {
					update = append(update, bson.E{Key: "$unset", Value: bson.D{{Key: "closure_source", Value: 1}}})
				}
				update = append(update, bson.E{Key: "$addToSet", Value: bson.D{{Key: "applied_domain_event_keys", Value: in.EventKey}}})
				result, err := journaled.UpdateOne(ctx, filter, update)
				if err != nil {
					return false, err
				}
				if result.MatchedCount == 0 {
					return false, fmt.Errorf("Session changed while applying stream.online for %s", channelID)
				}
			}
			return false, nil
		}
	}
	if existingLive != nil && existingLive.StreamID == streamID {
		s.env.Log.Info("recordStreamOnlineEvent: Updating existing live session", nil)
		update := bson.D{{Key: "$set", Value: s.updated(bson.D{{Key: "channel", Value: in.Channel}, {Key: "last_seen_live_at", Value: now},
			{Key: "consecutive_offline_checks", Value: int32(0)}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}})}}
		if in.EventKey != "" {
			update = append(update, bson.E{Key: "$addToSet", Value: bson.D{{Key: "applied_domain_event_keys", Value: in.EventKey}}})
		}
		result, err := retry(ctx, s, "recordStreamOnlineEvent", "updateExistingSession", maxSessionCreateRetries, func() (*mongo.UpdateResult, error) {
			return journaled.UpdateOne(ctx, bson.D{{Key: "_id", Value: existingLive.ID}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}}, update)
		})
		if err != nil {
			return false, err
		}
		if result.MatchedCount == 0 {
			return false, fmt.Errorf("Live session changed while applying stream.online for %s", channelID)
		}
		s.env.Log.Info("recordStreamOnlineEvent: Session updated successfully", nil)
		return true, nil
	}
	if newerSession != nil {
		endedAt := newerSession.StartedAt
		insert := bson.D{{Key: "channelID", Value: channelID}, {Key: "stream_id", Value: streamID}, {Key: "started_at", Value: startedAt},
			{Key: "ended_at", Value: endedAt}, {Key: "status", Value: "orphaned"}, {Key: "closure_source", Value: "superseded"},
			{Key: "channel", Value: in.Channel}}
		insert = append(insert, zeroCounters(durationMinutes(startedAt, endedAt))...)
		insert = append(insert, sessionInsertDefaults(in.EventKey == "", true)...)
		update := bson.D{{Key: "$setOnInsert", Value: append(insert, bson.E{Key: "created_at", Value: now})},
			{Key: "$set", Value: bson.D{{Key: "updated_at", Value: now}}}}
		if in.EventKey != "" {
			update = append(update, bson.E{Key: "$addToSet", Value: bson.D{{Key: "applied_domain_event_keys", Value: in.EventKey}}})
		}
		result, err := journaled.UpdateOne(ctx, bson.D{{Key: "channelID", Value: channelID}, {Key: "stream_id", Value: streamID}}, update,
			options.UpdateOne().SetUpsert(true))
		if err != nil {
			return false, err
		}
		if result.MatchedCount == 0 && result.UpsertedCount == 0 {
			return false, fmt.Errorf("Historical session changed while applying stream.online for %s", channelID)
		}
		return false, nil
	}
	if existingLive != nil && existingLive.StreamID != streamID {
		s.env.Log.Info("recordStreamOnlineEvent: New stream detected, orphaning old session", nil)
		result, err := retry(ctx, s, "recordStreamOnlineEvent", "orphanOldSession", maxSessionCreateRetries, func() (*mongo.UpdateResult, error) {
			return plain.UpdateOne(ctx, bson.D{{Key: "_id", Value: existingLive.ID}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}},
				bson.D{{Key: "$set", Value: s.updated(bson.D{{Key: "ended_at", Value: startedAt}, {Key: "status", Value: "orphaned"},
					{Key: "closure_source", Value: "superseded"}, {Key: "duration_minutes", Value: activity.Num(durationMinutes(existingLive.StartedAt, startedAt))}})}})
		})
		if err != nil {
			return false, err
		}
		if result.ModifiedCount == 0 {
			return false, fmt.Errorf("Live session changed while applying stream.online for %s", channelID)
		}
		// This call closed the older live session: growth hears of each closure once.
		s.deps.Growth.RecordStreamEnded(channelID, existingLive.StreamID, existingLive.StartedAt, startedAt)
		_ = s.enqueuePostStreamSummary(ctx, summaryInput{channelID: channelID, sessionID: existingLive.ID.Hex(), streamID: existingLive.StreamID,
			reason: "superseded_live_session", requestedBy: "recordStreamOnlineEvent"})
	}
	s.env.Log.Info("recordStreamOnlineEvent: Creating new session", nil)
	insert := bson.D{{Key: "channelID", Value: channelID}, {Key: "stream_id", Value: streamID}, {Key: "started_at", Value: startedAt}}
	insert = append(insert, zeroCounters(0)...)
	insert = append(insert, sessionInsertDefaults(in.EventKey == "", false)...)
	update := bson.D{
		{Key: "$setOnInsert", Value: append(insert, bson.E{Key: "created_at", Value: now})},
		{Key: "$set", Value: s.updated(bson.D{{Key: "channel", Value: in.Channel}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil},
			{Key: "last_seen_live_at", Value: now}, {Key: "consecutive_offline_checks", Value: int32(0)}})},
		{Key: "$unset", Value: bson.D{{Key: "closure_source", Value: 1}}},
	}
	if in.EventKey != "" {
		update = append(update, bson.E{Key: "$addToSet", Value: bson.D{{Key: "applied_domain_event_keys", Value: in.EventKey}}})
	}
	status, ended := any("live"), any(nil)
	if existingStream != nil {
		if existingStream.Status != "" {
			status = existingStream.Status
		}
		ended = existingStream.endedAt()
	}
	created, err := retry(ctx, s, "recordStreamOnlineEvent", "createSession", maxSessionCreateRetries, func() (*sessionDoc, error) {
		return findAndModify(ctx, journaled, bson.D{{Key: "channelID", Value: channelID}, {Key: "stream_id", Value: streamID},
			{Key: "status", Value: status}, {Key: "ended_at", Value: ended}}, update, true, nil)
	})
	if err != nil {
		return false, err
	}
	if created == nil {
		return false, fmt.Errorf("Session changed while creating stream.online for %s", channelID)
	}
	s.env.Log.Info("recordStreamOnlineEvent: Session created successfully", nil)
	return true, nil
}

func findAndModify(ctx context.Context, c *mongo.Collection, filter, update bson.D, upsert bool, sort bson.D) (*sessionDoc, error) {
	var doc sessionDoc
	opts := options.FindOneAndUpdate().SetUpsert(upsert).SetReturnDocument(options.After).SetProjection(withoutReceipts)
	if sort != nil {
		opts.SetSort(sort)
	}
	err := c.FindOneAndUpdate(ctx, filter, update, opts).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

// zeroCounters is the source's explicit counter initialization.
func zeroCounters(duration float64) bson.D {
	return bson.D{{Key: "peak_viewers", Value: int32(0)}, {Key: "average_viewers", Value: int32(0)}, {Key: "sample_count", Value: int32(0)},
		{Key: "sample_total_viewers", Value: int32(0)}, {Key: "duration_minutes", Value: activity.Num(duration)},
		{Key: "follows", Value: int32(0)}, {Key: "subs", Value: int32(0)}, {Key: "bits", Value: int32(0)}, {Key: "donations", Value: int32(0)},
		{Key: "messages", Value: int32(0)}, {Key: "commands", Value: int32(0)}}
}

// sessionInsertDefaults are the schema defaults Mongoose adds on upsert for
// paths neither the filter nor the update names.
func sessionInsertDefaults(noReceipt, historical bool) bson.D {
	out := bson.D{}
	if noReceipt {
		out = append(out, bson.E{Key: "applied_domain_event_keys", Value: bson.A{}})
	}
	out = append(out, bson.E{Key: "offline_summary_enqueued_at", Value: nil}, bson.E{Key: "offline_clips_completed_at", Value: nil})
	if historical {
		out = append(out, bson.E{Key: "last_seen_live_at", Value: nil}, bson.E{Key: "consecutive_offline_checks", Value: int32(0)})
	}
	return out
}

// OfflineInput is recordStreamOfflineEvent's input. A zero EndedAt means now.
type OfflineInput struct {
	ChannelID, EventKey string
	EndedAt             time.Time
}

// RecordStreamOffline closes the session an offline notification belongs to
// and runs its post-stream jobs with durable receipts when event keyed.
func (s *Service) RecordStreamOffline(ctx context.Context, in OfflineInput) error {
	if in.ChannelID == "" {
		s.env.Log.Warn("recordStreamOfflineEvent: channelID is empty, returning early", nil)
		return nil
	}
	endedAt := in.EndedAt
	if endedAt.IsZero() {
		endedAt = s.now()
	}
	endedAt = activity.Millis(endedAt)
	s.env.Log.Info("recordStreamOfflineEvent: Starting", nil)
	err := s.recordOffline(ctx, in, endedAt)
	if err != nil && !isMissing(err) {
		s.env.Log.Error("recordStreamOfflineEvent: All retries exhausted", core.Fields{"function": "recordStreamOfflineEvent"})
	}
	return err
}

func isMissing(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "Missing prerequisite: ")
}

func (s *Service) recordOffline(ctx context.Context, in OfflineInput, endedAt time.Time) error {
	plain, journaled, err := s.sessions(ctx)
	if err != nil {
		return err
	}
	channelID := in.ChannelID
	missing := domain.Missing("stream-session:" + channelID + ":" + activity.ISO(endedAt))
	// A mutation receipt is not completion of the downstream jobs. Locate it before
	// the time window so a later lifecycle correction cannot hide replay work.
	var applied *sessionDoc
	if in.EventKey != "" {
		if applied, err = findSession(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "applied_domain_event_keys", Value: in.EventKey}},
			options.FindOne().SetProjection(withoutReceipts)); err != nil {
			return err
		}
	}
	retries := maxSessionCreateRetries
	if in.EventKey != "" {
		retries = 0
	}
	active := applied
	if active == nil {
		window := bson.D{{Key: "$gte", Value: endedAt.Add(-snapshotOfflineMatchWindow)}, {Key: "$lte", Value: endedAt.Add(snapshotOfflineMatchWindow)}}
		active, err = retry(ctx, s, "recordStreamOfflineEvent", "findActiveSession", retries, func() (*sessionDoc, error) {
			return findSession(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "started_at", Value: bson.D{{Key: "$lte", Value: endedAt}}},
				{Key: "$or", Value: bson.A{
					bson.D{{Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}},
					bson.D{{Key: "status", Value: "orphaned"}, {Key: "closure_source", Value: "snapshot"}, {Key: "ended_at", Value: window}},
				}}}, options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetProjection(withoutReceipts))
		})
		if err != nil {
			return err
		}
	}
	if active == nil {
		if in.EventKey != "" {
			return missing
		}
		return nil
	}
	if applied == nil {
		// A later session at or before the event makes an identity-free offline
		// notification ambiguous, whatever that later session's status.
		newer, err := findSession(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "_id", Value: bson.D{{Key: "$ne", Value: active.ID}}},
			{Key: "started_at", Value: bson.D{{Key: "$gte", Value: active.StartedAt}, {Key: "$lte", Value: endedAt}}}},
			options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return err
		}
		otherClosed, err := findSession(ctx, plain, bson.D{{Key: "channelID", Value: channelID}, {Key: "_id", Value: bson.D{{Key: "$ne", Value: active.ID}}},
			{Key: "status", Value: bson.D{{Key: "$ne", Value: "live"}}}, {Key: "started_at", Value: bson.D{{Key: "$lte", Value: endedAt}}},
			{Key: "ended_at", Value: bson.D{{Key: "$gte", Value: endedAt.Add(-snapshotOfflineMatchWindow)}}}},
			options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return err
		}
		if newer != nil || otherClosed != nil {
			return domain.Missing("ambiguous-stream-session:" + channelID)
		}
	}
	s.env.Log.Info("recordStreamOfflineEvent: Marking session as offline", nil)
	if applied == nil {
		filter := bson.D{{Key: "_id", Value: active.ID}, {Key: "status", Value: active.Status}, {Key: "ended_at", Value: active.endedAt()},
			{Key: "closure_source", Value: active.closure()}}
		update := bson.D{{Key: "$set", Value: s.updated(bson.D{{Key: "ended_at", Value: endedAt}, {Key: "status", Value: "offline"},
			{Key: "closure_source", Value: "eventsub"}, {Key: "duration_minutes", Value: activity.Num(durationMinutes(active.StartedAt, endedAt))},
			{Key: "consecutive_offline_checks", Value: int32(0)}})}}
		if in.EventKey != "" {
			filter = append(filter, bson.E{Key: "applied_domain_event_keys", Value: bson.D{{Key: "$ne", Value: in.EventKey}}})
			update = append(update, bson.E{Key: "$addToSet", Value: bson.D{{Key: "applied_domain_event_keys", Value: in.EventKey}}})
		}
		result, err := retry(ctx, s, "recordStreamOfflineEvent", "markSessionOffline", retries, func() (*mongo.UpdateResult, error) {
			return journaled.UpdateOne(ctx, filter, update)
		})
		if err != nil {
			return err
		}
		if result.ModifiedCount == 0 {
			if in.EventKey == "" {
				return missing
			}
			ok, err := hasReceipt(ctx, plain, bson.D{{Key: "_id", Value: active.ID}, {Key: "applied_domain_event_keys", Value: in.EventKey}})
			if err != nil {
				return err
			}
			if !ok {
				return missing
			}
		}
		// Only a live session this call closed; a snapshot-closed one was reported when it closed, replays never.
		if result.ModifiedCount > 0 && active.Status == "live" {
			s.deps.Growth.RecordStreamEnded(channelID, active.StreamID, active.StartedAt, endedAt)
		}
	}
	s.env.Log.Info("recordStreamOfflineEvent: Session marked offline, enqueuing summary job", nil)
	propagate := in.EventKey != ""
	for _, step := range []string{"offline_summary_enqueued_at", "offline_clips_completed_at"} {
		if in.EventKey != "" && ((step == "offline_summary_enqueued_at" && active.OfflineSummaryEnqueuedAt != nil) ||
			(step == "offline_clips_completed_at" && active.OfflineClipsCompletedAt != nil)) {
			continue
		}
		var err error
		if step == "offline_summary_enqueued_at" {
			err = s.enqueuePostStreamSummary(ctx, summaryInput{channelID: channelID, sessionID: active.ID.Hex(), streamID: active.StreamID,
				reason: "stream_offline", requestedBy: "recordStreamOfflineEvent", propagate: propagate})
		} else {
			err = s.enqueueAutomaticClip(ctx, clipInput{channelID: channelID, channel: active.Channel, sessionID: active.ID.Hex(), streamID: active.StreamID,
				durationMinutes: durationMinutes(active.StartedAt, endedAt), propagate: propagate})
		}
		if err != nil {
			return err
		}
		if in.EventKey != "" {
			receipt, err := journaled.UpdateOne(ctx, bson.D{{Key: "_id", Value: active.ID}, {Key: "applied_domain_event_keys", Value: in.EventKey}},
				bson.D{{Key: "$set", Value: s.updated(bson.D{{Key: step, Value: s.now()}})}})
			if err != nil {
				return err
			}
			if receipt.MatchedCount == 0 {
				return fmt.Errorf("Offline job receipt lost its session: %s", step)
			}
		}
	}
	s.env.Log.Info("recordStreamOfflineEvent: Post-stream jobs enqueued successfully", nil)
	return nil
}
