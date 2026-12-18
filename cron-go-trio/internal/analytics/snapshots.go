package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	liveBoardKey          = "site:analytics:live:channels"
	snapshotRetention     = 90 * 24 * time.Hour
	retentionCleanupEvery = 6 * time.Hour
	helixRequestLimit     = 30 * time.Second
	snapshotLogWorker     = "stream_analytics"
)

// LiveStream is one Helix /streams row.
type LiveStream struct {
	ID, UserID, UserLogin, UserName, Title, GameName, StartedAt string
	ViewerCount                                                 any
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// liveBoardMaxAge is CACHED_LIVE_BOARD_MAX_AGE_MS.
func (s *Service) liveBoardMaxAge() float64 {
	return activity.JSMax(30000, activity.EnvNumber(s.env.Vars.Get("STREAM_ANALYTICS_CACHED_LIVE_BOARD_MAX_AGE_MS"), 60000))
}

type boardChannel struct {
	ChannelID, Channel, StreamID, StartedAt, FetchedAt string
}

// readLiveBoard is getLiveChannelsBoard({ requireFresh: true, maxAgeMs }).
func (s *Service) readLiveBoard(ctx context.Context, maxAge float64) ([]boardChannel, error) {
	client, err := s.env.Redis.Client(ctx, "SiteAnalytics")
	if err != nil {
		return nil, err
	}
	raw, err := client.Get(ctx, liveBoardKey).Result()
	if errors.Is(err, redis.Nil) || raw == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var parsed []any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return nil, nil
	}
	// Number(options.maxAgeMs || LIVE_CHANNELS_STALE_AFTER_MS), at least 1 ms.
	if maxAge == 0 || math.IsNaN(maxAge) {
		maxAge = activity.JSMax(30000, activity.EnvNumber(s.env.Vars.Get("SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS"), 60000))
	}
	limit := activity.JSMax(1, maxAge)
	out := []boardChannel{}
	for _, entry := range parsed {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		id, ok := m["channelID"]
		if !ok {
			continue
		}
		row := boardChannel{ChannelID: activity.JSString(id), Channel: activity.Or(m["channel"], activity.JSString(id)),
			StreamID: activity.Or(m["streamId"], ""), StartedAt: activity.Or(m["startedAt"], ""), FetchedAt: activity.Or(m["fetchedAt"], "")}
		fetched, ok := activity.ParseDate(row.FetchedAt)
		if !ok || fetched.UnixMilli() <= 0 {
			continue
		}
		if !(float64(s.env.Clock.Now().UnixMilli()-fetched.UnixMilli()) <= limit) {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

// reconcileFromBoard recovers live sessions the cached live board knows of.
func (s *Service) reconcileFromBoard(ctx context.Context, reason string) (int, int) {
	maxAge := s.liveBoardMaxAge()
	recovered, total, err := func() (int, int, error) {
		live, err := s.readLiveBoard(ctx, maxAge)
		if err != nil || len(live) == 0 {
			return 0, 0, err
		}
		plain, _, err := s.sessions(ctx)
		if err != nil {
			return 0, 0, err
		}
		ids := bson.A{}
		for _, c := range live {
			ids = append(ids, c.ChannelID)
		}
		cursor, err := plain.Find(ctx, bson.D{{Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}, {Key: "channelID", Value: bson.D{{Key: "$in", Value: ids}}}},
			options.Find().SetProjection(bson.D{{Key: "channelID", Value: 1}, {Key: "stream_id", Value: 1}}))
		if err != nil {
			return 0, 0, err
		}
		var existing []struct {
			ChannelID string `bson:"channelID"`
			StreamID  string `bson:"stream_id"`
		}
		if err := cursor.All(ctx, &existing); err != nil {
			return 0, 0, err
		}
		byChannel := map[string]string{}
		for _, e := range existing {
			byChannel[e.ChannelID] = e.StreamID
		}
		recovered := 0
		for _, c := range live {
			if byChannel[c.ChannelID] == c.StreamID {
				continue
			}
			var started time.Time
			if c.StartedAt != "" {
				started = s.toDate(c.StartedAt)
			}
			if _, err := s.RecordStreamOnline(ctx, OnlineInput{ChannelID: c.ChannelID, Channel: c.Channel, StreamID: c.StreamID, StartedAt: started}); err != nil {
				return 0, 0, err
			}
			recovered++
		}
		return recovered, len(live), nil
	}()
	if err != nil {
		s.env.Log.Error("Failed reconciling live sessions from cached live board", core.Fields{"worker": snapshotLogWorker,
			"function": "reconcileLiveSessionsFromCachedBoard", "reason": reason, "maxAgeMs": maxAge})
		return 0, 0
	}
	if recovered > 0 {
		s.env.Log.Info("Recovered live stream sessions from cached live board", core.Fields{"worker": snapshotLogWorker, "reason": reason,
			"recovered": recovered, "boardLiveCount": total, "maxAgeMs": maxAge})
	}
	return recovered, total
}

// helixQuery keeps URLSearchParams order: type, first, then each user_id.
func helixQuery(batch []string) string {
	var b strings.Builder
	b.WriteString("type=live&first=100")
	for _, id := range batch {
		b.WriteString("&user_id=")
		b.WriteString(url.QueryEscape(id))
	}
	return b.String()
}

// fetchLiveStreams is fetchLiveStreamsByChannelIds. A channel lands in
// checked only when its whole batch answered completely: absence is evidence
// only then.
func (s *Service) fetchLiveStreams(ctx context.Context, channelIDs []string, checked map[string]bool) map[string]LiveStream {
	live := map[string]LiveStream{}
	unique := []string{}
	seen := map[string]bool{}
	for _, id := range channelIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return live
	}
	err := func() error {
		headers, err := s.deps.Twitch.AppHeaders(ctx)
		if err != nil {
			return err
		}
		for start := 0; start < len(unique); start += 100 {
			batch := unique[start:min(len(unique), start+100)]
			inBatch := map[string]bool{}
			for _, id := range batch {
				inBatch[id] = true
			}
			body, status, statusText, err := s.helixGet(ctx, s.deps.Twitch.HelixURL("streams", helixQuery(batch)), headers)
			if err != nil {
				return err
			}
			if status < 200 || status > 299 {
				s.env.Log.Warn("Helix streams request returned non-OK response", core.Fields{"worker": snapshotLogWorker,
					"function": "fetchLiveStreamsByChannelIds", "batchSize": len(batch), "status": statusText, "statusCode": status})
				continue
			}
			var data map[string]any
			if err := json.Unmarshal(body, &data); err != nil {
				var other any
				if json.Unmarshal(body, &other) != nil {
					return err
				}
				continue
			}
			rows, ok := data["data"].([]any)
			if !ok {
				continue
			}
			cursor := ""
			if pagination, ok := data["pagination"].(map[string]any); ok {
				cursor = activity.Or(pagination["cursor"], "")
			}
			complete := cursor == ""
			for _, r := range rows {
				m, _ := r.(map[string]any)
				if m == nil || !activity.Truthy(m["user_id"]) || !inBatch[stringField(m, "user_id")] {
					complete = false
				}
			}
			if complete && checked != nil {
				for _, id := range batch {
					checked[id] = true
				}
			}
			for _, r := range rows {
				m, _ := r.(map[string]any)
				userID := stringField(m, "user_id")
				if m == nil || userID == "" || !inBatch[userID] {
					continue
				}
				live[userID] = LiveStream{ID: stringField(m, "id"), UserID: userID, UserLogin: stringField(m, "user_login"), UserName: stringField(m, "user_name"),
					Title: stringField(m, "title"), GameName: stringField(m, "game_name"), StartedAt: stringField(m, "started_at"), ViewerCount: m["viewer_count"]}
			}
		}
		return nil
	}()
	if err != nil {
		s.env.Log.Error("Failed fetching live streams from Helix", core.Fields{"worker": snapshotLogWorker, "function": "fetchLiveStreamsByChannelIds",
			"channelIDsCount": len(unique)})
	}
	return live
}

func (s *Service) helixGet(ctx context.Context, target string, headers http.Header) ([]byte, int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, helixRequestLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header = http.Header{}
	for _, name := range []string{"Client-Id", "Authorization", "Content-Type"} {
		req.Header.Set(name, headers.Get(name))
	}
	resp, err := s.env.HTTP.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, resp.StatusCode, http.StatusText(resp.StatusCode), nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return body, resp.StatusCode, "", err
}

// CollectLiveViewerSnapshots samples every live session once. Failures are
// logged per session and never fail the tick, like the source.
func (s *Service) CollectLiveViewerSnapshots(ctx context.Context) (int, error) {
	var sampled int
	var failed bool
	if err := s.collect(ctx, &sampled, &failed); err != nil {
		s.env.Log.Error("Failed collecting live viewer snapshots", core.Fields{"worker": snapshotLogWorker, "function": "collectLiveViewerSnapshots"})
		return 0, err
	}
	if failed {
		return 0, core.ErrPassFailed
	}
	return sampled, nil
}

func (s *Service) collect(ctx context.Context, sampled *int, failed *bool) error {
	s.reconcileFromBoard(ctx, "snapshot_tick")
	db, err := s.env.Mongo.Database(ctx, "stream-analytics")
	if err != nil {
		return err
	}
	now := s.now()
	if now.Sub(s.lastRetentionCleanup) >= retentionCleanupEvery {
		if _, err := db.Collection(activity.CollSnapshots).DeleteMany(ctx, bson.D{{Key: "captured_at", Value: bson.D{{Key: "$lt", Value: now.Add(-snapshotRetention)}}}}); err != nil {
			return err
		}
		s.lastRetentionCleanup = now
	}
	sessions := db.Collection(activity.CollSessions)
	cursor, err := sessions.Find(ctx, bson.D{{Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}},
		options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}, {Key: "channelID", Value: 1}, {Key: "stream_id", Value: 1}, {Key: "started_at", Value: 1},
			{Key: "sample_count", Value: 1}, {Key: "sample_total_viewers", Value: 1}, {Key: "peak_viewers", Value: 1}, {Key: "messages", Value: 1}, {Key: "commands", Value: 1}}))
	if err != nil {
		return err
	}
	var active []sessionDoc
	if err := cursor.All(ctx, &active); err != nil {
		return err
	}
	if len(active) == 0 {
		return nil
	}
	ids := make([]string, len(active))
	for i, a := range active {
		ids[i] = a.ChannelID
	}
	checked := map[string]bool{}
	live := s.fetchLiveStreams(ctx, ids, checked)
	for i := range active {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		endItem := core.BeginWorkerItem(s.env, time.Time{})
		err := s.sample(ctx, db, &active[i], live, checked)
		endItem(err)
		*sampled++
		if err != nil {
			*failed = true
			s.env.Log.Error("Failed to sample a live session", core.Fields{"worker": snapshotLogWorker, "function": "collectLiveViewerSnapshots"})
		}
	}
	return nil
}

func (s *Service) sample(ctx context.Context, db *mongo.Database, session *sessionDoc, live map[string]LiveStream, checked map[string]bool) error {
	sessions := db.Collection(activity.CollSessions)
	stream, isLive := live[session.ChannelID]
	if isLive {
		// A new broadcast gets its own session: never move an old start time,
		// counters or growth identity onto a different ID.
		if stream.ID == "" || strings.HasPrefix(stream.ID, "stream-") {
			return nil
		}
		if stream.ID != session.StreamID && !strings.HasPrefix(session.StreamID, "stream-") {
			started, ok := activity.ParseDate(stream.StartedAt)
			if ok && started.After(session.StartedAt) && !started.After(s.now()) {
				channel := stream.UserLogin
				if channel == "" {
					channel = stream.UserName
				}
				applied, err := s.RecordStreamOnline(ctx, OnlineInput{ChannelID: session.ChannelID, Channel: channel, StreamID: stream.ID,
					StartedAt: s.toDate(stream.StartedAt)})
				if err != nil {
					return err
				}
				if applied {
					s.deps.Growth.RecordStreamConfirmed(session.ChannelID, stream.ID, s.now())
				}
			}
			return nil
		}
		captured := s.now()
		viewers := 0.0
		if stream.ViewerCount != nil {
			viewers = jsNumberOf(stream.ViewerCount)
		}
		viewers = activity.JSMax(0, viewers)
		if math.IsNaN(viewers) {
			// Mongoose rejects NaN for the required, min-0 viewers path.
			return errors.New("StreamViewerSnapshot validation failed: viewers")
		}
		if _, err := db.Collection(activity.CollSnapshots).InsertOne(ctx, bson.D{
			{Key: "channelID", Value: session.ChannelID}, {Key: "session_id", Value: session.ID}, {Key: "stream_id", Value: stream.ID},
			{Key: "captured_at", Value: captured}, {Key: "viewers", Value: activity.Num(viewers)}, {Key: "title", Value: stream.Title},
			{Key: "game_name", Value: stream.GameName}, {Key: "messages", Value: activity.Num(math.Max(0, session.Messages))},
			{Key: "commands", Value: activity.Num(math.Max(0, session.Commands))}, {Key: "_id", Value: bson.NewObjectID()},
			{Key: "created_at", Value: captured}, {Key: "updated_at", Value: captured}, {Key: "__v", Value: int32(0)},
		}); err != nil {
			return err
		}
		count := session.SampleCount + 1
		total := session.SampleTotalViewers + viewers
		peak := math.Max(session.PeakViewers, viewers)
		confirmed, err := sessions.UpdateOne(ctx, bson.D{{Key: "_id", Value: session.ID}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil},
			{Key: "stream_id", Value: session.StreamID}}, bson.D{{Key: "$set", Value: s.updated(bson.D{{Key: "stream_id", Value: stream.ID},
			{Key: "sample_count", Value: activity.Num(count)}, {Key: "sample_total_viewers", Value: activity.Num(total)},
			{Key: "average_viewers", Value: activity.Num(activity.JSRound(total / count))}, {Key: "peak_viewers", Value: activity.Num(peak)},
			{Key: "last_seen_live_at", Value: captured}, {Key: "consecutive_offline_checks", Value: int32(0)}})}})
		if err != nil {
			return err
		}
		// Helix says live now and the session is still the live one: a fresh, verified sighting.
		if confirmed.MatchedCount > 0 {
			s.deps.Growth.RecordStreamConfirmed(session.ChannelID, stream.ID, captured)
		}
		return nil
	}
	if !checked[session.ChannelID] {
		return nil
	}
	current := bson.D{{Key: "_id", Value: session.ID}, {Key: "status", Value: "live"}, {Key: "ended_at", Value: nil}, {Key: "stream_id", Value: session.StreamID}}
	updated, err := findAndModify(ctx, sessions, current, bson.D{{Key: "$inc", Value: bson.D{{Key: "consecutive_offline_checks", Value: int32(1)}}},
		{Key: "$set", Value: s.updated(bson.D{})}}, false, nil)
	if err != nil || updated == nil || updated.ConsecutiveOfflineChecks < offlineCheckThreshold {
		return err
	}
	now := s.now()
	closed, err := sessions.UpdateOne(ctx, append(current, bson.E{Key: "consecutive_offline_checks", Value: activity.Num(updated.ConsecutiveOfflineChecks)}),
		bson.D{{Key: "$set", Value: s.updated(bson.D{{Key: "ended_at", Value: now}, {Key: "status", Value: "orphaned"}, {Key: "closure_source", Value: "snapshot"},
			{Key: "duration_minutes", Value: activity.Num(durationMinutes(updated.StartedAt, now))}})}})
	if err != nil || closed.ModifiedCount == 0 {
		return err
	}
	s.deps.Growth.RecordStreamEnded(session.ChannelID, updated.StreamID, updated.StartedAt, now)
	return s.enqueuePostStreamSummary(ctx, summaryInput{channelID: session.ChannelID, sessionID: updated.ID.Hex(), streamID: updated.StreamID,
		reason: "orphaned_session_reconciliation", requestedBy: "collectLiveViewerSnapshots"})
}

// ReconcileLiveSessionsOnStartup recovers sessions for every live streamer
// and samples once. Errors are logged only.
func (s *Service) ReconcileLiveSessionsOnStartup(ctx context.Context) {
	err := func() error {
		s.reconcileFromBoard(ctx, "startup")
		// getTwitchStreamers logs its own failure and yields no streamers.
		streamers, err := s.deps.Twitch.Streamers(ctx)
		if err != nil || len(streamers) == 0 {
			return nil
		}
		live := s.fetchLiveStreams(ctx, streamers, nil)
		if len(live) == 0 {
			return nil
		}
		// Map iteration order is not insertion order; keep the streamer order.
		for _, channelID := range streamers {
			stream, ok := live[channelID]
			if !ok {
				continue
			}
			delete(live, channelID)
			channel := stream.UserLogin
			if channel == "" {
				channel = stream.UserName
			}
			var started time.Time
			if stream.StartedAt != "" {
				started = s.toDate(stream.StartedAt)
			}
			if _, err := s.RecordStreamOnline(ctx, OnlineInput{ChannelID: channelID, Channel: channel, StreamID: stream.ID, StartedAt: started}); err != nil {
				return err
			}
		}
		s.CollectLiveViewerSnapshots(ctx)
		return nil
	}()
	if err != nil {
		s.env.Log.Error("Failed reconciling live sessions on startup", core.Fields{"worker": snapshotLogWorker, "function": "reconcileLiveSessionsOnStartup"})
	}
}
