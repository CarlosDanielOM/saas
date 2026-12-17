package streams

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// ReconcileLiveSessionsFromCachedBoard reconciles fresh cached live board
// entries into live sessions and returns (recovered, boardLiveCount).
func (s *Service) ReconcileLiveSessionsFromCachedBoard(ctx context.Context, reason string) (int, int) {
	return s.reconcileLiveSessionsFromCachedBoard(ctx, reason)
}

// ReadCachedLiveBoard and Store filtering implement reconcileLiveSessionsFromCachedBoard.
func (s *Service) reconcileLiveSessionsFromCachedBoard(ctx context.Context, reason string) (int, int) {
	store := s.store()
	if store == nil {
		return 0, 0
	}
	maxAgeMs := s.deps.CachedLiveBoardMaxAgeMs
	logFailure := func(err error) (int, int) {
		s.logError(ctx, platform.LogLevelError, "Failed reconciling live sessions from cached live board", map[string]any{
			"worker":   "stream_analytics",
			"function": "reconcileLiveSessionsFromCachedBoard",
			"reason":   reason,
			"maxAgeMs": maxAgeMs,
			"error":    err.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		return 0, 0
	}
	board, err := store.ReadCachedLiveBoard(ctx)
	if err != nil {
		return logFailure(err)
	}
	nowMs := s.now().UnixMilli()
	maxAge := math.Max(1, maxAgeMs)
	liveChannels := make([]LiveChannel, 0, len(board))
	for _, channel := range board {
		fetchedAt, ok := parseDateString(channel.FetchedAt)
		if !ok {
			continue
		}
		fetchedMs := fetchedAt.UnixMilli()
		if fetchedMs <= 0 {
			continue
		}
		if float64(nowMs-fetchedMs) <= maxAge {
			liveChannels = append(liveChannels, channel)
		}
	}
	if len(liveChannels) == 0 {
		return 0, 0
	}
	channelIDs := make([]string, 0, len(liveChannels))
	seen := make(map[string]bool, len(liveChannels))
	for _, channel := range liveChannels {
		if !seen[channel.ChannelID] {
			seen[channel.ChannelID] = true
			channelIDs = append(channelIDs, channel.ChannelID)
		}
	}
	existing, err := store.FindLiveSessionsForChannels(ctx, channelIDs)
	if err != nil {
		return logFailure(err)
	}
	existingByChannel := make(map[string]string, len(existing))
	for _, session := range existing {
		existingByChannel[session.ChannelID] = session.StreamID
	}
	recovered := 0
	for _, liveChannel := range liveChannels {
		activeStreamID := existingByChannel[liveChannel.ChannelID]
		if activeStreamID == liveChannel.StreamID {
			continue
		}
		var startedAt *time.Time
		if liveChannel.StartedAt != "" {
			value := parseDateOrNowAt(liveChannel.StartedAt, s.now())
			startedAt = &value
		}
		if _, err := s.RecordStreamOnlineEvent(ctx, OnlineInput{
			ChannelID: liveChannel.ChannelID,
			Channel:   liveChannel.Channel,
			StreamID:  liveChannel.StreamID,
			StartedAt: startedAt,
		}); err != nil {
			return logFailure(err)
		}
		recovered++
	}
	if recovered > 0 {
		s.logConsole(ctx, platform.LogLevelInfo, "Recovered live stream sessions from cached live board", map[string]any{
			"worker":         "stream_analytics",
			"reason":         reason,
			"recovered":      recovered,
			"boardLiveCount": len(liveChannels),
			"maxAgeMs":       maxAgeMs,
		})
	}
	return recovered, len(liveChannels)
}

// FetchLiveStreamsByChannelIDs fetches live Twitch streams in batches of 100
// and records only complete successful responses as offline evidence.
func (s *Service) FetchLiveStreamsByChannelIDs(ctx context.Context, channelIDs []string, checked map[string]bool) map[string]LiveStream {
	liveByChannelID := make(map[string]LiveStream)
	uniqueChannelIDs := make([]string, 0, len(channelIDs))
	seen := make(map[string]bool, len(channelIDs))
	for _, id := range channelIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		uniqueChannelIDs = append(uniqueChannelIDs, id)
	}
	if len(uniqueChannelIDs) == 0 {
		return liveByChannelID
	}
	logOuter := func(err error) {
		s.logError(ctx, platform.LogLevelError, "Failed fetching live streams from Helix", map[string]any{
			"worker":          "stream_analytics",
			"function":        "fetchLiveStreamsByChannelIds",
			"channelIDsCount": len(uniqueChannelIDs),
			"error":           err.Error(),
			"timestamp":       isoMillis(s.now()),
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
	}
	if s.deps.Twitch == nil {
		logOuter(errors.New("Twitch client unavailable"))
		return liveByChannelID
	}
	batches := chunkStrings(uniqueChannelIDs, 100)
	for _, batch := range batches {
		query := url.Values{}
		query.Set("type", "live")
		query.Set("first", "100")
		batchSet := make(map[string]bool, len(batch))
		for _, channelID := range batch {
			query.Add("user_id", channelID)
			batchSet[channelID] = true
		}
		response, err := s.deps.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "streams", query, nil)
		if err != nil {
			logOuter(err)
			return liveByChannelID
		}
		if response.Status < 200 || response.Status >= 300 {
			s.logWarn(ctx, "Helix streams request returned non-OK response", map[string]any{
				"worker":     "stream_analytics",
				"function":   "fetchLiveStreamsByChannelIds",
				"batchSize":  len(batch),
				"status":     response.Status,
				"statusText": http.StatusText(response.Status),
			}, "")
			continue
		}
		var payload any
		if err := json.Unmarshal(response.Body, &payload); err != nil {
			logOuter(err)
			return liveByChannelID
		}
		data := doc.Array(payload, "data")
		if data == nil {
			continue
		}
		complete := true
		for _, item := range data {
			itemMap := doc.Map(item)
			if itemMap == nil {
				complete = false
				break
			}
			userID, ok := itemMap["user_id"].(string)
			if !ok || userID == "" || !batchSet[userID] {
				complete = false
				break
			}
		}
		cursorValue := doc.Get(payload, "pagination", "cursor")
		if complete && !jsTruthy(cursorValue) && checked != nil {
			for _, channelID := range batch {
				checked[channelID] = true
			}
		}
		for _, item := range data {
			itemMap := doc.Map(item)
			if itemMap == nil {
				continue
			}
			userID, _ := itemMap["user_id"].(string)
			if userID == "" || !batchSet[userID] {
				continue
			}
			liveByChannelID[userID] = LiveStream{
				ID:          doc.String(itemMap, "id"),
				UserID:      userID,
				UserLogin:   doc.String(itemMap, "user_login"),
				UserName:    doc.String(itemMap, "user_name"),
				Title:       doc.String(itemMap, "title"),
				GameName:    doc.String(itemMap, "game_name"),
				ViewerCount: doc.Float(itemMap, "viewer_count"),
				StartedAt:   doc.String(itemMap, "started_at"),
			}
		}
	}
	return liveByChannelID
}

// LoadTwitchAccountsIntoCache refreshes the shared Twitch account cache from
// Mongo before the worker lock is acquired.
func (s *Service) LoadTwitchAccountsIntoCache(ctx context.Context) error {
	store := s.store()
	if store == nil {
		return errors.New("stream store unavailable")
	}
	return store.LoadTwitchAccountsIntoCache(ctx, s.now())
}

// ReconcileLiveSessionsOnStartup reconciles the cached board and all known
// streamers, then samples active sessions. Errors are logged, never returned.
func (s *Service) ReconcileLiveSessionsOnStartup(ctx context.Context) int {
	events := 0
	recovered, _ := s.reconcileLiveSessionsFromCachedBoard(ctx, "startup")
	events += recovered
	store := s.store()
	if store == nil {
		return events
	}
	streamerIDs, err := store.ListTwitchStreamerIDs(ctx)
	if err != nil {
		s.logAnalyticsError(ctx, "TwitchStreamers.getTwitchStreamers", map[string]any{
			"error": err.Error(),
		})
		return events
	}
	if len(streamerIDs) == 0 {
		return events
	}
	liveByChannelID := s.FetchLiveStreamsByChannelIDs(ctx, streamerIDs, nil)
	if len(liveByChannelID) == 0 {
		return events
	}
	keys := make([]string, 0, len(liveByChannelID))
	for channelID := range liveByChannelID {
		keys = append(keys, channelID)
	}
	sort.Strings(keys)
	for _, channelID := range keys {
		stream := liveByChannelID[channelID]
		var startedAt *time.Time
		if stream.StartedAt != "" {
			value := parseDateOrNowAt(stream.StartedAt, s.now())
			startedAt = &value
		}
		if _, err := s.RecordStreamOnlineEvent(ctx, OnlineInput{
			ChannelID: channelID,
			Channel:   firstNonEmpty(stream.UserLogin, stream.UserName, ""),
			StreamID:  stream.ID,
			StartedAt: startedAt,
		}); err != nil {
			s.logReconcileStartupError(ctx, err)
			return events
		}
		events++
	}
	events += s.CollectLiveViewerSnapshots(ctx)
	return events
}

func (s *Service) logReconcileStartupError(ctx context.Context, err error) {
	s.logError(ctx, platform.LogLevelError, "Failed reconciling live sessions on startup", map[string]any{
		"worker":   "stream_analytics",
		"function": "reconcileLiveSessionsOnStartup",
		"error":    err.Error(),
	}, platform.LogOptions{Destination: platform.LogDestinationConsole})
}

func numberOrZero(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}

// CollectLiveViewerSnapshots samples live viewer counts and closes sessions
// after two consecutive complete offline checks. Errors are logged and bounded.
func (s *Service) CollectLiveViewerSnapshots(ctx context.Context) int {
	events := 0
	recovered, _ := s.reconcileLiveSessionsFromCachedBoard(ctx, "snapshot_tick")
	events += recovered
	store := s.store()
	if store == nil {
		return events
	}
	nowMs := s.now().UnixMilli()
	if nowMs-s.lastRetentionCleanupAt >= RetentionCleanupMS {
		cutoff := time.UnixMilli(nowMs - SnapshotRetentionMS).UTC()
		if err := store.DeleteSnapshotsBefore(ctx, cutoff); err != nil {
			s.logError(ctx, platform.LogLevelError, "Failed collecting live viewer snapshots", map[string]any{
				"worker": "stream_analytics", "function": "collectLiveViewerSnapshots",
				"error": err.Error(), "timestamp": isoMillis(s.now()),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			return events
		}
		s.lastRetentionCleanupAt = nowMs
	}
	activeSessions, err := store.FindActiveLiveSessions(ctx)
	if err != nil {
		s.logError(ctx, platform.LogLevelError, "Failed collecting live viewer snapshots", map[string]any{
			"worker": "stream_analytics", "function": "collectLiveViewerSnapshots",
			"error": err.Error(), "timestamp": isoMillis(s.now()),
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		return events
	}
	if len(activeSessions) == 0 {
		return events
	}
	channelIDs := make([]string, 0, len(activeSessions))
	for _, session := range activeSessions {
		channelIDs = append(channelIDs, session.ChannelID)
	}
	checked := make(map[string]bool)
	liveByChannelID := s.FetchLiveStreamsByChannelIDs(ctx, channelIDs, checked)

	for i := range activeSessions {
		session := activeSessions[i]
		sampleErr := func() error {
			liveStream, hasLive := liveByChannelID[session.ChannelID]
			if hasLive {
				if liveStream.ID == "" || strings.HasPrefix(liveStream.ID, "stream-") {
					return nil
				}
				if liveStream.ID != session.StreamID && !strings.HasPrefix(session.StreamID, "stream-") {
					startedAt, ok := parseDateString(liveStream.StartedAt)
					if ok && startedAt.After(session.StartedAt) && startedAt.UnixMilli() <= s.now().UnixMilli() {
						applied, err := s.RecordStreamOnlineEvent(ctx, OnlineInput{
							ChannelID: session.ChannelID,
							Channel:   firstNonEmpty(liveStream.UserLogin, liveStream.UserName, ""),
							StreamID:  liveStream.ID,
							StartedAt: &startedAt,
						})
						if err != nil {
							return err
						}
						if applied {
							if growth := s.growth(); growth != nil {
								growth.RecordStreamConfirmed(ctx, session.ChannelID, liveStream.ID, s.now())
							}
						}
					}
					return nil
				}
				capturedAt := s.now()
				viewers := liveStream.ViewerCount
				if math.IsNaN(viewers) {
					viewers = 0
				}
				if viewers < 0 {
					viewers = 0
				}
				snapshot := ViewerSnapshot{
					ChannelID:  session.ChannelID,
					SessionID:  session.ID,
					StreamID:   liveStream.ID,
					CapturedAt: capturedAt,
					Viewers:    viewers,
					Title:      liveStream.Title,
					GameName:   liveStream.GameName,
					Messages:   math.Max(0, numberOrZero(session.Messages)),
					Commands:   math.Max(0, numberOrZero(session.Commands)),
				}
				if err := store.CreateViewerSnapshot(ctx, snapshot); err != nil {
					return err
				}
				nextSampleCount := numberOrZero(session.SampleCount) + 1
				nextSampleTotal := numberOrZero(session.SampleTotalViewers) + viewers
				peakViewers := math.Max(numberOrZero(session.PeakViewers), viewers)
				confirmed, err := store.UpdateLiveSessionSample(ctx, SampleUpdate{
					SessionID:       session.ID,
					SessionStreamID: session.StreamID,
					LiveStreamID:    liveStream.ID,
					SampleCount:     nextSampleCount,
					SampleTotal:     nextSampleTotal,
					Average:         jsRound(nextSampleTotal / nextSampleCount),
					Peak:            peakViewers,
					CapturedAt:      capturedAt,
				})
				if err != nil {
					return err
				}
				if confirmed {
					if growth := s.growth(); growth != nil {
						growth.RecordStreamConfirmed(ctx, session.ChannelID, liveStream.ID, capturedAt)
					}
				}
				events++
				return nil
			}
			if !checked[session.ChannelID] {
				return nil
			}
			updatedSession, err := store.IncrementOfflineChecks(ctx, &session)
			if err != nil {
				return err
			}
			if updatedSession != nil && updatedSession.ConsecutiveOfflineChecks >= OfflineCheckThreshold {
				now := s.now()
				closed, err := store.CloseSnapshotSession(ctx, updatedSession, now)
				if err != nil {
					return err
				}
				if !closed {
					return nil
				}
				if growth := s.growth(); growth != nil {
					growth.RecordStreamEnded(ctx, session.ChannelID, updatedSession.GrowthSessionMap(), now, "twitch")
				}
				if err := s.enqueuePostStreamSummaryJob(ctx, SummaryEnqueueInput{
					ChannelID:       session.ChannelID,
					SessionID:       updatedSession.ID.Hex(),
					StreamID:        updatedSession.StreamID,
					Reason:          "orphaned_session_reconciliation",
					Source:          "stream_offline",
					NotBeforeUnix:   s.now().UnixMilli()/1000 + 120,
					RequestedBy:     "collectLiveViewerSnapshots",
					PropagateErrors: false,
				}); err != nil {
					return err
				}
				events++
			}
			return nil
		}()
		if sampleErr != nil {
			s.logError(ctx, platform.LogLevelError, "Failed to sample a live session", map[string]any{
				"worker":   "stream_analytics",
				"function": "collectLiveViewerSnapshots",
				"error":    sampleErr.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
	}
	return events
}

// RunSnapshotTick performs one worker tick: optional reconciliation recovery
// (logged and non-fatal) followed by viewer snapshot sampling.
func (s *Service) RunSnapshotTick(ctx context.Context, reason string) int {
	s.logConsole(ctx, platform.LogLevelInfo, "Running stream analytics snapshot tick", map[string]any{
		"worker": "stream_analytics", "reason": reason,
	})
	if s.deps.Reconciliations != nil && s.deps.Operations != nil {
		if err := s.RecoverStreamOperationsReconciliations(ctx); err != nil {
			s.logError(ctx, platform.LogLevelError, "Failed to recover stream operations reconciliations", map[string]any{
				"worker": "stream_analytics", "operation": "authorization_reconciliation", "error": err.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
	}
	return s.CollectLiveViewerSnapshots(ctx)
}
